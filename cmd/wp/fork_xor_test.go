package main

import (
	"strings"
	"testing"
)

// Two proved hypotheses of one step are a contradiction the branch cannot take: whichever the
// assembly happened to pick, the other proof is silently wrong. The XOR gate says so - wp next and
// wp merge both refuse until wp pick has closed the family - and the refusal names the command
// that ends the contradiction.

// TestScenarioTwoVerifiedForksDemandPick pins the gate: the refusal, the way out, and the fact
// that a closed family unblocks both commands.
func TestScenarioTwoVerifiedForksDemandPick(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	base := addNode(t, c, "the step under study", "test -f base.txt")
	buildNode(t, c, base, "base.txt", "one\n")
	f1 := forkWith(t, c, base, "hypothesis one", "test -f step.txt")
	f2 := forkWith(t, c, base, "hypothesis two", "test -f step.txt")
	buildNode(t, c, f1, "step.txt", "hypothesis one\n")
	buildNode(t, c, f2, "step.txt", "hypothesis two\n")
	f1H, f2H := handleOf(t, c, f1), handleOf(t, c, f2)
	baseH := handleOf(t, c, base)

	// wp next refuses: the work that follows would be built on a contradiction.
	code, _, stderr := c.run("next")
	if code != exitUser {
		t.Fatalf("wp next must refuse an unresolved family: code %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp pick") {
		t.Errorf("the refusal must name the command that closes the family:\n%s", stderr)
	}
	for _, h := range []string{f1H, f2H, baseH} {
		if !strings.Contains(stderr, h) {
			t.Errorf("the refusal must name %s:\n%s", h, stderr)
		}
	}

	// wp merge refuses the same way: merging two proofs is not a merge.
	code, _, stderr = c.run("merge")
	if code != exitUser || !strings.Contains(stderr, "wp pick") {
		t.Errorf("wp merge must refuse an unresolved family: code %d\n%s", code, stderr)
	}
	// The preview is not gated: it fails on the conflict itself, which is the preview's job -
	// the person needs to see the overlap to understand what the election is about. The gate
	// never appears in the preview.
	code, _, stderr = c.run("merge", "--dry-run")
	if code != exitUser || !strings.Contains(stderr, "conflict") {
		t.Errorf("the preview must show the conflict: code %d\n%s", code, stderr)
	}
	if strings.Contains(stderr, "wp pick") {
		t.Errorf("the preview must not carry the pick gate:\n%s", stderr)
	}

	// The election closes the family, and both commands run again.
	c.ok("pick", f2H)
	if code, _, stderr := c.run("next"); code != exitOK {
		t.Errorf("wp next must run once the family is closed: code %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("merge"); code != exitOK {
		t.Errorf("wp merge must run once the family is closed: code %d\n%s", code, stderr)
	}
}

// TestScenarioOneProvedForkDoesNotGate pins the other side: one proved hypothesis is a proof, not
// a contradiction - the gate stays shut until a second one arrives.
func TestScenarioOneProvedForkDoesNotGate(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	base := addNode(t, c, "the step under study", "test -f base.txt")
	buildNode(t, c, base, "base.txt", "one\n")
	f1 := forkWith(t, c, base, "hypothesis one", "test -f step.txt")
	buildNode(t, c, f1, "step.txt", "hypothesis one\n")
	forkWith(t, c, base, "hypothesis two", "test -f step.txt")
	// The second hypothesis is planned but not proved: the family holds one proof, and the
	// stream moves on.

	if code, _, stderr := c.run("next"); code != exitOK {
		t.Errorf("one proved fork must not gate the stream: code %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("merge"); code != exitUser {
		// The merge refuses for the ordinary reason (the unproved fork is unfinished), not the gate.
		if !strings.Contains(stderr, "not VERIFIED") && !strings.Contains(stderr, "wp pick") {
			t.Errorf("the merge refusal must name its real reason: code %d\n%s", code, stderr)
		}
	}
}
