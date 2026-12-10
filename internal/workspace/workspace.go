// Package workspace isolates the code of each node from the developer branch by
// running it in its own git worktree on a temporary branch.
//
// It owns every git call of wp: the Git interface is declared here, where it is
// used, and git_cli.go implements it with os/exec. Nothing in this package imports
// another internal package, and nothing outside it is allowed to shell out to git.
package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Errors reported by the workspace context.
// identityEnv pins author and committer of wp's technical commits. Snapshots live on
// temporary branches that wp deletes at merge, so they must not depend on, or be
// attributed to, whoever happens to run the command.
var identityEnv = []string{
	"GIT_AUTHOR_NAME=wp", "GIT_AUTHOR_EMAIL=wp@waypoint.local",
	"GIT_COMMITTER_NAME=wp", "GIT_COMMITTER_EMAIL=wp@waypoint.local",
}

var (
	// ErrNotRepo means the working directory is not inside a git repository.
	ErrNotRepo = errors.New("not a git repository")
	// ErrDetached means HEAD does not point at a branch.
	ErrDetached = errors.New("detached HEAD")
	// ErrUnborn means the repository has no commit yet.
	ErrUnborn = errors.New("repository has no commits yet")
)

// Git runs git commands. Implementations return the captured streams even when the
// command fails, because callers read failures from the output.
//
// env is an overlay applied last, so a caller can pin the identity of a commit even when
// the calling shell exported GIT_AUTHOR_NAME.
type Git interface {
	Run(env []string, dir string, args ...string) (Result, error)
}

// Result is the outcome of one git invocation.
type Result struct {
	Stdout string
	Stderr string
	Code   int
}

// Out returns stdout trimmed of the trailing newline.
func (r Result) Out() string { return strings.TrimRight(r.Stdout, "\r\n") }

// Workspace is the git view of one repository.
type Workspace struct {
	git  Git
	root string
}

// New binds a repository root to a git runner.
func New(git Git, root string) *Workspace { return &Workspace{git: git, root: root} }

// Discover resolves the repository containing dir.
func Discover(git Git, dir string) (*Workspace, error) {
	res, err := git.Run(nil, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotRepo
	}
	root := res.Out()
	if root == "" {
		return nil, ErrNotRepo
	}
	return New(git, root), nil
}

// Git exposes the runner so the composite root can inject it elsewhere.
func (w *Workspace) Git() Git { return w.git }

// Root is the absolute path of the repository working tree.
func (w *Workspace) Root() string { return w.root }

// CurrentBranch returns the checked out branch.
//
// symbolic-ref is used rather than rev-parse --abbrev-ref because it also answers on
// an unborn branch: a feature branch exists before its first commit, and the stream
// name must be derivable from it already.
func (w *Workspace) CurrentBranch() (string, error) {
	res, err := w.git.Run(nil, w.root, "symbolic-ref", "--short", "--quiet", "HEAD")
	if err != nil {
		// git exits 1 on a detached HEAD; anything else is a real failure.
		if res.Code == 1 || isNoHead(res) {
			return "", ErrDetached
		}
		return "", fmt.Errorf("read current branch: %w", gitOutputError(res, err))
	}
	branch := res.Out()
	if branch == "" || branch == "HEAD" {
		return "", ErrDetached
	}
	return branch, nil
}

// HeadCommit returns the commit HEAD points at, or ErrUnborn for an empty repo.
func (w *Workspace) HeadCommit() (string, error) {
	res, err := w.git.Run(nil, w.root, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		if isNoHead(res) || res.Stdout == "" {
			return "", ErrUnborn
		}
		return "", fmt.Errorf("resolve HEAD: %w", gitOutputError(res, err))
	}
	return res.Out(), nil
}

// IsClean reports whether the working tree and index have no changes.
func (w *Workspace) IsClean() (bool, error) {
	res, err := w.git.Run(nil, w.root, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("working tree status: %w", gitOutputError(res, err))
	}
	return res.Out() == "", nil
}

// StatusShort lists changed paths, for warnings and hints.
func (w *Workspace) StatusShort() ([]string, error) {
	res, err := w.git.Run(nil, w.root, "status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("working tree status: %w", gitOutputError(res, err))
	}
	if res.Out() == "" {
		return nil, nil
	}
	return strings.Split(res.Out(), "\n"), nil
}

// StatusIn lists the changed paths inside an arbitrary directory of the repository - a node
// sandbox, which is not the workspace root. The porcelain form is trimmed to paths: the status
// letter is noise for a reader who only needs the count and the names.
func (w *Workspace) StatusIn(dir string) ([]string, error) {
	res, err := w.git.Run(nil, dir, "status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("working tree status: %w", gitOutputError(res, err))
	}
	if res.Out() == "" {
		return nil, nil
	}
	lines := strings.Split(res.Out(), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if len(line) > 3 {
			out = append(out, strings.TrimSpace(line[3:]))
		}
	}
	return out, nil
}

// SaveSandbox commits everything in a sandbox directory - snapshot plus uncommitted work - to a
// temporary ref, and returns the commit. It is the insurance a removal owes before it destroys a
// directory: the ref lives under wp/survive/ and outlives the node, the branch and the journal row
// that named it. An empty sandbox still gets a ref: the state before the loss is the fact worth
// keeping.
func (w *Workspace) SaveSandbox(dir, ref string) (string, error) {
	add, err := w.git.Run(nil, dir, "add", "-A")
	if err != nil {
		return "", fmt.Errorf("sandbox save (git add): %w", gitOutputError(add, err))
	}
	tree, err := w.git.Run(nil, dir, "write-tree")
	if err != nil {
		return "", fmt.Errorf("sandbox save (git write-tree): %w", gitOutputError(tree, err))
	}
	commit, err := w.git.Run(nil, dir, "commit-tree", tree.Out(), "-p", "HEAD")
	if err != nil {
		return "", fmt.Errorf("sandbox save (git commit-tree): %w", gitOutputError(commit, err))
	}
	updated, err := w.git.Run(nil, dir, "update-ref", ref, commit.Out())
	if err != nil {
		return "", fmt.Errorf("sandbox save (git update-ref): %w", gitOutputError(updated, err))
	}
	return commit.Out(), nil
}

// SessionRef marks the merge session of a stream: the ref holds the commit the assembly started
// from, so a conflict can be answered with "resume here" instead of "start over". The full name is
// deliberate: a bare "wp/merge/..." lands outside refs/ and no git listing sees it - the same trap
// the survival refs taught.
func (w *Workspace) SessionRef(feature, commit string) error {
	res, err := w.git.Run(nil, w.root, "update-ref", "refs/wp/merge/"+feature, commit)
	if err != nil {
		return fmt.Errorf("merge session ref: %w", gitOutputError(res, err))
	}
	return nil
}

// DropSessionRef removes the merge session marker of a stream: the assembly finished, and the ref
// that marked it is history, not state.
func (w *Workspace) DropSessionRef(feature string) error {
	res, err := w.git.Run(nil, w.root, "update-ref", "-d", "refs/wp/merge/"+feature)
	if err != nil {
		return fmt.Errorf("merge session ref: %w", gitOutputError(res, err))
	}
	return nil
}

// PinCommit keeps a commit reachable under a temporary ref, without touching any working tree: the
// insurance for a node whose sandbox is already gone but whose snapshot would otherwise become
// unreachable when its branch is deleted.
func (w *Workspace) PinCommit(commit, ref string) error {
	res, err := w.git.Run(nil, w.root, "update-ref", ref, commit)
	if err != nil {
		return fmt.Errorf("pin commit: %w", gitOutputError(res, err))
	}
	return nil
}

// MinGit is the oldest git version wp relies on: merge-tree --write-tree, used to
// build a node base out of its parents and to assemble a merge, exists since 2.38.
var MinGit = [2]int{2, 38}

// Version reads the git version the workspace will call.
func (w *Workspace) Version() ([2]int, error) {
	res, err := w.git.Run(nil, w.root, "--version")
	if err != nil {
		return [2]int{}, fmt.Errorf("git --version: %w", gitOutputError(res, err))
	}
	const prefix = "git version "
	out := res.Out()
	if !strings.HasPrefix(out, prefix) {
		return [2]int{}, fmt.Errorf("unexpected git version output %q", out)
	}
	parts := strings.Split(strings.TrimPrefix(out, prefix), ".")
	if len(parts) < 2 {
		return [2]int{}, fmt.Errorf("unexpected git version output %q", out)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return [2]int{}, fmt.Errorf("git major version: %w", err)
	}
	minorDigits := parts[1]
	for i, r := range minorDigits {
		if r < '0' || r > '9' {
			minorDigits = minorDigits[:i]
			break
		}
	}
	minor, err := strconv.Atoi(minorDigits)
	if err != nil {
		return [2]int{}, fmt.Errorf("git minor version: %w", err)
	}
	return [2]int{major, minor}, nil
}

// HasMergeTree reports whether the git in use supports the plumbing wp needs.
// UnmergedPaths lists the paths git still holds in conflict. It is the journal-side answer to the
// question a session file used to answer from its own copy of the list: after a crash, a clone or an
// 'rm .waypoint/merge', the repository itself knows what is unmerged.
func (w *Workspace) UnmergedPaths() []string {
	res, err := w.git.Run(nil, w.root, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

func (w *Workspace) HasMergeTree() (bool, error) {
	v, err := w.Version()
	if err != nil {
		return false, err
	}
	if v[0] != MinGit[0] {
		return v[0] > MinGit[0], nil
	}
	return v[1] >= MinGit[1], nil
}

func isNoHead(res Result) bool {
	combined := res.Stderr + res.Stdout
	return strings.Contains(combined, "unknown revision") ||
		strings.Contains(combined, "does not have any commits") ||
		strings.Contains(combined, "ambiguous argument 'HEAD'")
}

// gitOutputError keeps git's own message visible in hints without losing the
// Go error that describes the failure kind.
func gitOutputError(res Result, err error) error {
	msg := strings.TrimSpace(res.Stderr)
	if msg == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// BaseCommit combines the snapshots of the node parents into one commit, so the node
// starts from exactly the state its dependencies produced.
//
// The commits are merged pairwise with 'git merge-tree --write-tree', which needs no
// index and no working tree, and each intermediate result becomes a synthetic commit
// whose parents are the merged snapshots. The history of a stream therefore mirrors its
// DAG, and a merge conflict is reported with the parents involved instead of being
// resolved silently.
//
// No parents returns fallback. One parent returns that snapshot unchanged.
func (w *Workspace) BaseCommit(parents []string, fallback string) (string, error) {
	if len(parents) == 0 {
		if fallback == "" {
			return "", fmt.Errorf("no base commit available: the stream has no parents and no base commit")
		}
		// The fallback is a revision (HEAD, a branch), and callers store the result in
		// the journal, so it is resolved to a commit id here once.
		return w.normalize(fallback)
	}
	head, err := w.normalize(parents[0])
	if err != nil {
		return "", err
	}
	if len(parents) == 1 {
		return head, nil
	}

	acc := head
	for _, next := range parents[1:] {
		other, err := w.normalize(next)
		if err != nil {
			return "", err
		}
		res, err := w.git.Run(nil, w.root, append([]string{"merge-tree", "--write-tree", "--no-messages"}, acc, other)...)
		if err != nil || res.Out() == "" {
			conflict := &MergeConflict{Parents: []string{acc, other}, Detail: strings.TrimSpace(res.Stderr + res.Stdout)}
			if res.Out() != "" {
				conflict.Files = conflictedFiles(res.Stdout)
			}
			if err != nil && res.Code == 0 {
				return "", fmt.Errorf("merge-tree: %w", err)
			}
			return "", conflict
		}
		tree := firstLine(res.Stdout)
		commit, err := w.commitTree(tree, []string{acc, other},
			fmt.Sprintf("wp: merge snapshots %s and %s", short8(acc), short8(other)))
		if err != nil {
			return "", err
		}
		acc = commit
	}
	return acc, nil
}

// conflictedFiles reads the file list git appends after the tree id on a conflict.
func conflictedFiles(out string) []string {
	var files []string
	for _, line := range strings.Split(out, "\n")[1:] {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Auto-merging") {
			continue
		}
		if strings.HasPrefix(line, "CONFLICT") {
			if idx := strings.LastIndex(line, " in "); idx >= 0 {
				files = append(files, strings.TrimSpace(line[idx+len(" in "):]))
				continue
			}
		}
		// The informational block lists stage entries: "<mode> <oid> <stage>\t<path>".
		if fields := strings.SplitN(line, "\t", 2); len(fields) == 2 {
			files = append(files, fields[1])
		}
	}
	return dedupe(files)
}

func firstLine(out string) string {
	if idx := strings.IndexByte(out, '\n'); idx >= 0 {
		return strings.TrimSpace(out[:idx])
	}
	return strings.TrimSpace(out)
}

func short8(commit string) string {
	if len(commit) > 8 {
		return commit[:8]
	}
	return commit
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// commitTree writes a commit object over an existing tree with the given parents. It is
// how wp records the merge of parent snapshots without touching any working directory.
func (w *Workspace) commitTree(tree string, parents []string, message string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	res, err := w.git.Run(identityEnv, w.root, args...)
	if err != nil {
		return "", fmt.Errorf("cannot write the base commit: %w", gitOutputError(res, err))
	}
	return res.Out(), nil
}

// normalize resolves a revision into a commit id, so callers may pass branch names,
// snapshot ids or short hashes.
func (w *Workspace) normalize(rev string) (string, error) {
	if rev == "" {
		return "", fmt.Errorf("empty git revision")
	}
	res, err := w.git.Run(nil, w.root, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s does not resolve to a commit: %w", rev, gitOutputError(res, err))
	}
	return res.Out(), nil
}

// Prepare creates the sandbox of a node, or reports the existing one.
//
// A worktree that is already registered is reused, which makes 'wp start' idempotent: an
// agent that lost its shell can ask for the path again instead of failing. A directory
// deleted by hand is pruned and re-attached to its branch, so the snapshot commits of the
// node survive.
func (w *Workspace) Prepare(sandbox Sandbox) (Sandbox, error) {
	if sandbox.Path == "" || sandbox.Branch == "" {
		return sandbox, fmt.Errorf("sandbox path and branch are required")
	}
	if sandbox.BaseCommit == "" {
		return sandbox, fmt.Errorf("the sandbox needs a base commit")
	}
	head, err := w.normalize(sandbox.BaseCommit)
	if err != nil {
		return sandbox, err
	}
	sandbox.BaseCommit = head

	worktrees, err := w.ListWorktrees()
	if err != nil {
		return sandbox, err
	}
	stale := false
	for _, entry := range worktrees {
		if !samePath(entry.path, sandbox.Path) {
			continue
		}
		if entry.prunable {
			stale = true
			break
		}
		sandbox.Path = entry.path
		sandbox.Reused = true
		return sandbox, nil
	}
	if stale {
		if _, err := w.git.Run(nil, w.root, "worktree", "prune", "--verbose"); err != nil {
			return sandbox, fmt.Errorf("cannot prune the removed sandbox %s: %w", sandbox.Path, err)
		}
	}

	exists, err := w.BranchExists(sandbox.Branch)
	if err != nil {
		return sandbox, err
	}
	args := []string{"worktree", "add", "-b", sandbox.Branch, sandbox.Path, head}
	if exists {
		args = []string{"worktree", "add", sandbox.Path, sandbox.Branch}
	}
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return sandbox, fmt.Errorf("cannot create the worktree %s: %w", sandbox.Path, gitOutputError(res, err))
	}
	return sandbox, nil
}

// ListWorktrees returns the worktrees registered in the repository.
func (w *Workspace) ListWorktrees() ([]worktreeEntry, error) {
	res, err := w.git.Run(nil, w.root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("cannot list worktrees: %w", gitOutputError(res, err))
	}
	var (
		out   []worktreeEntry
		cur   worktreeEntry
		start bool
	)
	flush := func() {
		if start && cur.path != "" {
			out = append(out, cur)
		}
		cur = worktreeEntry{}
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "worktree "):
			flush()
			start = true
			cur.path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			cur.head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case strings.HasPrefix(line, "prunable"):
			cur.prunable = true
		}
	}
	flush()
	return out, nil
}

// BranchExists reports whether a branch is present.
func (w *Workspace) BranchExists(name string) (bool, error) {
	res, err := w.git.Run(nil, w.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	if err != nil {
		if res.Code == 1 {
			return false, nil
		}
		return false, fmt.Errorf("cannot check branch %s: %w", name, gitOutputError(res, err))
	}
	return res.Out() != "", nil
}

// RemoveWorktree deletes a sandbox directory and its registration. --force is used on
// purpose: a node abandoned by a human may hold unfinished changes, and the snapshot
// branch keeps its content.
func (w *Workspace) RemoveWorktree(path string) error {
	res, err := w.git.Run(nil, w.root, "worktree", "remove", "--force", path)
	if err != nil {
		if res.Code == 128 || strings.Contains(res.Stderr, "not a worktree") {
			return nil // already gone: removing twice is not a failure
		}
		return fmt.Errorf("cannot remove worktree %s: %w", path, gitOutputError(res, err))
	}
	w.pruneSandboxDirs(path)
	return nil
}

// sandboxDirDepth is how far below the repository root a sandbox sits: .waypoint/worktrees/<stream>
// /<handle>. The stream directory above it exists only to hold sandboxes, so an empty one after the
// last removal is wp claiming a state the repository does not have; the two directories above it are
// part of 'wp init' and stay whether or not anything is running.
const sandboxDirDepth = 4

// pruneSandboxDirs removes the empty directories a removed sandbox left behind, stopping at the
// boundary of wp's own layout. A path outside that layout is left exactly as it is.
func (w *Workspace) pruneSandboxDirs(path string) {
	dir := filepath.Dir(path)
	for depth := sandboxDirDepth - 1; depth >= 3; depth-- {
		rel, err := filepath.Rel(w.root, dir)
		if err != nil || strings.HasPrefix(rel, "..") {
			return
		}
		if len(strings.Split(filepath.ToSlash(rel), "/")) != depth {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// DeleteBranch removes a temporary branch. It is only called for wp's own branches and
// only with -d/-D where the caller knows the snapshot is already applied.
func (w *Workspace) DeleteBranch(name string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	res, err := w.git.Run(nil, w.root, "branch", flag, name)
	if err != nil {
		return fmt.Errorf("cannot delete branch %s: %w", name, gitOutputError(res, err))
	}
	return nil
}

// ResetBranch moves a temporary branch to a commit and keeps the branch itself. The commits it
// leaves behind stay reachable by id, which is what the journal records, so abandoning the work
// of a wedged node never destroys it.
func (w *Workspace) ResetBranch(name, commit string) error {
	rev, err := w.normalize(commit)
	if err != nil {
		return err
	}
	res, err := w.git.Run(nil, w.root, "update-ref",
		"-m", "wp: reset the sandbox branch of "+name, "refs/heads/"+name, rev)
	if err != nil {
		return fmt.Errorf("cannot reset branch %s to %s: %w", name, short8(rev), gitOutputError(res, err))
	}
	return nil
}

// CleanSandbox throws away the working directory of a node and puts its branch back on the
// commit the parents now produce. The branch survives, so the abandoned snapshot stays readable
// by id: what is lost is the uncommitted state a wedged worker left behind, which is the point
// of asking for a clean sandbox.
func (w *Workspace) CleanSandbox(sandbox Sandbox) error {
	if err := w.RemoveWorktree(sandbox.Path); err != nil {
		return err
	}
	exists, err := w.BranchExists(sandbox.Branch)
	if err != nil {
		return err
	}
	if !exists || sandbox.BaseCommit == "" {
		return nil
	}
	return w.ResetBranch(sandbox.Branch, sandbox.BaseCommit)
}

// ListBranches returns branch names matching a prefix, for cleaning wp/<stream>/*.
func (w *Workspace) ListBranches(prefix string) ([]string, error) {
	res, err := w.git.Run(nil, w.root, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/"+prefix)
	if err != nil {
		return nil, fmt.Errorf("cannot list branches: %w", gitOutputError(res, err))
	}
	if res.Out() == "" {
		return nil, nil
	}
	return strings.Split(res.Out(), "\n"), nil
}

// waypointDir is the folder wp owns at the root of every repository it drives: journals,
// archives, the stream selection and the sandboxes. It is wp's state, never a node's work.
const waypointDir = ".waypoint"

// snapshotPathspec is the "--" tail of the staging command of a snapshot: the whole worktree
// except wp's own state directory.
//
// The exclusion is pathspec magic, not a .gitignore rule, because .gitignore is a wish: a
// repository that never ran 'wp init', a node that edits the ignore file, or a journal the
// developer commits on purpose all make the rule differ from what must stay out. Left to
// 'git add -A', a stray 'wp' run inside a sandbox would commit its own journal onto the node
// branch - and 'wp merge' would then fold that bookkeeping into the developer's tree as if it
// were code.
//
// 'top' anchors the pattern at the root of the worktree, which is where wp writes: the
// exclusion is surgical and never swallows a same-named directory deeper in the tree, because
// below the root a '.waypoint' folder is project content. Everything that survives the
// exclusion is staged by 'git add' itself, so .gitignore keeps working for the rest of the
// tree - the pathspec is a floor on what is dropped, never a -f that lifts what is ignored in.
var snapshotPathspec = []string{"--", ".", ":(exclude,top)" + waypointDir}

// Snapshot freezes the content of a sandbox as one technical commit on its branch, which
// is what makes a node's patch replayable and its diff readable. amend collapses healing
// retries into the same commit, so the branch stays 'base + one commit'.
//
// The commit holds what the repository tracks: working state that is ignored, and wp's own
// .waypoint directory, stay outside the snapshot while keeping their place in the tree.
func (w *Workspace) Snapshot(path, message string, amend bool) (string, error) {
	if _, err := w.git.Run(nil, path, append([]string{"add", "-A"}, snapshotPathspec...)...); err != nil {
		return "", fmt.Errorf("cannot stage the sandbox %s: %w", path, err)
	}
	if amend {
		// Amending what did not change must not move the commit. A snapshot is identified in the
		// journal by its hash, and an amend with the same tree and the same message would only
		// redate it: the recorded commit would stop being the branch tip for a node whose work
		// did not move.
		if same, err := w.stagedMatchesHead(path, message); err == nil && same {
			return w.HeadAt(path)
		}
	}
	args := []string{"commit", "--allow-empty", "--no-verify", "-m", message}
	if amend {
		args = append(args, "--amend")
	}
	res, err := w.git.Run(identityEnv, path, args...)
	if err != nil {
		// Nothing to commit is normal when a check is re-run without changes.
		if strings.Contains(res.Stdout+res.Stderr, "nothing to commit") ||
			strings.Contains(res.Stdout+res.Stderr, "no changes added to commit") {
			return w.HeadAt(path)
		}
		return "", fmt.Errorf("cannot snapshot %s: %w", path, gitOutputError(res, err))
	}
	return w.HeadAt(path)
}

// stagedMatchesHead reports whether an amend would be a restatement: the index holds the tree
// HEAD already has, and the message is the one it carries. Both must match, because an attempt
// number in a new message is a fact worth recording even when the files did not move.
func (w *Workspace) stagedMatchesHead(path, message string) (bool, error) {
	staged, err := w.gitOut(path, "write-tree")
	if err != nil {
		return false, err
	}
	headTree, err := w.gitOut(path, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(staged) != strings.TrimSpace(headTree) {
		return false, nil
	}
	subject, err := w.gitOut(path, "log", "-1", "--format=%B")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(subject) == strings.TrimSpace(message), nil
}

// HeadAt returns the commit a working directory points at.
func (w *Workspace) HeadAt(path string) (string, error) {
	res, err := w.git.Run(nil, path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", fmt.Errorf("cannot resolve HEAD in %s: %w", path, gitOutputError(res, err))
	}
	return res.Out(), nil
}

// HasChanges reports whether a working directory differs from HEAD, including untracked
// files. wp verify uses it to decide whether a new snapshot is needed.
//
// It is asked over the same paths a snapshot stages: state that can never reach a commit -
// ignored artefacts are already silent here, wp's own directory is excluded the same way - must
// not look like work waiting to be recorded, or a stray 'wp' run in the sandbox would keep every
// later verify claiming there is something new to snapshot.
func (w *Workspace) HasChanges(path string) (bool, error) {
	res, err := w.git.Run(nil, path, append([]string{"status", "--porcelain", "--untracked-files=all"}, snapshotPathspec...)...)
	if err != nil {
		return false, fmt.Errorf("cannot read the sandbox state: %w", gitOutputError(res, err))
	}
	return res.Out() != "", nil
}

// gitOut runs git in a directory and returns stdout, wrapping failures with git's own
// message.
func (w *Workspace) gitOut(dir string, args ...string) (string, error) {
	res, err := w.git.Run(nil, dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), gitOutputError(res, err))
	}
	return res.Stdout, nil
}

func samePath(a, b string) bool {
	cleanA := strings.TrimRight(filepath.Clean(a), "/")
	cleanB := strings.TrimRight(filepath.Clean(b), "/")
	return cleanA == cleanB
}
