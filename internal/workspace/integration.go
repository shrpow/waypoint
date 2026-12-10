package workspace

import (
	"fmt"
	"strings"
)

// This file holds the git operations that assemble a finished graph: combining node
// snapshots, merging the result into the developer branch, and moving a node patch onto new
// parents. Every one of them is chosen to work without touching the index of the developer
// working tree until the very last, reversible step.

// FileChange is one path in a tree comparison, for merge summaries.
type FileChange struct {
	Status string // A, M, D, R...
	Path   string
}

// ChainMerge merges commits onto start one by one, keeping the history of the graph: each
// intermediate result is a synthetic commit naming both inputs as parents.
//
// label converts an index into a human name (a node handle), so a conflict can be reported
// as "the snapshot of node f1a7d8ee" instead of a bare object id. A conflict stops the chain
// and is returned with the commits involved; nothing was written to any working tree.
func (w *Workspace) ChainMerge(start string, commits []string, label func(int) string) (string, *MergeConflict, error) {
	acc, err := w.normalize(start)
	if err != nil {
		return "", nil, err
	}
	for i, next := range commits {
		other, err := w.normalize(next)
		if err != nil {
			return "", nil, err
		}
		// An already-included snapshot (a parent merged through another node) is a no-op.
		if acc == other {
			continue
		}
		if w.isAncestor(acc, other) {
			acc = other
			continue
		}
		if w.isAncestor(other, acc) {
			continue
		}
		tree, conflict, err := w.mergeTree(acc, other)
		if err != nil {
			return "", nil, err
		}
		if conflict != nil {
			conflict.Subject = w.labelAt(label, i)
			conflict.Step, conflict.Total = i+1, len(commits)
			conflict.Accumulated = acc
			// The conflicted tree is the first result: a conflict is not a dead end, it is a
			// state the session can leave in the index and resume from.
			return tree, conflict, nil
		}
		acc, err = w.commitTree(tree, []string{acc, other},
			fmt.Sprintf("wp: merge %s into the stream", w.labelAt(label, i)))
		if err != nil {
			return "", nil, err
		}
	}
	return acc, nil, nil
}

// MergeInto combines two commits and returns the tree of the result, without writing a
// commit. Used to fit the assembled graph into the current state of the developer branch.
func (w *Workspace) MergeInto(into, source string) (string, *MergeConflict, error) {
	a, err := w.normalize(into)
	if err != nil {
		return "", nil, err
	}
	b, err := w.normalize(source)
	if err != nil {
		return "", nil, err
	}
	if w.isAncestor(a, b) {
		// The source already contains everything in 'into': its tree is the answer.
		tree, err := w.treeOf(b)
		if err != nil {
			return "", nil, err
		}
		return tree, nil, nil
	}
	if w.isAncestor(b, a) {
		tree, err := w.treeOf(a)
		if err != nil {
			return "", nil, err
		}
		return tree, nil, nil
	}
	tree, conflict, err := w.mergeTree(a, b)
	if err != nil {
		return "", nil, err
	}
	if conflict != nil {
		// The conflicted tree carries the markers: the session leaves them in the working tree
		// so a person resolves the branch conflict where it is.
		return tree, conflict, nil
	}
	return tree, nil, nil
}

// mergeTree runs 'git merge-tree --write-tree' and translates git's exit status into a
// MergeConflict: exit 1 means the merge is not clean and the extra output names the files.
func (w *Workspace) mergeTree(a, b string) (string, *MergeConflict, error) {
	res, err := w.git.Run(nil, w.root, "merge-tree", "--write-tree", a, b)
	out := strings.TrimSpace(res.Stdout)
	tree := firstLine(out)
	if res.Code == 0 && tree != "" {
		return tree, nil, nil
	}
	if res.Code == 1 {
		conflict := &MergeConflict{
			Parents: []string{a, b},
			Files:   conflictedFiles(out),
			Detail:  strings.TrimSpace(out + "\n" + res.Stderr),
			// The tree is written even on conflict: its conflicted files carry the markers, and
			// the session needs them in the index so a person can resolve where the conflict is.
			Tree: tree,
		}
		return tree, conflict, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("cannot combine the snapshots: %w", gitOutputError(res, err))
	}
	return "", nil, fmt.Errorf("cannot combine the snapshots: unexpected merge-tree output")
}

// isAncestor reports whether the first commit is reachable from the second.
// ContainsCommit reports whether a commit is reachable from another: the question "does this sandbox
// already carry the ground its parents produce", asked of git instead of guessed from a status.
func (w *Workspace) ContainsCommit(ancestor, descendant string) bool {
	if ancestor == "" || descendant == "" {
		return false
	}
	res, err := w.git.Run(nil, w.root, "merge-base", "--is-ancestor", ancestor, descendant)
	return err == nil && res.Code == 0
}

func (w *Workspace) isAncestor(ancestor, descendant string) bool {
	res, _ := w.git.Run(nil, w.root, "merge-base", "--is-ancestor", ancestor, descendant)
	return res.Code == 0
}

// treeOf returns the tree object of a commit.
func (w *Workspace) treeOf(commit string) (string, error) {
	rev, err := w.normalize(commit)
	if err != nil {
		return "", err
	}
	res, err := w.git.Run(nil, w.root, "rev-parse", rev+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("cannot read the tree of %s: %w", short8(rev), gitOutputError(res, err))
	}
	return res.Out(), nil
}

// CommitTree publishes a tree as a commit, used to name an assembled result in output.
func (w *Workspace) CommitTree(tree string, parents []string, message string) (string, error) {
	return w.commitTree(tree, parents, message)
}

func (w *Workspace) labelAt(label func(int) string, i int) string {
	if label == nil {
		return fmt.Sprintf("input %d", i+1)
	}
	return label(i)
}

// CurrentIndexTree captures the staged state of the developer working tree so a failed
// assembly can be rolled back exactly.
// HeadTree names the tree the branch tip holds. Together with the index tree it answers where
// landed work is now: in the index, in the branch, or neither because the branch moved on.
func (w *Workspace) HeadTree() (string, error) {
	res, err := w.git.Run(nil, w.root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, gitOutputError(res, err))
	}
	return strings.TrimSpace(res.Out()), nil
}

func (w *Workspace) CurrentIndexTree() (string, error) {
	res, err := w.git.Run(nil, w.root, "write-tree")
	if err != nil {
		return "", fmt.Errorf("cannot capture the index: %w", gitOutputError(res, err))
	}
	return res.Out(), nil
}

// ApplyTree stages a tree into the index and the working tree without committing: HEAD stays
// where it is, and the change shows up as staged content for a human to review and commit.
func (w *Workspace) ApplyTree(tree string) error {
	res, err := w.git.Run(nil, w.root, "read-tree", "-m", "-u", tree)
	if err != nil {
		return fmt.Errorf("cannot stage the assembled tree: %w", gitOutputError(res, err))
	}
	return nil
}

// DiffTrees lists the changes between two tree objects.
// PathsBetween counts the paths a revision range touches, or an error when either side is unknown.
func (w *Workspace) PathsBetween(from, to string) (int, error) {
	if from == "" || to == "" {
		return 0, fmt.Errorf("the snapshot has no recorded base")
	}
	res, err := w.git.Run(nil, w.root, "diff", "--name-only", from, to)
	if err != nil {
		return 0, fmt.Errorf("cannot measure the snapshot: %w", gitOutputError(res, err))
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count, nil
}

func (w *Workspace) DiffTrees(from, to string, opts DiffOptions) ([]FileChange, error) {
	args := append([]string{"diff", "--name-status", from, to}, opts.pathspec()...)
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return nil, fmt.Errorf("cannot compare the trees: %w", gitOutputError(res, err))
	}
	return parseNameStatus(res.Stdout), nil
}

// DiffPaths compares two objects restricted to an explicit list of paths. wp diff --applied needs
// exactly this shape: the question is never "what differs between two trees" (that answers with
// every unrelated commit on the branch) but "is the work this stream landed still what the branch
// carries". An empty list answers with nothing rather than with the whole tree, because a caller
// that does not know what landed must say so instead of printing the repository.
func (w *Workspace) DiffPaths(from, to string, paths []string) ([]FileChange, DiffSummary, error) {
	if from == "" || to == "" || len(paths) == 0 {
		return nil, DiffSummary{}, nil
	}
	args := append([]string{"diff", "--name-status", from, to, "--"}, paths...)
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return nil, DiffSummary{}, fmt.Errorf("cannot compare the landed work with the branch: %w",
			gitOutputError(res, err))
	}
	changes := parseNameStatus(res.Stdout)

	numArgs := append([]string{"diff", "--numstat", from, to, "--"}, paths...)
	num, nerr := w.git.Run(nil, w.root, numArgs...)
	if nerr != nil {
		return changes, DiffSummary{}, nil // the rows are the answer; the counts are a courtesy
	}
	stats := parseNumStat(num.Stdout)
	summary := DiffSummary{Files: len(changes), Entries: stats}
	for _, st := range stats {
		summary.Additions += st.Added
		summary.Deletions += st.Deleted
		if st.Binary {
			summary.Binary++
		}
	}
	return changes, summary, nil
}

// DiffStatBetween is the shortstat line between two objects, for merge summaries.
func (w *Workspace) DiffStatBetween(from, to string, opts DiffOptions) (string, error) {
	args := append([]string{"diff", "--stat", from, to}, opts.pathspec()...)
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return "", fmt.Errorf("cannot summarise the change: %w", gitOutputError(res, err))
	}
	return res.Out(), nil
}

// NumStatBetween counts the change between two objects: the numbers wp merge guards against
// before it stages a graph nobody asked for.
func (w *Workspace) NumStatBetween(from, to string, opts DiffOptions) (DiffSummary, error) {
	args := append([]string{"diff", "--numstat", "-z", from, to}, opts.pathspec()...)
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return DiffSummary{}, fmt.Errorf("cannot count the change: %w", gitOutputError(res, err))
	}
	return summarize(res.Stdout), nil
}

func parseNameStatus(out string) []FileChange {
	var files []FileChange
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 3 && strings.HasPrefix(fields[0], "R"):
			files = append(files, FileChange{Status: "R", Path: fields[2]})
		case len(fields) >= 2:
			files = append(files, FileChange{Status: fields[0], Path: fields[1]})
		}
	}
	return files
}

// BranchHead resolves the tip commit of a branch.
func (w *Workspace) BranchHead(branch string) (string, error) {
	res, err := w.git.Run(nil, w.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("branch %s does not exist: %w", branch, gitOutputError(res, err))
	}
	return res.Out(), nil
}

// CommitsBetween lists the commits a node contributed: from..to, oldest first. That is the
// patch a replay carries over to new parents.
func (w *Workspace) CommitsBetween(from, to string) ([]string, error) {
	res, err := w.git.Run(nil, w.root, "rev-list", "--reverse", from+".."+to)
	if err != nil {
		return nil, fmt.Errorf("cannot list the commits of the node: %w", gitOutputError(res, err))
	}
	if res.Out() == "" {
		return nil, nil
	}
	return strings.Split(res.Out(), "\n"), nil
}

// ResetHard moves a sandbox to a commit, discarding its working state. The snapshot it
// leaves behind stays readable by id, and wp keeps that id in the journal.
func (w *Workspace) ResetHard(dir, commit string) error {
	rev, err := w.normalize(commit)
	if err != nil {
		return err
	}
	res, err := w.git.Run(nil, dir, "reset", "--hard", rev)
	if err != nil {
		return fmt.Errorf("cannot reset the sandbox to %s: %w", short8(rev), gitOutputError(res, err))
	}
	return nil
}

// CherryPick replays commits onto the current sandbox state with -x, which records the
// original commit id in the message. A conflict is aborted, so the sandbox never stays in a
// half-merged state, and is reported with the files git named.
// CherryPick carries a node's own commits onto a reset branch, one at a time.
//
// An empty pick is not a conflict. A node whose work ended up identical to what its new parents
// already contain - a plan node, a node whose change was merged through another, a check node with no
// files of its own - has nothing to apply, and git says so by refusing to make an empty commit.
// Treating that as a conflict stranded such nodes: they could never be replayed onto moved parents,
// and the only way forward was deleting and re-planning an atom that had done nothing wrong.
func (w *Workspace) CherryPick(dir string, commits []string) (string, *MergeConflict, error) {
	for _, commit := range commits {
		res, err := w.git.Run(identityEnv, dir, "cherry-pick", "-x", commit)
		if err == nil {
			continue
		}
		combined := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
		if isEmptyPick(combined) {
			// Skip this one and carry the rest: the sequence is the node's history, and an empty
			// step inside it is still just nothing to apply.
			if _, serr := w.git.Run(nil, dir, "cherry-pick", "--skip"); serr != nil {
				skipOut := strings.TrimSpace(serr.Error() + "\n" + combined)
				return "", &MergeConflict{Parents: []string{commit}, Detail: skipOut}, nil
			}
			continue
		}
		conflict := &MergeConflict{
			Parents: []string{commit},
			Files:   conflictPickFiles(combined),
			Detail:  combined,
		}
		// Leave the sandbox clean: a conflicted replay must not stay mid-cherry-pick.
		if _, abortErr := w.git.Run(nil, dir, "cherry-pick", "--abort"); abortErr != nil {
			conflict.Detail += "\nwp: 'git cherry-pick --abort' also failed, the sandbox may need manual repair"
		}
		return "", conflict, nil
	}
	head, herr := w.HeadAt(dir)
	if herr != nil {
		return "", nil, herr
	}
	return head, nil, nil
}

// isEmptyPick recognises git's refusal to record a commit whose tree equals the target. The phrase is
// git's own, not a project's: it means "there is nothing here to apply" for every language.
func isEmptyPick(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "is now empty") ||
		strings.Contains(lower, "no changes allowed") ||
		strings.Contains(lower, "could not apply") && strings.Contains(lower, "empty") ||
		strings.Contains(lower, "nothing to commit, working tree clean")
}

// conflictPickFiles extracts paths from cherry-pick conflict output.
func conflictPickFiles(text string) []string {
	var files []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "CONFLICT") {
			if idx := strings.LastIndex(line, ": "); idx >= 0 {
				candidate := strings.TrimSpace(line[idx+2:])
				if !strings.HasPrefix(candidate, "Merge conflict in") {
					files = append(files, candidate)
					continue
				}
			}
			if idx := strings.LastIndex(line, " in "); idx >= 0 {
				files = append(files, strings.TrimSpace(line[idx+len(" in "):]))
			}
		}
	}
	return dedupe(files)
}
