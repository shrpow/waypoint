package main

import (
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A fork family is a set of guesses about one step. The election closes it: the winner stays, the
// siblings are retired behind their insurance, and the children of the losers move to the winner.
// This is the safe alternative to wp rm --force on a fork that lost: the work is insured before it
// is retired, the children are relinked before the parent leaves, and a failure at any step refuses
// the pick - nothing is retired halfway.

// forkWith creates a hypothesis with its own invariant: a fork of a root shares the root's
// (empty) parents, so its sandbox is cut from the stream base, not from the source's snapshot -
// the hypothesis brings its own artifact and answers for itself.
func forkWith(t *testing.T, c *harness, from, intent, invariant string) string {
	t.Helper()
	out := c.ok("fork", from, intent, "--invariant", invariant)
	return strings.Fields(strings.SplitN(out, "\n", 2)[0])[0]
}

// familyFixture builds the shape the election exists for: one step under study, two competing
// hypotheses, both proved.
func familyFixture(t *testing.T) (*harness, string, string, string) {
	t.Helper()
	c := newGoProject(t)
	c.ok("init")
	base := addNode(t, c, "the step under study", "test -f base.txt")
	buildNode(t, c, base, "base.txt", "one\n")
	f1 := forkWith(t, c, base, "hypothesis one", "test -f step.txt")
	f2 := forkWith(t, c, base, "hypothesis two", "test -f step.txt")
	buildNode(t, c, f1, "step.txt", "hypothesis one\n")
	buildNode(t, c, f2, "step.txt", "hypothesis two\n")
	return c, handleOf(t, c, base), f1, f2
}

// TestScenarioPickDiscardsLosers pins the retirement: the loser leaves the graph, its work is
// insured behind a ref, and the journal says it was retired - not merely deleted.
func TestScenarioPickDiscardsLosers(t *testing.T) {
	c, baseH, f1, f2 := familyFixture(t)

	doc := c.json("pick", "--json", f2)
	if doc["winner"] != f2 {
		t.Errorf("winner = %v, want %s", doc["winner"], f2)
	}
	if doc["family"] != baseH {
		t.Errorf("family = %v, want %s", doc["family"], baseH)
	}
	discarded, _ := doc["discarded"].([]any)
	if len(discarded) != 1 {
		t.Fatalf("discarded = %v, want the one loser", doc["discarded"])
	}
	entry := discarded[0].(map[string]any)
	if entry["handle"] != f1 {
		t.Errorf("discarded[0] = %v, want %s", entry, f1)
	}
	ref, _ := entry["saved"].(string)
	if ref == "" {
		t.Errorf("the loser held a snapshot, its work must be insured: %v", entry)
	}

	// The insurance is real: the ref exists and holds the loser's work.
	if got := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", ref)); got == "" {
		t.Errorf("the insurance ref %s does not resolve", ref)
	}
	tree := gitIn(t, c.dir, "ls-tree", "-r", "--name-only", ref)
	if !strings.Contains(tree, "step.txt") {
		t.Errorf("the insurance ref must hold the loser's work:\n%s", tree)
	}

	// The loser left the graph; the winner and the family root stay.
	status := c.ok("status")
	if strings.Contains(status, " "+f1+" ") {
		t.Errorf("the retired fork must be gone from the graph:\n%s", status)
	}
	for _, h := range []string{baseH, f2} {
		if !strings.Contains(status, h) {
			t.Errorf("%s must stay in the graph:\n%s", h, status)
		}
	}

	// The journal carries the retirement and the insurance.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeDiscarded] != 1 {
		t.Errorf("journal = %v, want exactly one NODE_DISCARDED", kinds)
	}
	if kinds[ledger.KindWorkSaved] != 1 {
		t.Errorf("journal = %v, want the insurance record", kinds)
	}
}

// TestScenarioPickReparentsChildren pins the relink: the children of the loser move to the winner
// before it leaves, and they keep their own work.
func TestScenarioPickReparentsChildren(t *testing.T) {
	c, _, f1, f2 := familyFixture(t)
	child := addNode(t, c, "the follow-up", "test -f follow.txt", f1)
	buildNode(t, c, child, "follow.txt", "next\n")
	childH := handleOf(t, c, child)

	c.json("pick", "--json", f2)

	// The child now stands on the winner.
	edges := pairList(t, c.json("--json", "graph")["edges"])
	found := false
	for _, e := range edges {
		if e[0] == f2 && e[1] == childH {
			found = true
		}
		if e[0] == f1 {
			t.Errorf("the retired fork still holds an edge:\n%v", edges)
		}
	}
	if !found {
		t.Errorf("edges = %v, want the child on %s", edges, f2)
	}
	// The child keeps its proof: the relink moves the edge, not the work.
	if got := nodeFor(t, c, child)["status"]; got != "VERIFIED" {
		t.Errorf("child status = %v, want VERIFIED: the relink moves the edge, not the work", got)
	}
	// The journal carries the relink and the retirement.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeRelinked] != 1 {
		t.Errorf("journal = %v, want the relink of the child", kinds)
	}
	if kinds[ledger.KindNodeDiscarded] != 1 {
		t.Errorf("journal = %v, want the retirement of the loser", kinds)
	}
}

// TestScenarioPickRefusesBadElections pins the refusals: the winner must be a verified fork, and
// a family with no siblings has nothing to elect between.
func TestScenarioPickRefusesBadElections(t *testing.T) {
	c, baseH, _, _ := familyFixture(t)

	// The family root is not a fork: there is nothing to elect.
	code, _, stderr := c.run("pick", baseH)
	if code != exitUser || !strings.Contains(stderr, "not one") {
		t.Errorf("pick of the root: code %d\n%s", code, stderr)
	}
	// An unproved fork is not a winner yet: a fresh hypothesis with no snapshot.
	prove := forkWith(t, c, baseH, "hypothesis unproved", "test -f step.txt")
	code, _, stderr = c.run("pick", prove)
	if code != exitUser || !strings.Contains(stderr, "must be verified") {
		t.Errorf("pick of an unverified fork: code %d\n%s", code, stderr)
	}
	// A fork with no siblings has nothing to retire: the winner is proved, the family is just it.
	c2 := newGoProject(t)
	c2.ok("init")
	only := addNode(t, c2, "the only step", "test -f base.txt")
	buildNode(t, c2, only, "base.txt", "one\n")
	lone := forkWith(t, c2, only, "the only hypothesis", "test -f step.txt")
	buildNode(t, c2, lone, "step.txt", "one\n")
	code, _, stderr = c2.run("pick", lone)
	if code != exitUser || !strings.Contains(stderr, "nothing to pick") {
		t.Errorf("pick with no siblings: code %d\n%s", code, stderr)
	}
}
