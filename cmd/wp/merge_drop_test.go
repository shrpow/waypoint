package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wp merge replaces the index with the assembled graph. Anything staged that the graph no longer
// produces used to disappear with no word said - a partial merge, a removed node, and the next merge
// quietly deleted work that was neither in HEAD nor in any remaining node.

func TestScenarioMergeWouldDrop(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "add the data file", "test -f a.txt")
	second := addNode(t, c, "add the other file", "test -f c.txt")
	buildNode(t, c, first, "a.txt", "hello\n")
	c.ok("--json", "merge", "--partial")
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); staged != "a.txt" {
		t.Fatalf("the partial merge staged %q", staged)
	}
	c.ok("--json", "rm", "--force", first)
	buildNode(t, c, second, "c.txt", "there\n")

	// The preview says it first, and touches nothing.
	dry := c.json("--json", "merge", "--dry-run")
	dropped, _ := dry["would_drop"].([]any)
	if len(dropped) != 1 || dropped[0] != "a.txt" {
		t.Errorf("would_drop = %v, want a.txt", dry["would_drop"])
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Errorf("a preview must not delete anything: %v", err)
	}

	// The apply refuses: the loss needs an explicit decision.
	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeMergeWouldDrop)) {
		t.Fatalf("merging over staged work = %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "1 staged file(s) are not produced by any node of stream") ||
		!strings.Contains(stderr, "a.txt") {
		t.Errorf("the refusal must name the files: %s", stderr)
	}
	if !strings.Contains(stderr, "commit them to keep the change") ||
		!strings.Contains(stderr, "--yes") {
		t.Errorf("the refusal must offer both ways out:\n%s", stderr)
	}
	if !strings.Contains(stderr, "earlier assembly of this stream applied 1 node(s)") {
		t.Errorf("the refusal should say where the orphaned work came from:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Errorf("a refusal must leave the index alone: %v", err)
	}

	// --yes is the informed decision, and the drop is reported as it happens.
	applied := c.json("--json", "merge", "--yes")
	if applied["staged"] != true {
		t.Fatalf("merge --yes = %v", applied)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); !os.IsNotExist(err) {
		t.Errorf("--yes accepted the loss, so a.txt should be gone, got %v", err)
	}
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); staged != "c.txt" {
		t.Errorf("the index holds %q, want c.txt", staged)
	}
	// The stream is closed now: the applied set counts both assemblies, and a third merge refuses.
	if code, _, stderr := c.run("--json", "merge"); code != exitUser ||
		!strings.Contains(stderr, "already merged") {
		t.Errorf("a merged stream must refuse again: %d\n%s", code, stderr)
	}
	if doc := c.json("--json", "status"); doc["merged"] != true || appliedOf(doc)["count"] != float64(2) {
		t.Errorf("merged = %v, applied_count = %v, want the union of both assemblies",
			doc["merged"], appliedOf(doc)["count"])
	}
}

// Work that is merely untracked, or staged for a file the merge itself writes, is not this guard's
// business: the first is untouched by read-tree, the second is already refused as an overlap.
func TestScenarioMergeDropGuardDoesNotDuplicateTheOverlapGuard(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "add the readme", "test -f README.md")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "README.md"), []byte("from the node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if doc := c.json("--json", "verify", node); doc["status"] != "VERIFIED" {
		t.Fatalf("verify: %v", doc["status"])
	}
	// Untracked scratch, and an uncommitted edit to a file the node also writes.
	if err := os.WriteFile(filepath.Join(c.dir, "scratch.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(c.dir, "README.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, "have uncommitted changes: README.md") {
		t.Fatalf("the overlap guard must still own this case: %d\n%s", code, stderr)
	}
	if strings.Contains(stderr, string(CodeMergeWouldDrop)) {
		t.Errorf("the drop guard must not preempt the overlap guard:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "scratch.txt")); err != nil {
		t.Errorf("untracked files are nobody's to drop: %v", err)
	}
}
