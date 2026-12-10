package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wp status computes where landed work is; wp diff --applied is where the file-level answer lives.
// The split exists because the cheap question runs in every agent loop and the expensive one does
// not: a status that counted divergences would stop being a status.

func TestScenarioDiffAppliedShowsDivergence(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	landed := addNode(t, c, "add the data file", "test -f a.txt")
	addNode(t, c, "a step nobody took", "test -f b.txt")
	buildNode(t, c, landed, "a.txt", "hello\n")
	c.ok("merge", "--partial", "--yes")
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "land the applied work")

	// Nothing has moved: the command says so, and reports the paths it checked. The answer is a
	// fact about the branch, not an absence of output.
	clean := c.json("--json", "diff", "--applied")
	if clean["diverged"] != false {
		t.Fatalf("diverged = %v, want false on a branch that still carries the work: %v", clean["diverged"], clean)
	}
	if paths, _ := clean["paths"].([]any); len(paths) != 1 || paths[0] != "a.txt" {
		t.Errorf("paths = %v, want the landed file the comparison is bounded to", clean["paths"])
	}
	if clean["state"] != "committed" {
		t.Errorf("state = %v, want the same state wp status computed", clean["state"])
	}
	if text := c.ok("diff", "--applied"); !strings.Contains(text, "unchanged") {
		t.Errorf("the human answer must say the work matches:\n%s", text)
	}

	// Someone takes the landed file back. Now the divergence is named, per path, and only for the
	// paths this stream landed: unrelated commits on the branch are not this command's answer.
	if err := os.WriteFile(filepath.Join(c.dir, "a.txt"), []byte("rewritten by hand\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(c.dir, "unrelated.txt"), []byte("other work\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "change the landed file and add another")

	doc := c.json("--json", "diff", "--applied")
	if doc["diverged"] != true {
		t.Fatalf("diverged = %v, want true after the landed file was rewritten", doc["diverged"])
	}
	changes, _ := doc["changes"].([]any)
	if len(changes) != 1 {
		t.Fatalf("changes = %v, want only the landed path compared", doc["changes"])
	}
	row, _ := changes[0].(map[string]any)
	if row["path"] != "a.txt" {
		t.Errorf("path = %v, want a.txt", row["path"])
	}
	if text := c.ok("diff", "--applied"); !strings.Contains(text, "a.txt") ||
		strings.Contains(text, "unrelated.txt") {
		t.Errorf("the report must name the landed divergence and nothing else:\n%s", text)
	}
	if status := c.json("--json", "status"); appliedOf(status)["state"] != "superseded" {
		t.Errorf("status state = %v, want superseded to agree with the diff", appliedOf(status)["state"])
	}
}

func TestScenarioDiffAppliedRefusesWhatItCannotAnswer(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "planned work", "test -f a.txt")

	// Nothing landed: the question has no answer, and silence would read as "all is well".
	code, _, stderr := c.run("--json", "diff", "--applied")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("a stream that landed nothing must refuse the comparison: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "landed no work") {
		t.Errorf("the refusal must say what is missing:\n%s", stderr)
	}

	// --applied is the only kind wp diff knows, and it is required rather than implied: guessing a
	// default comparison would make the command's answer depend on the day it was run.
	if code, _, stderr := c.run("--json", "diff"); code != exitUser ||
		!strings.Contains(stderr, "wp diff needs --applied") {
		t.Errorf("wp diff without --applied must refuse with the shape it wants: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "diff", "--applied", "HEAD~1"); code != exitUser ||
		!strings.Contains(stderr, "takes no arguments") {
		t.Errorf("wp diff --applied takes no revision: %d\n%s", code, stderr)
	}
}
