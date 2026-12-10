package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// cmdMerge assembles the verified nodes of a stream into the developer branch as staged
// changes, without committing (SPEC.md section 5).
//
// Atomicity is the whole point of the ordering below: every step that can fail runs before
// anything touches the working tree, and the index is captured so a failed application is
// rolled back. A conflict leaves the developer tree exactly as it was.
func cmdMerge(a *app, in *invocation) error {
	if len(in.args) > 0 {
		return errf(CodeBadArgs, "wp merge takes no arguments").
			withHint("wp merge [--dry-run]")
	}
	// A conflicted merge is a session: it is resumed with --continue and taken back with --abort,
	// never started over. Both verbs work on the session the conflict left behind.
	if in.Bool("continue") {
		return cmdMergeResume(a, in)
	}
	if in.Bool("abort") {
		return cmdMergeAbort(a, in)
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	if ok, verr := ws.HasMergeTree(); verr == nil && !ok {
		return errf(CodeOldGit, "this git cannot assemble the graph without touching the working tree").
			withHint("git %d.%d or newer is required", workspace.MinGit[0], workspace.MinGit[1])
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q was already merged into %s", s.feature, s.graph.MergedOn()).
			withHint("the journal lives in %s now", a.rel(layout{root: a.root}.archived(s.feature)))
	}

	l := layout{root: a.root}
	opts := workspace.DiffOptions{Exclude: in.Strings("exclude")}
	archived := l.archived(s.feature)
	if _, err := os.Stat(archived); err == nil {
		// Preflight: archiving must not fail after the changes were already applied.
		return errf(CodeStreamExists, "an archived stream named %q already exists", s.feature).
			withHint("remove or rename %s, then merge again", a.rel(archived))
	}

	verified, err := s.graph.Verified()
	if err != nil {
		return errf(CodeCycle, "%v", err)
	}
	unfinished := s.graph.Pending()
	// --partial says: assemble the verified nodes and leave the stream open. It is one sentence and
	// it confirms nothing else - a dropped file and an oversized change still need --yes, because
	// those losses have to be seen on a line of their own.
	partial := in.Bool("partial")
	dryRun := in.Bool("dry-run")
	if partial && !dryRun && len(unfinished) == 0 {
		// A flag that changes nothing is a flag that gets cargo-culted onto the next merge.
		return errf(CodeState, "wp merge --partial does nothing here: every node of stream %q is VERIFIED", s.feature).
			withHint("plain 'wp merge' assembles the graph and closes the stream")
	}
	if len(verified) == 0 {
		return errf(CodeState, "stream %q has no verified nodes to merge", s.feature).
			withHint("wp next shows the work that is left")
	}
	// The election gates the assembly too: merging two proved hypotheses of one step is not a
	// merge, it is a contradiction the branch would carry. A preview is a read and stays open -
	// the person needs to see the graph to understand the refusal.
	if families := unresolvedFamilies(s); len(families) > 0 && !dryRun {
		return pickRefusal(s, families)
	}
	// A preview never writes, so it must not be blocked by the state a preview is meant to
	// explain: --dry-run shows what the verified nodes would bring, and says what is left out.
	if len(unfinished) > 0 && !dryRun && !partial {
		var parts []string
		for _, n := range unfinished {
			parts = append(parts, fmt.Sprintf("%s (%s)", n.Short(), s.graph.Status(n)))
		}
		return errf(CodeState, "%d node(s) in stream %q are not VERIFIED: %s",
			len(unfinished), s.feature, strings.Join(parts, ", ")).
			withHint("finish them, or 'wp merge --partial' lands what is VERIFIED now and keeps the " +
				"stream open; a node that belongs elsewhere in the graph gets 'wp link'")
	}

	chain, folded := assemblyChain(s.graph, verified)
	commits := make([]string, 0, len(chain))
	for _, n := range chain {
		if n.Commit == "" {
			return errf(CodeState, "node %s is VERIFIED but has no snapshot commit", n.Short()).
				withHint("wp verify %s to record the snapshot", handle(n))
		}
		commits = append(commits, n.Commit)
	}
	base := s.graph.BaseCommit()
	if base == "" {
		head, herr := ws.HeadCommit()
		if herr != nil {
			return errf(CodeState, "the stream has no base commit and the repository has none either").
				withHint("commit something before merging")
		}
		base = head
	}
	head, err := ws.HeadCommit()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}

	// The assembly is a session, not a moment: the record opens it, the wp/merge ref marks it, and
	// a conflict leaves both behind so 'wp merge --continue' can resume where it died. A dry run is
	// a read: it computes the same assembly, and it opens no session and writes no ref.
	chainIDs := nodeIDsOf(chain)
	if !dryRun {
		indexAtStart, ierr := ws.CurrentIndexTree()
		if ierr != nil {
			return errf(CodeGit, "cannot read the index the session would start from: %v", ierr)
		}
		if _, err := s.ledger.Record(ledger.KindMergeStarted, uuid.Nil(), ledger.MergeStarted{
			Steps: len(commits), Nodes: chainIDs, Base: base, IndexBefore: indexAtStart}); err != nil {
			return errf(CodeIO, "cannot open the merge session: %v", err)
		}
		if err := ws.SessionRef(s.feature, head); err != nil {
			return errf(CodeIO, "cannot mark the merge session: %v", err)
		}
	}

	// Assemble the graph in topological order, then fit it onto the current branch state so
	// commits the developer made meanwhile are not reverted.
	combined, conflict, err := ws.ChainMerge(base, commits, func(i int) string {
		return "node " + chain[i].Short()
	})
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if conflict != nil {
		if dryRun {
			// A preview changes nothing, conflict or not: the report is the whole answer.
			return mergeConflictError(conflict, a.rel(archived))
		}
		return leaveConflict(a, ws, l, s, conflict, commits, nodeHandles(chain), base, head)
	}
	return a.finishMerge(in, s, ws, l, verified, head, combined, opts, archived, nil, folded)
}

// finishMerge assembles the graph onto the branch and stages the result: the guards, the apply,
// the records and the cleanup. It is the whole answer of 'wp merge' after the assembly step, and
// 'wp merge --continue' reaches it the same way, which is what makes a resumed merge honest: the
// resolution and the first attempt run the same guards, the same records and the same cleanup.
func (a *app) finishMerge(in *invocation, s *streamState, ws *workspace.Workspace, l layout,
	verified []*graph.Node, head, combined string, opts workspace.DiffOptions, archived string,
	exempt []string, folded []foldedPair) error {
	tree, conflict, err := ws.MergeInto(head, combined)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if conflict != nil {
		conflict.Subject = "the branch changed after the stream was planned"
		if in.Bool("dry-run") {
			// A preview changes nothing, conflict or not: the report is the whole answer.
			return mergeConflictError(conflict, a.rel(archived))
		}
		return leaveBranchConflict(a, ws, l, s, conflict, head, combined, folded)
	}

	return a.applyAssembly(in, s, ws, l, verified, head, tree, opts, archived, exempt, folded)
}

// applyAssembly is the whole answer of a finished assembly: the guards, the apply, the records,
// the cleanup and the report. It is reached by a first attempt through finishMerge, and by a
// resumed branch conflict through the resolution the person left in the index - the same guards,
// the same records, the same cleanup, because it is the same function.
func (a *app) applyAssembly(in *invocation, s *streamState, ws *workspace.Workspace, l layout,
	verified []*graph.Node, head, tree string, opts workspace.DiffOptions, archived string,
	exempt []string, folded []foldedPair) error {
	unfinished := s.graph.Pending()
	nodeIDs := nodeIDsOf(verified)
	dryRun := in.Bool("dry-run")

	// The report describes the change the branch is about to receive, so it is measured from HEAD
	// to the merged tree - the object that goes into the index. Measuring to the assembled graph
	// instead counted a commit the developer made while the stream was open as a deletion by the
	// stream: the summary said "+1 -1, 2 lines touched" for a node that added one line to one
	// file, and the number a person reads before committing disagreed with git diff --cached.
	changes, err := ws.DiffTrees(head, tree, opts)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	stat, _ := ws.DiffStatBetween(head, tree, opts)
	counted, countErr := ws.NumStatBetween(head, tree, opts)
	sandboxes := sandboxesOf(verified)

	// What the apply would discard. 'wp merge' replaces the index with the assembled tree, so a path
	// that is staged right now and is produced by no node in this graph does not survive it - no
	// conflict, no message, the work is simply gone. That happens after a partial merge whose node
	// was removed: the staged content stays behind while the graph that made it no longer exists.
	// Untracked files are not at risk (read-tree leaves them alone), so only index entries count.
	stagedIndex, err := stagedVsHead(ws)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	written := make(map[string]bool, len(changes))
	for _, change := range changes {
		written[change.Path] = true
	}
	var dropped []string
	for path := range stagedIndex {
		if !written[path] {
			dropped = append(dropped, path)
		}
	}
	sort.Strings(dropped)
	dropConfirmed := in.Bool("yes")
	if len(dropped) > 0 && !dryRun && !dropConfirmed {
		err := errf(CodeMergeWouldDrop, "%d staged file(s) are not produced by any node of stream %q: %s",
			len(dropped), s.feature, joinList(dropped)).
			withHint("commit them to keep the change, or pass --yes to stage the graph over them")
		if applied := len(s.graph.MergedNodes()); applied > 0 {
			err = err.withNote("an earlier assembly of this stream applied %d node(s), tree %s; nodes removed since then no longer produce their files",
				applied, shortCommit(s.graph.MergedTree()))
		}
		return err
	}

	// Both axes of the guard are flags: a threshold nobody can move is a policy nobody reviewed.
	// Zero turns one off.
	guard, err := guardLimits(in)
	if err != nil {
		return err
	}

	// The guard measures the change the developer is about to receive. --exclude narrows the
	// measurement and the report, never the assembled tree: wp merge always applies the whole
	// graph, and saying otherwise would hide files in the staged change.
	size := changeSize(counted, countErr)
	overshoot := guard.exceeded(size)
	confirmed := in.Bool("yes")
	if overshoot != "" && !in.Bool("dry-run") && !confirmed {
		return errf(CodeMergeTooLarge, "the assembled change is %s, above the guard of %s",
			overshoot, guard.text()).
			withHint("look at it with 'wp merge --dry-run --stat', drop generated paths with --exclude <glob>, or pass --yes to stage it anyway")
	}

	if dryRun {
		if a.json {
			return a.emit("merge", map[string]any{
				"stream": s.feature, "branch": branchOf(a, ws), "dry_run": true, "staged": false,
				"partial": len(unfinished) > 0, "confirm_needed": overshoot != "",
				"nodes": nodeHandles(verified), "tree": tree, "changes": changeViews(changes),
				"summary": stat, "size": size, "guard": guard.view(size),
				"would_remove": sandboxes, "would_drop": dropped, "excluded": opts.Excluded(),
				"folded":  foldedViews(folded),
				"drifted": driftNodes(s), "unfinished": unfinishedNames(s), "next_command": "wp merge",
			})
		}
		kind := "dry run"
		if len(unfinished) > 0 {
			kind = "dry run (partial preview, the rest stays open)"
		}
		fmt.Fprintf(a.stdout, "%s: %d node(s) would merge into %s\n", kind, len(verified), branchOf(a, ws))
		printChangeSet(a.stdout, changes, counted, in.Bool("stat"))
		if stat != "" && !in.Bool("stat") {
			fmt.Fprintf(a.stdout, "%s\n", lastLine(stat))
		}
		if overshoot != "" {
			fmt.Fprintf(a.stderr, "warning: the change is %s, above the guard of %s\n", overshoot, guard.text())
		}
		fmt.Fprintf(a.stdout, "would remove %d sandbox(es) and archive %s\n", len(sandboxes), a.rel(l.stream(s.feature)))
		for _, f := range folded {
			fmt.Fprintf(a.stdout, "folded: %s into %s (its snapshot already holds the change)\n", f.Handle, f.Into)
		}
		if len(dropped) > 0 {
			fmt.Fprintf(a.stderr, "warning: %d staged file(s) not produced by this graph would be dropped: %s\n",
				len(dropped), joinList(dropped))
		}
		if len(unfinished) > 0 {
			fmt.Fprintf(a.stdout, "not verified yet: %s\n", strings.Join(unfinishedNames(s), ", "))
		}
		// Drift belongs in the preview: an add/add conflict is what an operator otherwise meets
		// first, and by then they have already trusted the graph to be assembled.
		if drift := s.graph.Drifted(); len(drift) > 0 {
			fmt.Fprintf(a.stderr, "warning: %d node(s) stand on parent snapshots that moved since: %s\n",
				len(drift), strings.Join(handlesOfIDs(s, idsOf(drift)), ", "))
			fmt.Fprintf(a.stderr, "warning: 'wp replay --all' moves them onto the current parents before the merge\n")
		}
		fmt.Fprint(a.stdout, "\nnothing was changed; run wp merge to apply it\n")
		return nil
	}

	// wp merge assembles onto the committed state of the branch. If a file the merge must
	// write also carries uncommitted edits, applying the graph would destroy them, so the
	// command refuses before it touches anything. This is a real-apply guard only: a preview
	// reads objects and never needs a clean tree.
	dirty, err := dirtyPaths(ws)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	collide := overlappingPaths(dirty, changes)
	// A resolved file is staged by the person who resolved it, and the assembled tree carries its
	// answer: it is not uncommitted work the merge would destroy, it is the work the merge is
	// made of. The guard stays honest by naming what it actually protects.
	var kept []string
	for _, path := range collide {
		if hasString(exempt, path) {
			continue
		}
		kept = append(kept, path)
	}
	if len(kept) > 0 {
		return errf(CodeState, "%d file(s) the merge must write have uncommitted changes: %s",
			len(kept), strings.Join(kept, ", ")).
			withHint("commit or stash them first: wp merge assembles onto the committed state of the branch")
	}

	// From here the change is visible to the developer, so keep a way back.
	indexBefore, err := ws.CurrentIndexTree()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if err := ws.ApplyTree(tree); err != nil {
		if restore := ws.ApplyTree(indexBefore); restore != nil {
			return errf(CodeGit, "%v (and the rollback failed too: %v)", err, restore)
		}
		return errf(CodeGit, "%v (the working tree was left untouched)", err)
	}

	branch := branchOf(a, ws)
	for _, n := range verified {
		if n.Worktree != "" {
			if _, err := s.ledger.Record(ledger.KindWorktreeRemoved, n.ID,
				ledger.WorktreeRemoved{Worktree: n.Worktree}); err != nil {
				return errf(CodeIO, "the change is staged but the journal rejected a cleanup record: %v", err)
			}
		}
	}
	if _, err := s.ledger.Record(ledger.KindGraphMerged, uuid.Nil(), ledger.GraphMerged{
		Branch: branch, Tree: tree, Nodes: nodeIDs, Partial: len(unfinished) > 0,
		Files: counted.Files, Additions: counted.Additions, Deletions: counted.Deletions,
		Paths: changePaths(changes)}); err != nil {
		return errf(CodeIO, "the change is staged but the merge could not be recorded: %v", err)
	}
	// Sandboxes and temporary branches are disposable now: the snapshots live in the staged
	// change. Failures here are warnings, never a reason to undo the applied merge.
	var warnings []string

	// The session is closed: the assembly finished, and the ref that marked it is history, not
	// state. The session file goes with it.
	if err := ws.DropSessionRef(s.feature); err != nil {
		warnings = append(warnings, err.Error())
	}
	removeSessionFile(l, s.feature)
	for _, n := range verified {
		if n.Worktree != "" {
			path := n.Worktree
			if !strings.HasPrefix(path, "/") {
				path = l.worktree(s.feature, n.ID)
			}
			if err := ws.RemoveWorktree(path); err != nil {
				warnings = append(warnings, err.Error())
			}
		}
		if n.Branch != "" {
			if err := ws.DeleteBranch(n.Branch, true); err != nil {
				warnings = append(warnings, err.Error())
			}
		}
	}
	for _, stale := range unfinished {
		if stale.Worktree != "" {
			warnings = append(warnings, fmt.Sprintf("the sandbox of %s stays: the node is not verified", stale.Short()))
		}
	}

	dest := ""
	if len(unfinished) == 0 {
		archive, err := s.ledger.Archive(l.archives())
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("the journal was not archived: %v", err))
		} else {
			dest = a.rel(archive)
		}
	} else {
		warnings = append(warnings, fmt.Sprintf(
			"stream stays active with %d unfinished node(s), the journal was not archived", len(unfinished)))
	}

	if a.json {
		return a.emit("merge", map[string]any{
			"stream": s.feature, "branch": branch, "staged": true, "dry_run": false,
			"partial": len(unfinished) > 0, "nodes": nodeHandles(verified), "tree": tree,
			"changes": changeViews(changes), "summary": lastLine(stat), "size": size,
			"guard": guard.view(size), "excluded": opts.Excluded(),
			"removed": sandboxes, "folded": foldedViews(folded), "warnings": warnings,
			"archived": dest, "next_command": "git diff --cached && git commit",
		})
	}

	kind := "merged"
	if len(unfinished) > 0 {
		kind = "merged (partial)"
	}
	fmt.Fprintf(a.stdout, "%s %d node(s) from stream %s into %s\n", kind, len(verified), s.feature, branch)
	printChangeSet(a.stdout, changes, counted, in.Bool("stat"))
	if stat != "" && !in.Bool("stat") {
		fmt.Fprintf(a.stdout, "%s\n", lastLine(stat))
	}
	if len(dropped) > 0 {
		fmt.Fprintf(a.stderr, "warning: dropped %d staged file(s) no node produces: %s\n",
			len(dropped), joinList(dropped))
	}
	for _, f := range folded {
		fmt.Fprintf(a.stdout, "folded: %s into %s (its snapshot already holds the change)\n", f.Handle, f.Into)
	}
	fmt.Fprintf(a.stdout, "changes are staged, nothing was committed: review with 'git diff --cached' and commit\n")
	if len(sandboxes) > 0 && len(unfinished) == 0 {
		fmt.Fprintf(a.stdout, "removed %d sandbox(es) and their wp/%s/* branches\n", len(sandboxes), s.feature)
	}
	if dest != "" {
		fmt.Fprintf(a.stdout, "journal archived to %s\n", dest)
	}
	for _, warning := range warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", warning)
	}
	if len(unfinished) > 0 {
		fmt.Fprintf(a.stdout, "\nstill open: %s\n", strings.Join(unfinishedNames(s), ", "))
	}
	return nil
}

func mergeConflictError(conflict *workspace.MergeConflict, journal string) *wpError {
	subject := conflict.Subject
	if subject == "" {
		subject = "the snapshots"
	}
	// A conflict in a graph of ten nodes has to say which of the ten it is: the step number is the
	// difference between "resume here" and "start over and hope".
	message := "%v"
	if conflict.Step > 0 {
		message = "step %d/%d: %v"
	}
	// The hint names the way out that exists: a real merge leaves the markers in the working tree
	// and a session, and the session is resumed or taken back. Telling a person to re-describe a
	// VERIFIED node with wp edit or wp fork was a lie - verified work is not re-described, it is
	// resolved - and the node that heard it had no such command available to it.
	err := errf(CodeConflict, message, conflict.Step, conflict.Total, conflict).
		withHint("nothing was changed; the real merge leaves the markers in the working tree and a session: " +
			"wp merge --continue resumes it, wp merge --abort takes it back")
	if len(conflict.Files) > 0 {
		err.hint = fmt.Sprintf("nothing was changed; conflicting files: %s. The real merge leaves the markers "+
			"in the working tree and a session: wp merge --continue resumes it, wp merge --abort takes it back "+
			"(journal: %s)", strings.Join(conflict.Files, ", "), journal)
	}
	return err.withCause(errors.New(conflict.Detail))
}

// dirtyPaths lists the paths git reports as changed in the working tree or the index.
func dirtyPaths(ws *workspace.Workspace) (map[string]bool, error) {
	lines, err := ws.StatusShort()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range lines {
		if len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if idx := strings.Index(path, " -> "); idx >= 0 {
			path = path[idx+len(" -> "):]
		}
		out[strings.Trim(path, "\"")] = true
	}
	return out, nil
}

// overlappingPaths returns the merge targets that hold uncommitted changes, in merge order.
func overlappingPaths(dirty map[string]bool, changes []workspace.FileChange) []string {
	var out []string
	for _, change := range changes {
		if dirty[change.Path] {
			out = append(out, change.Path)
		}
	}
	return out
}

func branchOf(a *app, ws *workspace.Workspace) string {
	if branch, err := ws.CurrentBranch(); err == nil {
		return branch
	}
	return a.branchName()
}

func sandboxesOf(nodes []*graph.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n.Worktree != "" {
			out = append(out, n.Worktree)
		}
	}
	return out
}

func nodeHandles(nodes []*graph.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.Short())
	}
	return out
}

func nodeIDsOf(nodes []*graph.Node) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

func unfinishedNames(s *streamState) []string {
	out := make([]string, 0)
	for _, n := range s.graph.Pending() {
		out = append(out, fmt.Sprintf("%s (%s)", n.Short(), s.graph.Status(n)))
	}
	return out
}

// unfinishedNamesForJSON lists handles only, for the machine contract.
func unfinishedNamesForJSON(s *streamState) []string {
	out := make([]string, 0)
	for _, n := range s.graph.Pending() {
		out = append(out, n.Short())
	}
	return out
}

func changeViews(changes []workspace.FileChange) []map[string]any {
	out := make([]map[string]any, 0, len(changes))
	for _, c := range changes {
		out = append(out, map[string]any{"status": c.Status, "path": c.Path})
	}
	return out
}

func printChanges(w io.Writer, changes []workspace.FileChange) {
	for _, c := range changes {
		symbol := map[string]string{"A": "+", "M": "~", "D": "-", "R": "»"}[c.Status]
		if symbol == "" {
			symbol = c.Status
		}
		fmt.Fprintf(w, "  %s %s\n", symbol, c.Path)
	}
}

// printChangeSet lists what the assembly brings, either as the A/M/D status of each path or as
// the counted form --stat asks for.
func printChangeSet(w io.Writer, changes []workspace.FileChange, counted workspace.DiffSummary, stat bool) {
	if !stat {
		printChanges(w, changes)
		return
	}
	fmt.Fprint(w, formatNumStat(counted))
}

// mergeGuard is the size bound wp merge checks before it stages a graph. Zero turns an axis off.
type mergeGuard struct {
	Files int `json:"max_files"`
	Lines int `json:"max_lines"`
}

// DefaultMergeGuard is the bound wp merge applies when the caller does not name one. It is a
// default, not a law: --max-files and --max-lines move it.
var DefaultMergeGuard = mergeGuard{Files: 50, Lines: 3000}

// guardLimits reads --max-files and --max-lines.
func guardLimits(in *invocation) (mergeGuard, error) {
	files, err := in.Int("max-files", DefaultMergeGuard.Files)
	if err != nil {
		return mergeGuard{}, err
	}
	lines, err := in.Int("max-lines", DefaultMergeGuard.Lines)
	if err != nil {
		return mergeGuard{}, err
	}
	return mergeGuard{Files: files, Lines: lines}, nil
}

// text words the bound for a message.
func (g mergeGuard) text() string {
	parts := make([]string, 0, 2)
	if g.Files > 0 {
		parts = append(parts, fmt.Sprintf("%d files", g.Files))
	}
	if g.Lines > 0 {
		parts = append(parts, fmt.Sprintf("%d lines", g.Lines))
	}
	if len(parts) == 0 {
		return "no limit"
	}
	return strings.Join(parts, " or ")
}

// changeSize renders the measured change for output, and says so when git could not measure it.
func changeSize(counted workspace.DiffSummary, err error) map[string]any {
	if err != nil {
		return map[string]any{"measured": false, "error": err.Error()}
	}
	return map[string]any{
		"measured": true, "files": counted.Files, "additions": counted.Additions,
		"deletions": counted.Deletions, "lines": counted.Lines(), "binary": counted.Binary,
	}
}

// exceeded words the axis the change passed, or returns empty for a change within the guard.
func (g mergeGuard) exceeded(size map[string]any) string {
	if measured, _ := size["measured"].(bool); !measured {
		return ""
	}
	files, _ := size["files"].(int)
	lines, _ := size["lines"].(int)
	overFiles := g.Files > 0 && files > g.Files
	overLines := g.Lines > 0 && lines > g.Lines
	switch {
	case overFiles && overLines:
		return fmt.Sprintf("%d files and %d lines", files, lines)
	case overFiles:
		return fmt.Sprintf("%d files", files)
	case overLines:
		return fmt.Sprintf("%d lines", lines)
	}
	return ""
}

// view is the guard as it appears in --json: the bound the caller asked for, the measurement and
// the verdict.
func (g mergeGuard) view(size map[string]any) map[string]any {
	detail := g.exceeded(size)
	return map[string]any{
		"max_files": g.Files, "max_lines": g.Lines, "limits": g.text(),
		"exceeded": detail != "", "detail": detail,
	}
}

func lastLine(block string) string {
	block = strings.TrimSpace(block)
	if block == "" {
		return ""
	}
	lines := strings.Split(block, "\n")
	return lines[len(lines)-1]
}

// stagedVsHead returns the paths whose staged content differs from HEAD - the work that lives only
// in the index. Porcelain status encodes the index side in the first column.
func stagedVsHead(ws *workspace.Workspace) (map[string]bool, error) {
	lines, err := ws.StatusShort()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range lines {
		if len(line) < 4 || line[0] == ' ' || line[0] == '?' {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if idx := strings.Index(path, " -> "); idx >= 0 {
			path = path[idx+len(" -> "):]
		}
		out[strings.Trim(path, "\"")] = true
	}
	return out, nil
}

// joinList words a path list, bounded: a guard that prints a wall of text is not read either.
// changePaths is the path list of an assembly, sorted and deduplicated: it is the part of the
// branch that this merge is responsible for, and the only part a later "is it still there?" question
// may be asked about.
func changePaths(changes []workspace.FileChange) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, ch := range changes {
		if seen[ch.Path] {
			continue
		}
		seen[ch.Path] = true
		out = append(out, ch.Path)
	}
	sort.Strings(out)
	return out
}

func joinList(paths []string) string {
	shown, more := paths, ""
	if len(shown) > 6 {
		more = fmt.Sprintf(" (+%d more)", len(shown)-6)
		shown = shown[:6]
	}
	return strings.Join(shown, ", ") + more
}

// mergeSession is the state a conflicted merge leaves behind: which step died, what the assembly
// had accumulated before it, what the index looked like before the conflict was applied, and the
// files that carry the markers. It lives in .waypoint/merge/<feature>.json - state, not journal:
// the journal records the session opening (MERGE_STARTED) and its end (GRAPH_MERGED), and the file
// carries what only the moment knows.
type mergeSession struct {
	Feature string `json:"feature"`
	// Phase is which axis the conflict lives on: "chain" is a conflict inside the assembly (the
	// session resumes at the step that died), "branch" is the assembled graph against the state of
	// the developer branch (the session resumes at the resolution the person left in the index).
	Phase       string   `json:"phase"`
	Step        int      `json:"step"`
	Total       int      `json:"total"`
	Commits     []string `json:"commits"`
	Handles     []string `json:"handles"`
	Accumulated string   `json:"accumulated"`
	Base        string   `json:"base"`
	Head        string   `json:"head"`
	// Combined is the assembled graph commit a branch-phase session resumes from: the resolution
	// is the merge of the branch with this, and the tail of the merge runs on the result.
	Combined    string       `json:"combined,omitempty"`
	Folded      []foldedPair `json:"folded,omitempty"`
	IndexBefore string       `json:"index_before"`
	Files       []string     `json:"files"`
}

// sessionPath is the file the session lives in.
func sessionPath(l layout, feature string) string {
	return filepath.Join(l.base(), "merge", feature+".json")
}

// writeSessionFile records the session; the directory is created because a stream that never
// conflicted has no merge directory yet.
func writeSessionFile(l layout, sess mergeSession) error {
	dir := filepath.Dir(sessionPath(l, sess.Feature))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(sessionPath(l, sess.Feature), body, 0o644)
}

// readSessionFile loads the session, or reports that there is none: a --continue without a
// conflict behind it is a question with no answer, and the question is the useful part.
// sessionFromJournal rebuilds what an assembly session was from the records that opened it, for the
// case the scratch file no longer exists: a fresh clone, a worktree that never had it, or an
// 'rm -rf .waypoint/merge'. The journal knows the nodes, the base, the step count and the index the
// session started from; git knows which paths are still unmerged. That is enough to resume or to take
// the change back, which is the whole promise of a session.
//
// It answers nil when the journal holds no unfinished session, so the caller's refusal stays honest.
func (a *app) sessionFromJournal(s *streamState, ws *workspace.Workspace) (*mergeSession, error) {
	nodeIDs, base, steps, indexBefore, open := s.graph.OpenMerge()
	if !open {
		return nil, nil
	}
	sess := &mergeSession{
		Feature: s.feature, Phase: "chain", Total: steps, Base: base,
		Commits: make([]string, 0, len(nodeIDs)),
		Handles: make([]string, 0, len(nodeIDs)),
	}
	for _, id := range nodeIDs {
		n, ok := s.graph.Get(id)
		if !ok || n.Commit == "" {
			// A node the graph no longer holds, or one with no snapshot, means the plan cannot be
			// replayed: say which step is missing instead of assembling a different graph and
			// calling it the same session.
			return nil, errf(CodeState, "the merge session of stream %q names a node that has no snapshot",
				s.feature).
				withHint("wp merge --abort restores the index, then wp merge starts a new session")
		}
		sess.Commits = append(sess.Commits, n.Commit)
		sess.Handles = append(sess.Handles, handle(n))
	}
	sess.Files = ws.UnmergedPaths()
	// The index the session started from is a recorded fact, and it is the only thing that can make
	// an abort honest after the cache is gone: the tree the working copy holds now is the conflict.
	sess.IndexBefore = indexBefore
	if sess.IndexBefore == "" {
		if head, err := ws.HeadCommit(); err == nil {
			sess.IndexBefore = head
		}
	}
	// The resolution commit needs the branch tip the session was built against. Git still knows it.
	if head, err := ws.HeadCommit(); err == nil {
		sess.Head = head
	}
	// The accumulated state of a half-run assembly is derivable: it is what the same chain produces
	// up to the step that conflicts. Recomputing it is what makes the resume exact rather than
	// approximate, and the chain is a pure function of the recorded base and snapshots.
	if len(sess.Commits) > 0 {
		if _, conflict, cerr := ws.ChainMerge(base, sess.Commits, func(i int) string {
			if i < len(sess.Handles) {
				return "node " + sess.Handles[i]
			}
			return "node"
		}); cerr == nil && conflict != nil {
			sess.Accumulated = conflict.Accumulated
			sess.Step, sess.Total = conflict.Step, conflict.Total
			// The paths that conflicted are part of the plan, not of the working copy: after the
			// operator resolved and staged them, git no longer reports them as unmerged, and the
			// guard against destroying uncommitted work has to know which files the session owns.
			if len(conflict.Files) > 0 {
				sess.Files = conflict.Files
			}
		}
	}
	if sess.Step < 1 {
		sess.Step = 1
	}
	if sess.Total < sess.Step {
		sess.Total = len(sess.Commits)
	}
	return sess, nil
}

func readSessionFile(l layout, feature string) (*mergeSession, error) {
	body, err := os.ReadFile(sessionPath(l, feature))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var sess mergeSession
	if err := json.Unmarshal(body, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

// removeSessionFile takes the session file away; a missing file is not an error.
func removeSessionFile(l layout, feature string) {
	os.Remove(sessionPath(l, feature))
}

// leaveConflict puts the conflict where a person can resolve it: the markers in the index and the
// working tree, the session in its file, and a message that names the step and the way out.
func leaveConflict(a *app, ws *workspace.Workspace, l layout, s *streamState,
	conflict *workspace.MergeConflict, commits, handles []string, base, head string) error {
	indexBefore, err := ws.CurrentIndexTree()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if err := ws.ApplyTree(conflict.Tree); err != nil {
		return errf(CodeGit, "the conflict could not be left in the working tree: %v", err)
	}
	sess := mergeSession{
		Feature: s.feature, Phase: "chain", Step: conflict.Step, Total: conflict.Total,
		Commits: commits, Handles: handles,
		Accumulated: conflict.Accumulated, Base: base, Head: head,
		IndexBefore: indexBefore, Files: conflict.Files,
	}
	if err := writeSessionFile(l, sess); err != nil {
		return errf(CodeIO, "the conflict is in the working tree but the session file is not: %v", err)
	}
	out := errf(CodeConflict, "step %d/%d: %v", conflict.Step, conflict.Total, conflict).
		withHint("the markers are in the working tree: resolve them, then wp merge --continue; " +
			"wp merge --abort restores the index and takes the session back")
	if len(conflict.Files) > 0 {
		out = out.withNote("conflicting files: %s", strings.Join(conflict.Files, ", "))
	}
	return out
}

// leaveBranchConflict is the session for the other axis: the assembly finished, and the conflict
// is between the assembled graph and the state of the developer branch. The markers go into the
// working tree, the session remembers the assembly, and --continue runs the tail of the merge on
// the resolution - the same guards, the same records, the same cleanup as a first attempt.
func leaveBranchConflict(a *app, ws *workspace.Workspace, l layout, s *streamState,
	conflict *workspace.MergeConflict, head, combined string, folded []foldedPair) error {
	indexBefore, err := ws.CurrentIndexTree()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if err := ws.ApplyTree(conflict.Tree); err != nil {
		return errf(CodeGit, "the conflict could not be left in the working tree: %v", err)
	}
	sess := mergeSession{
		Feature: s.feature, Phase: "branch", Head: head, Combined: combined,
		Folded: folded, IndexBefore: indexBefore, Files: conflict.Files,
	}
	if err := writeSessionFile(l, sess); err != nil {
		return errf(CodeIO, "the conflict is in the working tree but the session file is not: %v", err)
	}
	out := errf(CodeConflict, "%v", conflict).
		withHint("the branch changed after the stream was planned and the markers are in the working tree: " +
			"resolve them, then wp merge --continue; wp merge --abort restores the index and takes the session back")
	if len(conflict.Files) > 0 {
		out = out.withNote("conflicting files: %s", strings.Join(conflict.Files, ", "))
	}
	return out
}

// cmdMergeResume finishes a conflicted merge: the resolution is the current index, committed as
// the step the session died on, and the assembly continues from the next node. A second conflict
// reopens the session at its new step; the graph that finished runs the same guards, records and
// cleanup as the first attempt, because it is the same function.
func cmdMergeResume(a *app, in *invocation) error {
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	l := layout{root: a.root}
	opts := workspace.DiffOptions{Exclude: in.Strings("exclude")}
	archived := l.archived(s.feature)

	sess, err := readSessionFile(l, s.feature)
	if err != nil {
		return errf(CodeIO, "cannot read the merge session: %v", err)
	}
	if sess == nil {
		// The scratch file is a cache. The session itself is the journal's unfinished
		// MERGE_STARTED plus the wp/merge ref, and a lost .waypoint directory must not turn a
		// resumable assembly into "no session to continue".
		if sess, err = a.sessionFromJournal(s, ws); err != nil {
			return err
		}
	}
	if sess == nil {
		return errf(CodeState, "stream %q has no merge session to continue", s.feature).
			withHint("run wp merge; a session exists only after a conflict")
	}

	verified, err := s.graph.Verified()
	if err != nil {
		return errf(CodeCycle, "%v", err)
	}

	// The branch phase: the assembly finished and the conflict was against the state of the
	// developer branch. The resolution is the index, and the tail of the merge runs on it - the
	// same guards, the same records, the same cleanup as a first attempt.
	if sess.Phase == "branch" {
		if remaining := markersRemain(ws, sess.Files); len(remaining) > 0 {
			return errf(CodeState, "%d file(s) still carry conflict markers: %s",
				len(remaining), strings.Join(remaining, ", ")).
				withHint("resolve them, stage them, then wp merge --continue; wp merge --abort takes the session back")
		}
		resolved, err := ws.CurrentIndexTree()
		if err != nil {
			return errf(CodeGit, "%v", err)
		}
		// The resolution is staged by the person who resolved it, and the assembled tree carries its
		// answer: the guard protects uncommitted work, and the resolution is not work to protect.
		return a.applyAssembly(in, s, ws, l, verified, sess.Head, resolved, opts, archived, sess.Files, sess.Folded)
	}

	// The chain phase: the graph must be the graph the session opened on. A node verified or
	// removed since the conflict changes the chain the resolution belongs to. The comparison is
	// against the chain, not against every verified node: the session was opened on the frontier,
	// and folding is the rule the whole assembly runs on.
	chain, _ := assemblyChain(s.graph, verified)
	commits := make([]string, 0, len(chain))
	for _, n := range chain {
		commits = append(commits, n.Commit)
	}
	if len(commits) != len(sess.Commits) {
		return errf(CodeState, "the graph changed since the merge session opened: the chain is %d step(s) now, the session holds %d",
			len(commits), len(sess.Commits)).
			withHint("wp merge --abort takes the session back, then wp merge starts a new one")
	}

	// The resolution is the index: if the markers are still in it, there is nothing to resume.
	if remaining := markersRemain(ws, sess.Files); len(remaining) > 0 {
		return errf(CodeState, "%d file(s) still carry conflict markers: %s",
			len(remaining), strings.Join(remaining, ", ")).
			withHint("resolve them, stage them, then wp merge --continue; wp merge --abort takes the session back")
	}
	resolved, err := ws.CurrentIndexTree()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	resolution, err := ws.CommitTree(resolved,
		[]string{sess.Accumulated, sess.Commits[sess.Step-1]},
		fmt.Sprintf("wp: resolve step %d of %d for stream %s", sess.Step, sess.Total, s.feature))
	if err != nil {
		return errf(CodeIO, "cannot record the resolution: %v", err)
	}

	rest := sess.Commits[sess.Step:]
	offset := sess.Step
	combined, conflict, err := ws.ChainMerge(resolution, rest, func(i int) string {
		return "node " + sess.Handles[offset+i]
	})
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	if conflict != nil {
		// The session moves to the new step: the resolution that was just committed is the
		// accumulation the next conflict builds on.
		sess.Step += conflict.Step
		sess.Accumulated = resolution
		sess.Files = conflict.Files
		sess.Total = len(commits)
		if err := writeSessionFile(l, *sess); err != nil {
			return errf(CodeIO, "the second conflict could not be recorded: %v", err)
		}
		if err := ws.ApplyTree(conflict.Tree); err != nil {
			return errf(CodeGit, "the second conflict could not be left in the working tree: %v", err)
		}
		return errf(CodeConflict, "step %d/%d: %v", sess.Step, sess.Total, conflict).
			withHint("the markers are in the working tree: resolve them, then wp merge --continue; " +
				"wp merge --abort restores the index and takes the session back")
	}
	return a.finishMerge(in, s, ws, l, verified, sess.Head, combined, opts, archived, sess.Files, nil)
}

// cmdMergeAbort takes the session back: the index and the working tree go back to what they were
// before the conflict was applied, the session file and the ref go away, and the stream is as it
// was - the assembly never happened, so there is nothing to undo in the journal.
func cmdMergeAbort(a *app, in *invocation) error {
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	l := layout{root: a.root}
	sess, err := readSessionFile(l, s.feature)
	if err != nil {
		return errf(CodeIO, "cannot read the merge session: %v", err)
	}
	if sess == nil {
		if sess, err = a.sessionFromJournal(s, ws); err != nil {
			return err
		}
	}
	if sess == nil {
		return errf(CodeState, "stream %q has no merge session to abort", s.feature).
			withHint("a session exists only after a conflict; wp status shows the stream")
	}
	if err := ws.ApplyTree(sess.IndexBefore); err != nil {
		return errf(CodeGit, "the index could not be restored: %v", err)
	}
	if err := ws.DropSessionRef(s.feature); err != nil {
		return errf(CodeIO, "the session ref could not be removed: %v", err)
	}
	removeSessionFile(l, s.feature)
	if _, err := s.ledger.Record(ledger.KindMergeAborted, uuid.Nil(),
		ledger.MergeAborted{Phase: orDefault(sess.Phase, "chain"), Reason: "wp merge --abort"}); err != nil {
		return errf(CodeIO, "the index was restored but the journal rejected the abort: %v", err)
	}
	if a.json {
		return a.emit("merge", map[string]any{
			"stream": s.feature, "aborted": true, "step": sess.Step, "total": sess.Total,
			"next_command": "wp merge",
		})
	}
	fmt.Fprintf(a.stdout, "aborted the merge session of stream %s at step %d/%d\n", s.feature, sess.Step, sess.Total)
	fmt.Fprintln(a.stdout, "the index and the working tree are back where the session started")
	fmt.Fprintln(a.stdout, "next: wp merge")
	return nil
}

// markersRemain lists the files whose staged content still carries a conflict marker: the
// resolution is not a resolution until the markers are gone.
// orDefault keeps a report honest when a value is absent: the phase of a session reconstructed from
// the journal is known only if the record said so.
func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func markersRemain(ws *workspace.Workspace, files []string) []string {
	var out []string
	for _, file := range files {
		res, err := ws.Git().Run(nil, ws.Root(), "show", ":"+file)
		if err != nil {
			continue // the file left the index: resolved by removal
		}
		if strings.Contains(res.Out(), "<<<<<<<") {
			out = append(out, file)
		}
	}
	return out
}

// assemblyChain is the list of snapshots the assembly merges, and the fold report for the nodes
// it skips. The chain is the frontier - the maximal verified nodes, because a join's snapshot
// already holds its parents' merged state - plus any covered node whose current snapshot a
// frontier node was not built on: folding that would drop its change, and the merge that loses a
// re-verified parent's work is exactly the quiet failure this command exists to prevent.
func assemblyChain(g *graph.Graph, verified []*graph.Node) ([]*graph.Node, []foldedPair) {
	frontier := g.Frontier()
	frontierIDs := make(map[uuid.UUID]bool, len(frontier))
	for _, n := range frontier {
		frontierIDs[n.ID] = true
	}
	chain := make([]*graph.Node, 0, len(verified))
	folded := make([]foldedPair, 0, len(verified))
	for _, n := range verified {
		if frontierIDs[n.ID] {
			chain = append(chain, n)
			continue
		}
		into := g.CoveringFrontier(n, frontier)
		drifted := false
		if into != nil {
			for _, p := range g.DriftedParents(into) {
				if p == n.ID {
					drifted = true
				}
			}
		}
		if into == nil || drifted {
			chain = append(chain, n)
			continue
		}
		folded = append(folded, foldedPair{Handle: handle(n), Into: handle(into)})
	}
	return chain, folded
}

// foldedPair names a node the assembly did not merge separately because a maximal descendant
// already holds its change: "folded into" is the report the fold earns, because a merge that
// silently skipped a node is a merge whose record lies about what went into the branch.
type foldedPair struct {
	Handle string `json:"handle"`
	Into   string `json:"into"`
}

// foldedViews renders the fold report for the document: what was folded, and into which node.
func foldedViews(folded []foldedPair) []map[string]any {
	out := make([]map[string]any, 0, len(folded))
	for _, f := range folded {
		out = append(out, map[string]any{"handle": f.Handle, "into": f.Into})
	}
	return out
}
