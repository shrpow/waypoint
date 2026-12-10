package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The exact sequence that used to destroy work, reported from the field:
//
//	1. m1 VERIFIED, m2 open            -> wp merge --partial   (a.txt staged, stream [partially merged])
//	2. wp rm --force m1                -> claimed the snapshot was "not applied anywhere"
//	3. finish m2, wp merge             -> a.txt vanished from the index and the working tree
//
// Every step of that is asserted here, in this order, and the last assertion is that the file is
// still on disk. A guard that only exists in a unit test is a guard nobody used.

func TestScenarioNoWorkLoss(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	m1 := addNode(t, c, "add a.txt", "test -f a.txt")
	m2 := addNode(t, c, "add c.txt", "test -f c.txt")
	buildNode(t, c, m1, "a.txt", "the work\n")

	// 1. the partial merge stages m1's content and leaves the stream open.
	partial := c.json("--json", "merge", "--partial")
	if partial["partial"] != true || partial["staged"] != true {
		t.Fatalf("merge --partial = %v", partial)
	}
	if got := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); got != "a.txt" {
		t.Fatalf("step 1: the index holds %q, want a.txt", got)
	}
	if !strings.Contains(c.ok("status"), "1 node(s) applied to main, staged uncommitted") {
		t.Error("step 1: the state of the index must be visible in the header")
	}

	// 2. removing the node must describe the staged content as what it is.
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Fatalf("step 2: the staged file is missing before the removal: %v", err)
	}
	if code, _, stderr := c.run("--json", "rm", m1); code != exitUser ||
		!strings.Contains(stderr, "staged but uncommitted") {
		t.Fatalf("step 2: rm without --force must refuse truthfully: %d\n%s", code, stderr)
	}
	forced := c.json("--json", "rm", "--force", m1)
	warn := strings.Join(jsonStrings(forced["warnings"]), " ")
	if strings.Contains(warn, "not applied anywhere") {
		t.Errorf("step 2: the claim must be gone, the file is staged:\n%s", warn)
	}
	if !strings.Contains(warn, "commit to keep them") || !strings.Contains(warn, "a.txt") {
		t.Errorf("step 2: the warning must name the orphaned work:\n%s", warn)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Fatalf("step 2: wp rm must not delete the developer's file: %v", err)
	}
	if appliedOf(c.json("--json", "status"))["count"] != float64(1) {
		t.Error("step 2: the applied set must outlive the node it names")
	}

	// 3. finishing the graph used to be where the work disappeared.
	buildNode(t, c, m2, "c.txt", "the rest\n")
	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeMergeWouldDrop)) {
		t.Fatalf("step 3: the merge must refuse to drop staged work: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "a.txt") {
		t.Errorf("step 3: the refusal must name the file: %s", stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Fatalf("step 3: WORK WAS LOST - the refused merge removed the file: %v", err)
	}
	if got := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); got != "a.txt" {
		t.Errorf("step 3: a refusal must leave the index as it was, got %q", got)
	}

	// 4. the way out the tool itself proposes: commit, then merge. The work survives both.
	gitOut(t, c, "commit", "-qm", "keep a.txt")
	c.ok("--json", "merge")
	for _, name := range []string{"a.txt", "c.txt"} {
		if _, err := os.Stat(filepath.Join(c.dir, name)); err != nil {
			t.Errorf("step 4: %s is missing after the merge: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.dir, "c.txt")); err == nil {
		// staged, not committed: the file is on disk and in the index
		if got := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); got != "c.txt" {
			t.Errorf("step 4: the merged node should be staged, index has %q", got)
		}
	}
	if out := gitOut(t, c, "log", "--oneline"); !strings.Contains(out, "keep a.txt") {
		t.Errorf("step 4: the developer's commit must still be there:\n%s", out)
	}
}
