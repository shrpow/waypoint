package workspace

import (
	"fmt"
	"strings"
)

// Sandbox is the isolated working directory of one node.
//
// Each node runs in its own git worktree on a temporary branch wp/<stream>/<handle>,
// built from the snapshots of its parents. The branch and directory exist only while
// the node is being worked on: wp merge applies the result to the developer branch and
// deletes both, leaving no commit behind.
type Sandbox struct {
	// Path is the absolute worktree directory inside .waypoint/worktrees/.
	Path string
	// Branch is the temporary branch name wp/<stream>/<handle>.
	Branch string
	// BaseCommit is the commit the sandbox starts from: the merged snapshots of the
	// node parents, or the stream base commit for a root node.
	BaseCommit string
	// Reused reports whether the sandbox already existed and was not rebuilt.
	Reused bool
}

// BranchPrefix marks the branches wp owns. Everything under it is wp's scratch state: created
// by wp start, moved by wp verify and wp replay, deleted by wp merge. A developer branch never
// carries it, which is how the CLI can tell "working on a node" from "working on the project"
// and refuse to change state from the former.
const BranchPrefix = "wp/"

// BranchName builds the temporary branch name of a node. The handle is the tail of the
// UUIDv7, which is unique per node and short enough to stay readable in git output.
func BranchName(feature, handle string) string {
	return BranchPrefix + feature + "/" + handle
}

// MergeConflict describes commits that cannot be combined.
type MergeConflict struct {
	// Subject names the input that failed, usually a node handle, so the message points at
	// a node of the graph rather than at a bare object id.
	Subject string
	// Parents are the commits that were being merged when the conflict appeared.
	Parents []string
	// Files lists the conflicted paths reported by git.
	Files []string
	// Detail is git's own output, kept for wp start and wp inspect.
	Detail string
	// Step and Total number the failing assembly step, so a conflict in a graph of ten nodes says
	// which of the ten it is: "step 3/10" is actionable, "a conflict happened" is not.
	Step  int
	Total int
	// Accumulated is the assembly state before the failing step: what 'wp merge --continue' builds
	// the resolution onto.
	Accumulated string
	// Tree is the conflicted tree merge-tree wrote: its files carry the markers, and the session
	// puts them in the index so a person resolves where the conflict is.
	Tree string
}

func (e *MergeConflict) Error() string {
	var b strings.Builder
	if e.Subject != "" {
		fmt.Fprintf(&b, "%s: ", e.Subject)
	}
	fmt.Fprintf(&b, "snapshots of %s conflict", shortCommits(e.Parents))
	if len(e.Files) > 0 {
		fmt.Fprintf(&b, " in %s", strings.Join(e.Files, ", "))
	}
	return b.String()
}

func shortCommits(commits []string) string {
	out := make([]string, 0, len(commits))
	for _, c := range commits {
		if len(c) > 8 {
			c = c[:8]
		}
		out = append(out, c)
	}
	return strings.Join(out, ", ")
}

// worktreeEntry is one registration from 'git worktree list --porcelain'.
type worktreeEntry struct {
	path     string
	branch   string // bare branch name, empty for detached entries
	head     string
	prunable bool
}
