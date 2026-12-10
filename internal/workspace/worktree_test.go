package workspace

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitEnv carries a throwaway identity so fixture commits never depend on the
// developer's configuration. Workspaces under test are built without it, which is how
// the tests prove wp commits carry wp's own identity.
var gitEnv = []string{
	"GIT_AUTHOR_NAME=wp test", "GIT_AUTHOR_EMAIL=wp@example.invalid",
	"GIT_COMMITTER_NAME=wp test", "GIT_COMMITTER_EMAIL=wp@example.invalid",
	"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
}

func cliGit() CLIGit  { return CLIGit{Env: gitEnv} }
func bareGit() CLIGit { return CLIGit{Env: gitEnv[4:]} } // config isolation, no identity env
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// fixtureRepo is a repository with a base commit, reported by id.
func fixtureRepo(t *testing.T) (CLIGit, string, string) {
	t.Helper()
	requireGit(t)
	git := cliGit()
	dir := t.TempDir()
	mustGit(t, git, dir, "init", "-q", "-b", "main", dir)
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, dir, "add", "base.txt")
	mustGit(t, git, dir, "commit", "-qm", "base")
	head, err := New(git, dir).HeadCommit()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	return git, dir, head
}

func mustGit(t *testing.T, git CLIGit, dir string, args ...string) string {
	t.Helper()
	res, err := git.Run(nil, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, res.Stderr)
	}
	return res.Out()
}

// snapshotBranch commits one file on a temporary branch and returns the commit id.
func snapshotBranch(t *testing.T, git CLIGit, dir, branch, base, file string) string {
	t.Helper()
	return snapshotBranchWith(t, git, dir, branch, base, file, file+"\n")
}

// snapshotBranchWith commits given content, so a test can create identical or conflicting
// changes on purpose.
func snapshotBranchWith(t *testing.T, git CLIGit, dir, branch, base, file, content string) string {
	t.Helper()
	wt := filepath.Join(dir, "..", "side-"+branch)
	mustGit(t, git, dir, "worktree", "add", "-q", "-b", branch, wt, base)
	if err := os.WriteFile(filepath.Join(wt, file), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, wt, "add", file)
	mustGit(t, git, wt, "commit", "-qm", "snapshot "+file)
	return mustGit(t, git, wt, "rev-parse", "HEAD")
}

// sideWorktree is where snapshotBranch placed a temporary branch, so a test can add another
// commit to the same branch the way wp verify amends one.
func sideWorktree(dir, branch string) string {
	return filepath.Join(dir, "..", "side-"+branch)
}

func treeFiles(t *testing.T, git CLIGit, dir, commit string) []string {
	t.Helper()
	out := mustGit(t, git, dir, "ls-tree", "-r", "--name-only", commit)
	return strings.Split(out, "\n")
}

func TestBaseCommitWithoutParents(t *testing.T) {
	git, dir, _ := fixtureRepo(t)
	w := New(git, dir)

	head, err := w.BaseCommit(nil, "HEAD")
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if len(head) != 40 {
		t.Errorf("fallback resolved to %q", head)
	}
	if _, err := w.BaseCommit(nil, ""); err == nil {
		t.Error("no parents and no fallback must be an error")
	}
	if _, err := w.BaseCommit([]string{"no-such-revision"}, "HEAD"); err == nil {
		t.Error("an unresolvable parent must be an error")
	}
}

func TestBaseCommitWithSingleParentIsThatSnapshot(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	snapshot := snapshotBranch(t, git, dir, "snap-a", base, "a.txt")

	head, err := w.BaseCommit([]string{snapshot}, base)
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	if head != snapshot {
		t.Errorf("base = %s, want the parent snapshot %s unchanged", short8(head), short8(snapshot))
	}
}

func TestBaseCommitCombinesParentSnapshots(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	// Two independent nodes commit into different files; a dependent node must start
	// from both changes at once.
	snapA := snapshotBranch(t, git, dir, "snap-a", base, "a.txt")
	snapB := snapshotBranch(t, git, dir, "snap-b", base, "b.txt")

	merged, err := w.BaseCommit([]string{snapA, snapB}, base)
	if err != nil {
		t.Fatalf("base of two parents: %v", err)
	}
	files := strings.Join(treeFiles(t, git, dir, merged), " ")
	for _, want := range []string{"base.txt", "a.txt", "b.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("the merged base is missing %s: %s", want, files)
		}
	}
	parents := strings.Fields(mustGit(t, git, dir, "rev-list", "--parents", "-n", "1", merged))
	if strings.Join(parents, " ") != merged+" "+snapA+" "+snapB {
		t.Errorf("the base commit must name both snapshots as parents, got %v", parents)
	}

	// Three parents (an integration node) chain the same way.
	snapC := snapshotBranch(t, git, dir, "snap-c", base, "c.txt")
	triple, err := w.BaseCommit([]string{snapA, snapB, snapC}, base)
	if err != nil {
		t.Fatalf("base of three parents: %v", err)
	}
	files = strings.Join(treeFiles(t, git, dir, triple), " ")
	for _, want := range []string{"a.txt", "b.txt", "c.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("the octopus base is missing %s: %s", want, files)
		}
	}
}

func TestBaseCommitReportsConflicts(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	snapA := snapshotBranch(t, git, dir, "snap-a", base, "shared.txt")
	// The second snapshot writes the same file with different content.
	wt := filepath.Join(dir, "..", "side-snap-b")
	mustGit(t, git, dir, "worktree", "add", "-q", "-b", "snap-b", wt, base)
	if err := os.WriteFile(filepath.Join(wt, "shared.txt"), []byte("other content\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, wt, "add", "shared.txt")
	mustGit(t, git, wt, "commit", "-qm", "snapshot conflict")
	snapB := mustGit(t, git, wt, "rev-parse", "HEAD")

	_, err := w.BaseCommit([]string{snapA, snapB}, base)
	if err == nil {
		t.Fatal("conflicting parent snapshots must be reported")
	}
	var conflict *MergeConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("error %v is not a *MergeConflict", err)
	}
	if len(conflict.Parents) != 2 {
		t.Errorf("conflict names parents %v, want both snapshots", conflict.Parents)
	}
	if !strings.Contains(err.Error(), short8(snapA)) || !strings.Contains(err.Error(), short8(snapB)) {
		t.Errorf("the message must name the conflicting parents: %v", err)
	}
}

func TestPrepareCreatesAndReusesSandbox(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	target := Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-x", "ab12cd34"),
		Branch:     BranchName("feat-x", "ab12cd34"),
		BaseCommit: base,
	}

	got, err := w.Prepare(target)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if got.Reused {
		t.Error("the first prepare cannot reuse a sandbox that does not exist")
	}
	if _, err := os.Stat(filepath.Join(got.Path, "base.txt")); err != nil {
		t.Errorf("the worktree does not contain the base commit: %v", err)
	}
	head, err := w.HeadAt(got.Path)
	if err != nil || head != base {
		t.Errorf("sandbox HEAD = %q err %v, want the base %q", head, err, base)
	}
	branch := mustGit(t, git, got.Path, "symbolic-ref", "--short", "HEAD")
	if branch != target.Branch {
		t.Errorf("sandbox branch = %q, want %q", branch, target.Branch)
	}
	entries, err := w.ListWorktrees()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, e := range entries {
		if samePath(e.path, got.Path) {
			found = true
			if e.branch != target.Branch {
				t.Errorf("registration branch = %q, want %q", e.branch, target.Branch)
			}
		}
	}
	if !found {
		t.Error("the sandbox is not registered as a worktree")
	}

	again, err := w.Prepare(target)
	if err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	if !again.Reused {
		t.Error("prepare must reuse an existing sandbox so wp start is idempotent")
	}

	if _, err := w.Prepare(Sandbox{Path: "", Branch: "x", BaseCommit: base}); err == nil {
		t.Error("a sandbox without a path must be refused")
	}
	if _, err := w.Prepare(Sandbox{Path: target.Path, Branch: target.Branch, BaseCommit: "nope"}); err == nil {
		t.Error("a sandbox without a resolvable base must be refused")
	}
}

func TestPrepareAfterSandboxDirectoryWasDeleted(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	target := Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-y", "aa11bb22"),
		Branch:     BranchName("feat-y", "aa11bb22"),
		BaseCommit: base,
	}
	if _, err := w.Prepare(target); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// A human deletes the directory; the registration and the branch stay behind.
	if err := os.RemoveAll(target.Path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	res, err := git.Run(nil, dir, "update-ref", "-m", "wp: test snapshot", "refs/heads/"+target.Branch, base)
	if err != nil {
		t.Fatalf("update-ref: %v\n%s", err, res.Stderr)
	}

	got, err := w.Prepare(target)
	if err != nil {
		t.Fatalf("prepare after manual deletion: %v", err)
	}
	if got.Reused {
		t.Error("a deleted directory must be re-created, not reported as reused")
	}
	if _, err := os.Stat(filepath.Join(got.Path, "base.txt")); err != nil {
		t.Errorf("the worktree was not rebuilt: %v", err)
	}
}

func TestSnapshotAmendAndIdentity(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	sandbox, err := w.Prepare(Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-z", "cc33dd44"),
		Branch:     BranchName("feat-z", "cc33dd44"),
		BaseCommit: base,
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	// A workspace with no identity in its environment: wp must supply its own.
	bare := New(bareGit(), dir)
	if err := os.WriteFile(filepath.Join(sandbox.Path, "new.go"), []byte("package new\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if dirty, err := bare.HasChanges(sandbox.Path); err != nil || !dirty {
		t.Fatalf("HasChanges = %v err %v, want the new file reported", dirty, err)
	}
	first, err := bare.Snapshot(sandbox.Path, "wp: snapshot attempt 1", false)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(first) != 40 {
		t.Errorf("snapshot id = %q", first)
	}
	count := func() string {
		return mustGit(t, git, sandbox.Path, "rev-list", "--count", base+"..HEAD")
	}
	if count() != "1" {
		t.Errorf("the branch is %s commits ahead of the base, want 1", count())
	}
	// Untracked files must be captured, not left behind.
	tracked := mustGit(t, git, sandbox.Path, "ls-files", "new.go")
	if tracked != "new.go" {
		t.Errorf("snapshot did not include the untracked file (ls-files %q)", tracked)
	}
	author := mustGit(t, git, sandbox.Path, "log", "-1", "--format=%an <%ae>")
	if author != "wp <wp@waypoint.local>" {
		t.Errorf("the technical commit is authored by %q, want wp's own identity", author)
	}

	sleepPastSecond(t)
	if err := os.WriteFile(filepath.Join(sandbox.Path, "fix.go"), []byte("package fix\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	second, err := bare.Snapshot(sandbox.Path, "wp: snapshot attempt 1", true)
	if err != nil {
		t.Fatalf("amend: %v", err)
	}
	if second == first {
		t.Error("amending with new content must produce a different commit")
	}
	if count() != "1" {
		t.Errorf("after amend the branch is %s commits ahead, want 1: a node is base + one commit", count())
	}

	// A clean sandbox: an amended snapshot keeps the commit. The sleep is the test - git dates
	// commits to the second, so without the no-op in Snapshot this would rewrite HEAD only when
	// the clock happened to tick, which is exactly the kind of history the journal cannot track.
	sleepPastSecond(t)
	if _, err := bare.Snapshot(sandbox.Path, "wp: snapshot attempt 1", true); err != nil {
		t.Errorf("amend on a clean sandbox: %v", err)
	}
	if head, err := bare.HeadAt(sandbox.Path); err != nil || head != second {
		t.Errorf("clean amend changed HEAD to %q, want %q", head, second)
	}
	// A new message with an unchanged tree is a fact worth recording, so it does amend.
	sleepPastSecond(t)
	renamed, err := bare.Snapshot(sandbox.Path, "wp: snapshot attempt 2", true)
	if err != nil {
		t.Fatalf("amend with a new message: %v", err)
	}
	if renamed == second {
		t.Error("a changed message must produce a new commit")
	}
	if got := mustGit(t, git, sandbox.Path, "log", "-1", "--format=%s"); got != "wp: snapshot attempt 2" {
		t.Errorf("amended subject = %q", got)
	}
	if count() != "1" {
		t.Errorf("after a message amend the branch is %s commits ahead, want 1", count())
	}
}

// sleepPastSecond blocks until the unix second advances. Git dates commits to the second, so this
// is the boundary at which a needless amend would silently produce a new hash: without it the
// assertion below would pass or fail on timing luck.
func sleepPastSecond(t *testing.T) {
	t.Helper()
	start, deadline := time.Now().Unix(), time.Now().Add(3*time.Second)
	for time.Now().Unix() == start {
		if time.Now().After(deadline) {
			t.Fatal("the clock never crossed the second boundary")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRemoveWorktreeAndBranches(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	sandbox, err := w.Prepare(Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-m", "ee55ff66"),
		Branch:     BranchName("feat-m", "ee55ff66"),
		BaseCommit: base,
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if _, err := w.Prepare(Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-m", "11223344"),
		Branch:     BranchName("feat-m", "11223344"),
		BaseCommit: base,
	}); err != nil {
		t.Fatalf("prepare second: %v", err)
	}

	names, err := w.ListBranches("wp/feat-m/")
	if err != nil {
		t.Fatalf("list branches: %v", err)
	}
	if len(names) != 2 {
		t.Errorf("wp/feat-m/* branches = %q, want both sandboxes", names)
	}

	if err := w.RemoveWorktree(sandbox.Path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(sandbox.Path); !errors.Is(err, os.ErrNotExist) {
		t.Error("the sandbox directory must be gone")
	}
	if err := w.RemoveWorktree(sandbox.Path); err != nil {
		t.Errorf("removing twice must be quiet: %v", err)
	}
	if err := w.DeleteBranch(sandbox.Branch, true); err != nil {
		t.Fatalf("delete branch: %v", err)
	}
	if ok, err := w.BranchExists(sandbox.Branch); err != nil || ok {
		t.Errorf("BranchExists = %v %v after deletion", ok, err)
	}
	// The snapshot commit of a node branch is reachable until merge, so -d refuses.
	if err := w.DeleteBranch(BranchName("feat-m", "11223344"), false); err != nil {
		t.Logf("git refuses to delete an unmerged branch, which is what wp merge accounts for: %v", err)
	}
}

// An empty .waypoint/worktrees/<stream>/ after the last sandbox is gone tells a reader that a
// stream is still working, when it finished. The stream directory is wp's own bookkeeping, so it
// goes with its last sandbox; the layout 'wp init' created stays.
func TestRemoveWorktreePrunesTheStreamDirectory(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	paths := []string{
		filepath.Join(dir, ".waypoint", "worktrees", "feat-p", "aa11aa11"),
		filepath.Join(dir, ".waypoint", "worktrees", "feat-p", "bb22bb22"),
		filepath.Join(dir, ".waypoint", "worktrees", "feat-q", "cc33cc33"),
	}
	for _, path := range paths {
		if _, err := w.Prepare(Sandbox{
			Path:       path,
			Branch:     BranchName(filepath.Base(filepath.Dir(path)), filepath.Base(path)),
			BaseCommit: base,
		}); err != nil {
			t.Fatalf("prepare %s: %v", path, err)
		}
	}
	streamP := filepath.Dir(paths[0])
	streamQ := filepath.Dir(paths[2])
	root := filepath.Dir(streamP)

	// The first removal leaves the directory of a stream that still has a sandbox running.
	if err := w.RemoveWorktree(paths[0]); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(streamP); err != nil {
		t.Errorf("the stream directory must stay while another sandbox lives in it: %v", err)
	}
	if _, err := os.Stat(streamQ); err != nil {
		t.Errorf("another stream was touched: %v", err)
	}

	// The last one takes the empty directory with it.
	if err := w.RemoveWorktree(paths[1]); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(streamP); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty stream directory survived its last sandbox: %v", err)
	}
	// The layout itself is 'wp init' property and is not wp's to tidy away.
	if _, err := os.Stat(root); err != nil {
		t.Errorf(".waypoint/worktrees must remain: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(root)); err != nil {
		t.Errorf(".waypoint must remain: %v", err)
	}
	if _, err := os.Stat(streamQ); err != nil {
		t.Errorf("pruning one stream must not disturb another: %v", err)
	}

	// A sandbox outside the layout keeps its parent: the depth guard is a boundary, not a
	// licence to remove directories wp does not own.
	outside := filepath.Join(t.TempDir(), "somewhere", "deep", "node")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	w.pruneSandboxDirs(outside)
	if _, err := os.Stat(filepath.Dir(outside)); err != nil {
		t.Errorf("a directory wp does not own was removed: %v", err)
	}
}

func TestSandboxBranchName(t *testing.T) {
	if got := BranchName("feat-auth", "ab12cd34"); got != "wp/feat-auth/ab12cd34" {
		t.Errorf("BranchName = %q", got)
	}
}
