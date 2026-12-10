package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A conflict between the assembled graph and the state of the developer branch used to be a dead
// end: the assembly was thrown away, the hint told a person to re-describe nodes that were already
// VERIFIED, and the only way forward was to start over. The session makes it a state: the markers
// stay in the working tree, the session records the assembly, --continue runs the tail of the merge
// on the resolution, and --abort takes everything back. Never a fresh start.

// TestScenarioMergeBranchConflictResumes pins the whole arc: the conflict leaves markers and a
// session, a --continue before the resolution is refused, the resolution finishes the assembly with
// an honest GRAPH_MERGED, and the session closes.
func TestScenarioMergeBranchConflictResumes(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "rewrite the shared config", "test -f config.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "config.txt"), []byte("from the node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", node)

	// The developer changes the same line on the branch while the node was open.
	if err := os.WriteFile(filepath.Join(c.dir, "config.txt"), []byte("from the branch\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, c.dir, "add", "config.txt")
	gitIn(t, c.dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid",
		"commit", "-qm", "branch changed the same line")

	code, _, stderr := c.run("merge")
	if code != exitUser {
		t.Fatalf("a branch conflict must fail the merge: code %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "the branch changed after the stream was planned") {
		t.Errorf("the conflict must say what it is:\n%s", stderr)
	}
	// The session exists, and the markers are in the working tree.
	sessPath := filepath.Join(c.dir, dirName, "merge", "main.json")
	if _, err := os.Stat(sessPath); err != nil {
		t.Fatalf("the merge session file is missing: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil || !strings.Contains(string(body), "<<<<<<<") {
		t.Fatalf("the working tree must carry the markers: %v %q", err, body)
	}

	// A --continue before the resolution is refused: the markers are still there.
	code, _, stderr = c.run("merge", "--continue")
	if code != exitUser || !strings.Contains(stderr, "conflict markers") {
		t.Errorf("--continue with markers must refuse: code %d\n%s", code, stderr)
	}

	// Resolve, stage, continue: the tail of the merge runs on the resolution.
	if err := os.WriteFile(filepath.Join(c.dir, "config.txt"), []byte("merged by a person\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, c.dir, "add", "config.txt")
	code, stdout, stderr := c.run("merge", "--continue")
	if code != exitOK {
		t.Fatalf("--continue must finish the assembly: code %d\n%s\n%s", code, stdout, stderr)
	}
	staged := strings.TrimSpace(gitIn(t, c.dir, "show", ":config.txt"))
	if staged != "merged by a person" {
		t.Errorf("staged config.txt = %q, want the resolution", staged)
	}
	// The session is closed: file and ref are history, not state.
	if _, err := os.Stat(sessPath); !os.IsNotExist(err) {
		t.Errorf("the session file must be gone after the assembly finished: %v", err)
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the session ref must be gone after the assembly finished")
	}
	// The journal tells the truth: the assembly that died is the assembly that finished.
	archived := archivedJournal(t, c, "main")
	if n := archivedKinds(t, c, "main")[ledger.KindGraphMerged]; n != 1 {
		t.Errorf("archived journal has %d GRAPH_MERGED, want exactly one:\n%s", n, archived)
	}
	if n := archivedKinds(t, c, "main")[ledger.KindMergeStarted]; n != 1 {
		t.Errorf("archived journal has %d MERGE_STARTED, want exactly one: a resumed merge does not open a second session", n)
	}
}
