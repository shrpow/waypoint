package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// The insurance comes before the destruction. A removal that took a sandbox with it used to take a
// thousand lines of unproved work with it and say nothing; now every node of the family is
// committed to a wp/survive/ ref first, the journal carries the record, and a failure to write the
// insurance refuses the removal instead of skipping it.

// TestScenarioWorkSavedBeforeRemoval pins the order: the ref exists, the record exists, and the
// work is inside the ref - all before the directory is gone.
func TestScenarioWorkSavedBeforeRemoval(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	node := addNode(t, c, "the writer", "test -f b.txt")
	sandbox := buildNode(t, c, node, "b.txt", "two\n")
	// Work after the snapshot: the kind that exists nowhere else.
	if err := os.WriteFile(filepath.Join(sandbox, "b-next.txt"), []byte("three\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h := handleOf(t, c, node)

	doc := c.json("rm", "--force", "--discard-work", "--json", h)
	saved, _ := doc["saved"].([]any)
	if len(saved) != 1 {
		t.Fatalf("saved = %v, want the one insurance record", doc["saved"])
	}
	entry := saved[0].(map[string]any)
	ref, _ := entry["ref"].(string)
	commit, _ := entry["commit"].(string)
	if ref != "refs/wp/survive/main/"+h {
		t.Errorf("ref = %q, want refs/wp/survive/main/%s", ref, h)
	}
	if commit == "" {
		t.Errorf("commit = %q, want the saved state", commit)
	}

	// The ref is real, and the work is inside it: the point of the record is that the file can be
	// found after the node, the branch and the sandbox are gone.
	got := strings.TrimSpace(gitOut(t, c, "rev-parse", ref))
	if got != commit {
		t.Errorf("ref %s points at %s, want the recorded %s", ref, got, commit)
	}
	tree := gitOut(t, c, "ls-tree", "-r", "--name-only", ref)
	if !strings.Contains(tree, "b-next.txt") {
		t.Errorf("the saved tree must hold the uncommitted work:\n%s", tree)
	}

	// The journal carries the record: the audit trail of a removal names the insurance.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindWorkSaved] != 1 {
		t.Errorf("journal = %v, want exactly one WORK_SAVED", kinds)
	}
	if kinds[ledger.KindNodeRemoved] != 1 {
		t.Errorf("journal = %v, want the removal itself recorded", kinds)
	}
}

// TestScenarioWorkSavedSkipsEmptyNodes pins the other half: a node whose work exists nowhere yet
// gets no insurance, because there is nothing to insure - and the removal still happens.
func TestScenarioWorkSavedSkipsEmptyNodes(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	node := addNode(t, c, "the planned writer", "test -f b.txt")
	h := handleOf(t, c, node)

	doc := c.json("rm", "--json", h)
	if saved, _ := doc["saved"].([]any); len(saved) != 0 {
		t.Errorf("saved = %v, want none for a node that was never started", doc["saved"])
	}
	if doc["removed_count"] != float64(1) {
		t.Errorf("removed_count = %v, want the node removed anyway", doc["removed_count"])
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindWorkSaved] != 0 {
		t.Errorf("journal = %v, want no WORK_SAVED for empty work", kinds)
	}
}
