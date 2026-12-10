package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestChainMergeCombinesSnapshots is the assembly half of wp merge: independent node
// snapshots become one commit, and a snapshot already contained in the chain adds nothing.
func TestChainMergeCombinesSnapshots(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")
	snapB := snapshotBranch(t, git, dir, "node-b", base, "b.txt")

	combined, conflict, err := w.ChainMerge(base, []string{snapA, snapB}, func(i int) string {
		return []string{"node-a", "node-b"}[i]
	})
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	if conflict != nil {
		t.Fatalf("unexpected conflict: %v", conflict)
	}
	files := strings.Join(treeFiles(t, git, dir, combined), " ")
	for _, want := range []string{"base.txt", "a.txt", "b.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("the assembled tree misses %s: %s", want, files)
		}
	}

	// Re-applying an already merged snapshot must be a no-op, not a second merge commit.
	again, _, err := w.ChainMerge(combined, []string{snapA}, nil)
	if err != nil {
		t.Fatalf("idempotent chain: %v", err)
	}
	if again != combined {
		t.Errorf("the chain moved to %s, want %s unchanged", short8(again), short8(combined))
	}

	// A dependent snapshot already contains its parent: merging both adds nothing.
	child := snapshotBranch(t, git, dir, "node-child", snapA, "child.txt")
	withChild, _, err := w.ChainMerge(base, []string{snapA, child}, nil)
	if err != nil {
		t.Fatalf("child chain: %v", err)
	}
	if head := mustGit(t, git, dir, "ls-tree", "-r", "--name-only", withChild); !strings.Contains(head, "child.txt") {
		t.Errorf("the dependent snapshot is missing: %s", head)
	}
}

func TestChainMergeNamesTheConflictingNode(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranchWith(t, git, dir, "node-a", base, "shared.txt", "one way\n")
	snapB := snapshotBranchWith(t, git, dir, "node-b", base, "shared.txt", "other way\n")

	_, conflict, err := w.ChainMerge(base, []string{snapA, snapB}, func(i int) string {
		if i == 1 {
			return "node-b"
		}
		return "node-a"
	})
	if err != nil {
		t.Fatalf("chain error: %v", err)
	}
	if conflict == nil {
		t.Fatal("expected a conflict")
	}
	if conflict.Subject != "node-b" {
		t.Errorf("subject = %q, want the node that could not be merged", conflict.Subject)
	}
	if !strings.Contains(conflict.Error(), "node-b") || !strings.Contains(conflict.Error(), "shared.txt") {
		t.Errorf("the message must name the node and the file: %v", conflict)
	}
}

func TestMergeIntoKeepsLaterBranchWork(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	// The developer commits unrelated work after the stream was planned.
	if err := os.WriteFile(filepath.Join(dir, "branch-only.txt"), []byte("human work\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, dir, "add", "branch-only.txt")
	mustGit(t, git, dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid",
		"commit", "-qm", "unrelated work on the branch")
	head := mustGit(t, git, dir, "rev-parse", "HEAD")
	if head == base {
		t.Fatal("the fixture branch did not move")
	}

	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")
	combined, _, err := w.ChainMerge(base, []string{snapA}, nil)
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	tree, conflict, err := w.MergeInto(head, combined)
	if err != nil {
		t.Fatalf("merge into head: %v", err)
	}
	if conflict != nil {
		t.Fatalf("unexpected conflict: %v", conflict)
	}
	files := strings.Join(treeFiles(t, git, dir, tree), " ")
	for _, want := range []string{"a.txt", "branch-only.txt", "base.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("the merged tree lost %s: %s", want, files)
		}
	}
}

func TestApplyTreeStagesAndRollbackRestores(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")
	combined, _, err := w.ChainMerge(base, []string{snapA}, nil)
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	tree, _, err := w.MergeInto(base, combined)
	if err != nil {
		t.Fatalf("merge into: %v", err)
	}

	before, err := w.CurrentIndexTree()
	if err != nil {
		t.Fatalf("index tree: %v", err)
	}
	if err := w.ApplyTree(tree); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// The change is staged, HEAD did not move, and the file is on disk.
	if head := mustGit(t, git, dir, "rev-parse", "HEAD"); head != base {
		t.Errorf("HEAD moved to %s: wp must not commit", short8(head))
	}
	if status := mustGit(t, git, dir, "status", "--porcelain"); !strings.Contains(status, "A  a.txt") {
		t.Errorf("the assembled change is not staged: %q", status)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Errorf("the working tree was not updated: %v", err)
	}

	// Rollback restores exactly the previous index and tree.
	if err := w.ApplyTree(before); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if status := mustGit(t, git, dir, "status", "--porcelain"); status != "" {
		t.Errorf("rollback left changes behind: %q", status)
	}
	if after, err := w.CurrentIndexTree(); err != nil || after != before {
		t.Errorf("index tree after rollback = %s (%v), want %s", after, err, short8(before))
	}
}

func TestDiffTreesAndStats(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")
	combined, _, err := w.ChainMerge(base, []string{snapA}, nil)
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	changes, err := w.DiffTrees(base, combined+"^{commit}", DiffOptions{})
	if err != nil {
		// DiffTrees accepts a commit id as well, which is what callers pass.
		changes, err = w.DiffTrees(base, combined, DiffOptions{})
	}
	if err != nil {
		t.Fatalf("diff trees: %v", err)
	}
	if len(changes) != 1 || changes[0].Status != "A" || changes[0].Path != "a.txt" {
		t.Errorf("DiffTrees = %+v, want one added a.txt", changes)
	}
	stat, err := w.DiffStatBetween(base, combined, DiffOptions{})
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !strings.Contains(stat, "a.txt") || !strings.Contains(stat, "insertion") {
		t.Errorf("stat = %q", stat)
	}
}

func TestBranchHeadAndCommitsBetween(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")
	wt := sideWorktree(dir, "node-a")
	if err := os.WriteFile(filepath.Join(wt, "a2.txt"), []byte("second\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, wt, "add", "a2.txt")
	mustGit(t, git, wt, "commit", "-qm", "second snapshot")
	second := mustGit(t, git, wt, "rev-parse", "HEAD")

	head, err := w.BranchHead("node-a")
	if err != nil {
		t.Fatalf("branch head: %v", err)
	}
	if head != second {
		t.Errorf("BranchHead = %s, want %s", short8(head), short8(second))
	}
	if _, err := w.BranchHead("no-such-branch"); err == nil {
		t.Error("a missing branch must be an error")
	}

	commits, err := w.CommitsBetween(base, head)
	if err != nil {
		t.Fatalf("commits: %v", err)
	}
	if len(commits) != 2 || commits[0] != snapA || commits[1] != second {
		t.Errorf("CommitsBetween = %v, want both snapshots oldest first", shortCommitsForList(commits))
	}
	empty, err := w.CommitsBetween(head, head)
	if err != nil || len(empty) != 0 {
		t.Errorf("no commits between a commit and itself, got %v (%v)", empty, err)
	}
}

func shortCommitsForList(commits []string) []string {
	out := make([]string, 0, len(commits))
	for _, c := range commits {
		out = append(out, short8(c))
	}
	return out
}

func TestCherryPickCarriesPatchAndAbortsOnConflict(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	// The patch of node-a: one commit adding a file.
	snapA := snapshotBranch(t, git, dir, "node-a", base, "a.txt")

	// The sandbox of a dependent node, started from a different base.
	sandbox, err := w.Prepare(Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat", "aa11bb22"),
		Branch:     BranchName("feat", "aa11bb22"),
		BaseCommit: base,
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sandbox.Path, "own.txt"), []byte("node work\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := w.Snapshot(sandbox.Path, "wp: node snapshot", false); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	ownCommit, err := w.HeadAt(sandbox.Path)
	if err != nil {
		t.Fatalf("head: %v", err)
	}

	// A clean replay of the parent patch onto a new base.
	newBase, _, err := w.ChainMerge(base, []string{snapA}, nil)
	if err != nil {
		t.Fatalf("new base: %v", err)
	}
	if err := w.ResetHard(sandbox.Path, newBase); err != nil {
		t.Fatalf("reset: %v", err)
	}
	head, conflict, err := w.CherryPick(sandbox.Path, []string{ownCommit})
	if err != nil {
		t.Fatalf("cherry-pick: %v", err)
	}
	if conflict != nil {
		t.Fatalf("unexpected conflict: %v", conflict)
	}
	message := mustGit(t, git, sandbox.Path, "log", "-1", "--format=%B")
	if !strings.Contains(message, "cherry picked from commit "+ownCommit) {
		t.Errorf("the replay must record its origin: %q", message)
	}
	for _, file := range []string{"a.txt", "own.txt"} {
		if _, err := os.Stat(filepath.Join(sandbox.Path, file)); err != nil {
			t.Errorf("the replayed sandbox is missing %s: %v", file, err)
		}
	}
	if mustGit(t, git, sandbox.Path, "rev-parse", "HEAD") != head {
		t.Error("CherryPick must return the new tip")
	}

	// A conflicting replay: the sandbox is left clean, never mid-cherry-pick.
	conflicting := snapshotBranch(t, git, dir, "node-conflict", base, "own.txt")
	otherBase, _, err := w.ChainMerge(base, []string{conflicting}, nil)
	if err != nil {
		t.Fatalf("conflicting base: %v", err)
	}
	if err := w.ResetHard(sandbox.Path, otherBase); err != nil {
		t.Fatalf("reset: %v", err)
	}
	_, conflict, err = w.CherryPick(sandbox.Path, []string{ownCommit})
	if err != nil {
		t.Fatalf("a conflicted pick is a conflict, not an error: %v", err)
	}
	if conflict == nil {
		t.Fatal("expected a conflict when the same file was rewritten by both sides")
	}
	var mergeConflict *MergeConflict
	if !errors.As(errorFromConflict(conflict), &mergeConflict) {
		t.Errorf("conflict type = %T", conflict)
	}
	if !strings.Contains(conflict.Error(), "own.txt") {
		t.Errorf("the conflicted file must be named: %v", conflict)
	}
	if status := mustGit(t, git, sandbox.Path, "status", "--porcelain"); status != "" {
		t.Errorf("a conflicted pick must abort cleanly, the sandbox is dirty: %q", status)
	}
	if _, err := os.Stat(filepath.Join(mustGit(t, git, sandbox.Path, "rev-parse", "--absolute-git-dir"), "CHERRY_PICK_HEAD")); err == nil {
		t.Error("the sandbox is still mid-cherry-pick")
	}
}

// errorFromConflict keeps the conflict usable as an error for type assertions in tests.
func errorFromConflict(conflict *MergeConflict) error { return conflict }
