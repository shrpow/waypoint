package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// Proving a snapshot by running a command in the sandbox it was built from is only evidence while the
// ground under it is what the graph believes. After a parent moves, that run says "true about the old
// base", and the node comes back VERIFIED about the new one. wp refuses the mismatch and names the
// replay that fixes it: the escape is an action, not a flag.

func TestScenarioVerifyRefusesStaleBase(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the config", "test -f cfg.txt")
	buildNode(t, c, root, "cfg.txt", "v1\n")
	child := addNode(t, c, "reads the config", "test -f use.txt", root)
	sb := strings.TrimSpace(c.ok("start", child))
	if err := os.WriteFile(filepath.Join(sb, "use.txt"), []byte("u\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", child)
	childH := handleOf(t, c, child)

	// The parent's snapshot moves: a new edge under it retakes the ground the child stands on.
	rival := addNode(t, c, "the other config", "test -f z.txt")
	buildNode(t, c, rival, "z.txt", "z\n")
	c.ok("link", root, "--after", rival)
	c.ok("replay", root)
	if got := nodeFor(t, c, childH)["needs_rebase"]; got != true {
		t.Fatalf("the child must be waiting on a rebase: %v", nodeFor(t, c, childH))
	}

	// Verify refuses, and says what to do instead.
	before := journalKinds(t, c, "main")
	code, _, stderr := c.run("--json", "verify", childH)
	if code == exitOK || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("verifying a node on a moved base must be refused: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "base that moved") || !strings.Contains(stderr, "wp replay "+childH) {
		t.Errorf("the refusal must name the replay that resolves it:\n%s", stderr)
	}
	if !strings.Contains(stderr, handleOf(t, c, root)) {
		t.Errorf("the refusal must name the parent whose ground moved:\n%s", stderr)
	}

	// Nothing was recorded, and the node is exactly where it was.
	after := journalKinds(t, c, "main")
	if after[ledger.KindCheckPassed] != before[ledger.KindCheckPassed] {
		t.Error("a refused verify still recorded a passing check")
	}
	if got := nodeFor(t, c, childH)["status"]; got != "VERIFIED" {
		t.Errorf("status = %v, want the refused run to leave the node as it was", got)
	}

	// --recheck is the same claim about the same ground: it is refused too.
	if code, _, stderr := c.run("verify", childH, "--recheck"); code == exitOK ||
		!strings.Contains(stderr, "base that moved") {
		t.Errorf("--recheck must not walk around the guard: %d\n%s", code, stderr)
	}

	// Replay carries the patch, and only then does verify prove it.
	c.ok("replay", childH)
	if got := nodeFor(t, c, childH)["needs_rebase"]; got != nil {
		t.Fatalf("the replay left the drift in place: %v", got)
	}
	c.ok("verify", childH)
	if got := nodeFor(t, c, childH)["status"]; got != "VERIFIED" {
		t.Errorf("status = %v after the replay, want VERIFIED", got)
	}
}

func TestVerifyStillWorksForUnstartedAndInPlaceNodes(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The first proof of a node has no snapshot to be stale about.
	first := addNode(t, c, "the first step", "test -f a.txt")
	sb := strings.TrimSpace(c.ok("start", first))
	if err := os.WriteFile(filepath.Join(sb, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", first)

	// A node whose parents have not moved is untouched by the new guard.
	second := addNode(t, c, "the second step", "test -f b.txt", first)
	sb = strings.TrimSpace(c.ok("start", second))
	if err := os.WriteFile(filepath.Join(sb, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", second)
	if got := nodeFor(t, c, handleOf(t, c, second))["status"]; got != "VERIFIED" {
		t.Errorf("status = %v for an in-place node, want VERIFIED", got)
	}
}
