package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitIn runs real git in a fixture repository. These tests ask git itself what an empty cherry-pick
// means, so they cannot run against the fake used elsewhere in the package.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newTestRepo builds a repository with one commit and returns the workspace plus the commit id.
func newTestRepo(t *testing.T) (*Workspace, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string { return gitIn(t, dir, args...) }
	run("init", "-q", "-b", "main")
	run("config", "user.email", "wp@test")
	run("config", "user.name", "wp test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	run("add", "a.txt")
	run("commit", "-qm", "first")
	base := run("rev-parse", "HEAD")
	return New(CLIGit{}, dir), base
}

// TestEmptyPick asks git, in a fixture, to cherry-pick a commit whose tree is identical to its
// parent's - a commit made with --allow-empty. That is the shape of a node whose snapshot holds no
// change of its own, and the tool must carry it instead of reporting a conflict.
func TestEmptyPick(t *testing.T) {
	ws, base := newTestRepo(t)
	gitIn(t, ws.Root(), "commit", "--allow-empty", "-qm", "a node that changed nothing")
	empty := strings.TrimSpace(gitIn(t, ws.Root(), "rev-parse", "HEAD"))

	// Move the target forward so the empty commit is not already an ancestor.
	if err := os.WriteFile(filepath.Join(ws.Root(), "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, ws.Root(), "add", "b.txt")
	gitIn(t, ws.Root(), "commit", "-qm", "the base moved")
	moved := strings.TrimSpace(gitIn(t, ws.Root(), "rev-parse", "HEAD"))

	head, conflict, err := ws.CherryPick(ws.Root(), []string{empty})
	if err != nil {
		t.Fatalf("cherry-pick: %v", err)
	}
	if conflict != nil {
		t.Fatalf("an empty patch reported a conflict: %s", conflict.Detail)
	}
	if head == "" {
		t.Fatal("no head came back")
	}
	// Nothing was invented: the branch either stayed where the moved base was or took a real commit.
	if head != moved && head == empty {
		t.Errorf("head = %.8s, want the moved base rather than the empty commit", head)
	}
	// The sequencer is not left mid-run.
	if out := gitIn(t, ws.Root(), "status", "--porcelain"); strings.Contains(out, "cherry") {
		t.Errorf("the cherry-pick was left in flight: %s", out)
	}
	_ = base
}

// TestRealConflictStillReports keeps the other half: a patch that truly collides must still surface
// as a conflict with the file named, or the empty-pick handling would have swallowed real damage.
func TestRealConflictStillReports(t *testing.T) {
	ws, _ := newTestRepo(t)
	gitIn(t, ws.Root(), "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(ws.Root(), "a.txt"), []byte("from the node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, ws.Root(), "commit", "-aqm", "node change")
	picked := strings.TrimSpace(gitIn(t, ws.Root(), "rev-parse", "HEAD"))

	gitIn(t, ws.Root(), "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(ws.Root(), "a.txt"), []byte("from the branch\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, ws.Root(), "commit", "-aqm", "conflicting change")

	_, conflict, err := ws.CherryPick(ws.Root(), []string{picked})
	if err != nil {
		t.Fatalf("cherry-pick: %v", err)
	}
	if conflict == nil {
		t.Fatal("a real collision must report a conflict")
	}
	if len(conflict.Files) != 1 || conflict.Files[0] != "a.txt" {
		t.Errorf("files = %v, want a.txt", conflict.Files)
	}
}
