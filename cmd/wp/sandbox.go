package main

import (
	"path/filepath"
	"strings"
	"waypoint/internal/workspace"
)

// A node sandbox is a disposable working copy: .waypoint/worktrees/<stream>/<handle>, checked out
// on the temporary branch wp/<stream>/<handle> and deleted by wp merge. Everything wp owns - the
// journal, the graph, the stream selection, the index of the developer branch - belongs to the
// repository root, so a state change typed from inside a sandbox means one of two bad things:
// writing a second .waypoint next to the real one, or recording work on a branch wp is about to
// throw away. A mutating command therefore refuses, and says where it wants to be typed.
//
// The rule is about the working copy, not about who types: an agent working on a node must stay
// able to read its own graph, so the read-only commands - version, status, graph, next, inspect,
// stream list - keep working from anywhere, and read the state of the repository the sandbox was
// cut from (see journalRoot).
//
// Two facts identify a sandbox and either one is enough:
//
//  1. the resolved repository root lies inside a .waypoint/worktrees/ directory;
//  2. HEAD is on a branch carrying the prefix wp/ that names a node branch.
//
// The first catches a worktree of this repository, even with a detached HEAD; the second catches a
// sandbox that was moved or copied elsewhere, and a developer who checked out a node branch.

// splitPath cuts a path into the slash-separated segments the rule reads.
func splitPath(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
}

// worktreesIndex returns the position of the "worktrees" segment of a .waypoint/worktrees pair, or
// 0 when the path holds no such pair. Segments of an absolute path start at 1, so 0 is unambiguous.
func worktreesIndex(segs []string) int {
	for i := 1; i < len(segs); i++ {
		if segs[i-1] == dirName && segs[i] == "worktrees" {
			return i
		}
	}
	return 0
}

// insideWorktrees reports whether a path lies under a .waypoint/worktrees directory.
func insideWorktrees(path string) bool { return worktreesIndex(splitPath(path)) > 0 }

// sandboxRoot is the repository a sandbox path was cut from: everything before its .waypoint
// directory. It is "" for a path that is not a sandbox.
func sandboxRoot(path string) string {
	segs := splitPath(path)
	i := worktreesIndex(segs)
	if i == 0 {
		return ""
	}
	return filepath.FromSlash(strings.Join(segs[:i-1], "/"))
}

// journalRoot is the root a working copy takes as its repository. Inside a sandbox that is the
// repository the sandbox came from: .waypoint is gitignored, so a sandbox carries no journal of its
// own, and a read from there would otherwise report an empty graph and lose the sandbox path the
// journal records. Outside a sandbox, and when the parent directory is not a wp store, nothing
// moves.
func journalRoot(root string) string {
	main := sandboxRoot(root)
	if main == "" || !fileExists(filepath.Join(main, dirName, "worktrees")) {
		return root
	}
	return main
}

// guardOutsideSandbox is the rule stated once for every mutating command: refuse, name the fact
// that made this working copy a sandbox, and point at the directory to type the command from.
//
// A directory git does not resolve as a repository is not the sandbox's business: the command
// itself reports "not inside a git repository", with the code that belongs to that failure.
func (a *app) guardOutsideSandbox(name string) error {
	ws, err := a.repo()
	if err != nil {
		return nil
	}
	discovered := ws.Root()
	switch {
	case insideWorktrees(discovered):
		return sandboxPathRefusal(name, discovered)
	case strings.HasPrefix(a.branchName(), workspace.BranchPrefix):
		return sandboxBranchRefusal(name, a.branchName())
	}
	return nil
}

// sandboxPathRefusal is rule 1: the working copy resolves to a repository root under
// .waypoint/worktrees, which is where wp puts sandboxes and nowhere a journal lives.
func sandboxPathRefusal(name, discovered string) *wpError {
	refusal := errf(CodeSandbox, "wp %s changes state and cannot run from inside a node sandbox: "+
		"this working copy is one, its repository root is %s", name, discovered)
	root := sandboxRoot(discovered)
	if root == "" {
		return refusal.withHint("run 'wp %s' from the repository root; a sandbox holds the work of one node "+
			"and wp deletes it at merge", name)
	}
	return refusal.withHint("run 'wp %s' from the repository root %s: write the node's change inside the "+
		"sandbox, then run wp again there", name, root)
}

// sandboxBranchRefusal is rule 2: HEAD carries a node branch, so this working copy is the sandbox
// of a node even when its directory moved out of .waypoint/worktrees.
func sandboxBranchRefusal(name, branch string) *wpError {
	return errf(CodeSandbox, "wp %s changes state and cannot run from inside a node sandbox: "+
		"HEAD is on %s, a temporary branch wp deletes at merge", name, branch).
		withHint("run 'wp %s' from the repository root, on your own branch: branches under %s are wp's "+
			"scratch state", name, workspace.BranchPrefix+"*")
}
