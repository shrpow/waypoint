package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// STALE is a claim about work: "what this node proved is now void, replay it". A node nobody has
// started holds no work, so the claim is about nothing - and the report then turns a plan into a
// pile of things to replay. The bug this pins was found while planning the 0.4.0 graph: editing the
// intent of one unstarted node made it read
//
//	link-edges STALE ... (stale by link-edges)
//
// and pushed every unstarted descendant out of PENDING into STALE.

// TestScenarioNodeIsNeverStaleByItself pins that re-describing a node cannot make an unstarted node
// stale, while a node that does hold work still is.
func TestScenarioNodeIsNeverStaleByItself(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	started := addNode(t, c, "the parser", "test -f a.txt")
	// The helper verifies: a node holds work the moment it has a snapshot.
	buildNode(t, c, started, "a.txt", "one\n")

	untouched := addNode(t, c, "the keystore, planned", "test -f b.txt", started)
	deeper := addNode(t, c, "the reader, planned", "test -f c.txt", untouched)

	c.ok("edit", started, "the parser, wider")
	if got := nodeFor(t, c, started)["status"]; got != "STALE" {
		t.Errorf("a node with a snapshot = %v, want STALE", got)
	}
	for _, unstarted := range []string{untouched, deeper} {
		node := nodeFor(t, c, unstarted)
		if node["status"] != "PENDING" {
			t.Errorf("unstarted node = %v, want PENDING: nothing of its exists to replay", node["status"])
		}
		if _, present := node["stale_cause"]; present {
			t.Errorf("an unstarted node carries a stale cause: %v", node)
		}
	}

	// The report agrees with the projection: no row asks for a replay of work that never existed.
	status := c.ok("status")
	for _, row := range strings.Split(status, "\n") {
		if strings.Contains(row, handleOf(t, c, untouched)) {
			if strings.Contains(row, "stale by") || strings.Contains(row, "STALE") {
				t.Errorf("the report says an unstarted node needs replay: %q", row)
			}
		}
	}

	// Once the planned node is started, the same edit reaches it: the rule is about work, not about
	// the word pending.
	c.ok("start", started)
	c.ok("verify", started)
	c.ok("start", untouched)
	c.ok("edit", started, "the parser, wider again")
	if got := nodeFor(t, c, untouched)["status"]; got != "STALE" {
		t.Errorf("a started node = %v, want STALE once an ancestor moved", got)
	}
}

// TestScenarioUnstartedDescendantsStayPending is the reason the change exists: planning a chain and
// then editing its first node must not turn the plan into a queue of replays.
func TestScenarioUnstartedDescendantsStayPending(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the first step", "test -f root.txt")
	planned := root
	chain := 0
	for i := 2; i <= 6; i++ {
		planned = addNode(t, c, "step "+strconv.Itoa(i), "test -f step.txt", planned)
		chain++
	}

	before := stateCounts(t, c)
	c.ok("edit", root, "the first step, described differently")
	after := stateCounts(t, c)

	if after["STALE"] != 0 {
		t.Errorf("an edit of an unstarted root left %d stale node(s): %v", after["STALE"], after)
	}
	// Nothing of the plan exists, so nothing became workable: a plan stays a plan until somebody runs it.
	if after["PENDING"] != before["PENDING"] || after["READY"] != before["READY"] {
		t.Errorf("planned nodes moved: before %v, after %v", before, after)
	}
	// The root is workable because nothing is above it; the planned nodes under it are not.
	if after["READY"] != 1 || after["PENDING"] != chain {
		t.Errorf("the plan is not one ready root with %d planned nodes under it: %v", chain, after)
	}
	if next := c.ok("next"); strings.Contains(next, "replay") {
		t.Errorf("next asks for a replay of work nobody did:\n%s", next)
	}
}

// TestScenarioApprovedGateReadsAsApproved is the same honesty about a promise: a gate is a question
// to a person, and it stops being one the moment the person answered it.
func TestScenarioApprovedGateReadsAsApproved(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The review gate is asked for at creation: wp add is the only command that can set one.
	gated := strings.Fields(strings.SplitN(
		c.ok("add", "the release", "--invariant", "test -f release.txt", "--review"), "\n", 2)[0])[0]
	if err := os.WriteFile(filepath.Join(strings.TrimSpace(c.ok("start", gated)), "release.txt"),
		[]byte("one\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if doc := c.json("verify", "--json", gated); doc["status"] != "REVIEW" {
		t.Fatalf("a gated node should wait at REVIEW, got %v", doc["status"])
	}

	waiting := canvasLineOf(t, c.ok("status"), gated)
	if !strings.Contains(waiting, "REVIEW") || !strings.Contains(waiting, "needs approve") {
		t.Fatalf("an open gate must promise approve: %q", waiting)
	}

	c.ok("approve", gated)
	closed := canvasLineOf(t, c.ok("status"), gated)
	if !strings.Contains(closed, "VERIFIED") {
		t.Fatalf("an approved node is verified: %q", closed)
	}
	if strings.Contains(closed, "needs approve") {
		t.Errorf("a closed gate still asks for approval: %q", closed)
	}
	if !strings.Contains(closed, "approved") {
		t.Errorf("a closed gate should say the gate was closed: %q", closed)
	}
	if tree := c.ok("graph"); strings.Contains(tree, "needs approve") {
		t.Errorf("the tree still promises approval of a closed gate:\n%s", tree)
	}
	// The machine surface keeps the fact it always had: the gate flag, plus the state.
	if node := nodeFor(t, c, gated); node["review"] != true {
		t.Errorf("the gate flag must stay in the document: %v", node)
	}
}

// stateCounts reads the state counts the status document carries: the summary a reader of a large
// graph sees before any row.
func stateCounts(t *testing.T, c *harness) map[string]int {
	t.Helper()
	out := map[string]int{}
	counts, _ := c.json("--json", "status")["counts"].(map[string]any)
	for state, count := range counts {
		n, _ := count.(float64)
		out[state] = int(n)
	}
	return out
}
