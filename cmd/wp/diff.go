package main

import (
	"fmt"
	"waypoint/internal/workspace"
)

// cmdDiff answers the one question wp status deliberately does not: what exactly diverged between
// the work this stream landed and the branch as it stands. The split is the point. 'wp status' is
// the read every agent runs in a loop, so it computes a state ("committed", "staged", "the branch
// has moved on") and stops; the file-level comparison is a command the operator calls by name, and
// the report points at it.
func cmdDiff(a *app, in *invocation) error {
	if !in.Bool("applied") {
		return errf(CodeBadArgs, "wp diff needs --applied").
			withHint("wp diff --applied [--stat]: how the work this stream landed differs from the branch now")
	}
	if len(in.args) > 0 {
		return errf(CodeBadArgs, "wp diff --applied takes no arguments").
			withHint("wp diff --applied [--stat]")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	view := appliedView(a, s)
	paths := s.graph.MergedPaths()
	tree, _ := view["tree"].(string)
	state, _ := view["state"].(string)
	if view["count"].(int) == 0 || tree == "" {
		return errf(CodeState, "stream %q has landed no work on any branch", s.feature).
			withHint("wp merge stages the verified nodes first; wp diff --applied compares what landed with the branch")
	}
	if len(paths) == 0 {
		// A journal assembled before the record carried its paths cannot answer the question at all,
		// and inventing an empty comparison would read as "nothing diverged".
		return errf(CodeState, "the assembly of stream %q recorded no file list", s.feature).
			withHint("journals written by wp 0.4.x say how much landed but not which files; compare with 'git diff %s HEAD'",
				shortCommit(tree))
	}
	headTree, err := ws.HeadTree()
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	changes, summary, err := ws.DiffPaths(tree, headTree, paths)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}

	if a.json {
		return a.emit("diff", map[string]any{
			"stream": s.feature, "kind": "applied", "state": state,
			"branch": view["branch"], "tree": tree, "head": headTree,
			"paths": paths, "changes": changeViews(changes), "summary": summaryView(summary),
			"diverged": len(changes) > 0, "next_command": "wp merge --dry-run",
		})
	}
	fmt.Fprintf(a.stdout, "applied work of stream %s on %s: %s\n", s.feature, view["branch"], state)
	if len(changes) == 0 {
		fmt.Fprintf(a.stdout, "the branch carries all %d landed file(s) unchanged\n", len(paths))
		return nil
	}
	printChangeSet(a.stdout, changes, summary, in.Bool("stat"))
	fmt.Fprintf(a.stdout, "%d of %d landed file(s) differ from the branch\n", len(changes), len(paths))
	return nil
}

// summaryView renders a diff measurement for the document.
func summaryView(summary workspace.DiffSummary) map[string]any {
	return map[string]any{
		"files": summary.Files, "additions": summary.Additions,
		"deletions": summary.Deletions, "binary": summary.Binary,
	}
}

// diffHintFor is the phrase every report uses when it sends a reader to this command. Naming it in
// one place is what keeps a hint from promising a command that does not exist - the mistake that
// lived in 'wp docs' for two releases.
const diffHintFor = "wp diff --applied"
