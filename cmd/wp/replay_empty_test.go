package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A node can finish with nothing of its own: a planning atom, a check that only runs the suite, a
// step whose change arrived through another node. Replaying such a node onto moved parents used to
// come back as a conflict, because git refuses to record an empty commit - so the node that had done
// the least was the node the graph could not carry forward.

func TestScenarioReplayCarriesAnEmptyPatch(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "the base step", "true")
	buildNode(t, c, root, "a.txt", "one\n")

	// The empty node: started, proved, and holding no file of its own.
	quiet := addNode(t, c, "a step that checks the build", "true", root)
	c.ok("start", quiet)
	c.ok("verify", quiet)
	quietH := handleOf(t, c, quiet)
	before := nodeFor(t, c, quiet)
	if before["status"] != "VERIFIED" {
		t.Fatalf("fixture: %v", before["status"])
	}

	// The parent moves: a new edge above it retakes its snapshot over different ground, and the
	// child - which owns no change of its own - is left standing on a base that no longer exists.
	rival := addNode(t, c, "the other base step", "true")
	buildNode(t, c, rival, "z.txt", "z\n")
	c.ok("link", root, "--after", rival)
	if got := nodeFor(t, c, handleOf(t, c, root))["needs_rebase"]; got != true {
		t.Fatalf("the parent should be waiting on a rebase: %v", nodeFor(t, c, handleOf(t, c, root)))
	}
	c.ok("replay", root)
	if got := nodeFor(t, c, quietH)["needs_rebase"]; got != true {
		t.Fatalf("the child should be waiting on a rebase: %v", nodeFor(t, c, quietH))
	}

	// The replay of the empty node is a carry, not a conflict.
	code, stdout, stderr := c.run("--json", "replay", quietH)
	if code != exitOK {
		t.Fatalf("an empty patch must be carried onto the new parents: %d\n%s\n%s", code, stdout, stderr)
	}
	after := nodeFor(t, c, quietH)
	if after["status"] != "VERIFIED" {
		t.Errorf("status = %v after the replay, want VERIFIED", after["status"])
	}
	if after["needs_rebase"] != nil {
		t.Errorf("the node still reports drift: %v", after["needs_rebase"])
	}
	if after["attempts"] != before["attempts"] {
		t.Errorf("attempts moved from %v to %v: carrying an empty patch is not a failed attempt",
			before["attempts"], after["attempts"])
	}
	// The sandbox was not left mid-sequencer.
	worktree, _ := after["worktree"].(string)
	if worktree != "" {
		path := worktree
		if !filepath.IsAbs(path) {
			path = filepath.Join(c.dir, path)
		}
		if out := gitIn(t, path, "status", "--porcelain"); strings.Contains(out, "cherry") {
			t.Errorf("the cherry-pick was left in flight: %s", out)
		}
	}
}
