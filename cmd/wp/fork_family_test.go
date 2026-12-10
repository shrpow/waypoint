package main

import (
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A fork is a guess: the same step, tried in parallel. The family is what makes the guesses
// readable as guesses - the root of the fork chain, recorded on every fork so "how many variants
// exist for this step" has one answer, and shown on the row so the competing handles are visible
// together. Before 0.4.0 the record carried only the direct parent, and a fork of a fork hid the
// fact that it was a branch of the same step.

// TestScenarioForkRecordsFamily pins the record and the display: three forks of one step, one
// family, and every report says so.
func TestScenarioForkRecordsFamily(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	base := addNode(t, c, "the step under study", "test -f step.txt")
	buildNode(t, c, base, "step.txt", "one\n")
	baseH := handleOf(t, c, base)

	// Three hypotheses: two forks of the step, and a fork of a fork - the family stays together.
	f1H := forkHandle(t, c, base, "hypothesis one: custom RC4")
	f2H := forkHandle(t, c, base, "hypothesis two: modified LZ4")
	f3H := forkHandle(t, c, f1H, "hypothesis three: VM bytecode")

	// The journal carries the family on every fork: three records, one root.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeForked] != 3 {
		t.Fatalf("journal = %v, want three NODE_FORKED", kinds)
	}
	history := c.ok("history")
	if n := strings.Count(history, "family "+baseH); n != 3 {
		t.Errorf("history names the family %d time(s), want 3:\n%s", n, history)
	}
	// The fork of a fork names its direct parent too: the chain is readable, not hidden.
	if !strings.Contains(history, "from "+f1H) {
		t.Errorf("history must name the direct parent of the third fork:\n%s", history)
	}

	// The row of a fork of a fork carries the family: the competing handles are visible together.
	status := c.ok("status")
	f3Row := canvasLineOf(t, status, f3H)
	if !strings.Contains(f3Row, "family "+baseH) {
		t.Errorf("the fork of a fork must name the family:\n%s", f3Row)
	}
	if !strings.Contains(f3Row, "fork of "+f1H) {
		t.Errorf("the row must also name the direct parent:\n%s", f3Row)
	}
	// A first-level fork's family is its parent: no redundant fact, the handle says it.
	f1Row := canvasLineOf(t, status, f1H)
	if !strings.Contains(f1Row, "fork of "+baseH) {
		t.Errorf("the first-level fork must name its parent:\n%s", f1Row)
	}
	if strings.Contains(f1Row, "family ") {
		t.Errorf("a first-level fork does not need a redundant family fact:\n%s", f1Row)
	}

	// The document carries the family for every fork, by the handle a reader can type back.
	for _, f := range []string{f1H, f2H, f3H} {
		node := nodeFor(t, c, f)
		if node["family"] != baseH {
			t.Errorf("family = %v, want %s", node["family"], baseH)
		}
	}

	// The tree says the same thing: the graph prints the same row.
	graph := c.ok("graph")
	if !strings.Contains(graph, "family "+baseH) {
		t.Errorf("the tree must carry the family on the fork's row:\n%s", graph)
	}
}

// forkHandle runs wp fork and returns the handle the command prints: the first field of the first
// line, which is the form every other command accepts.
func forkHandle(t *testing.T, c *harness, from, intent string) string {
	t.Helper()
	out := c.ok("fork", from, intent)
	return strings.Fields(strings.SplitN(out, "\n", 2)[0])[0]
}
