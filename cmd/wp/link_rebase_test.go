package main

import (
	"strings"
	"testing"
)

// A rewire does not move a parent's snapshot, but it does change the shape of the ground the patch
// sits on: the order of assembly, and which ancestors the change will land next to. The node itself
// and everything above it must report that as needs_rebase, and 'wp replay' is what carries the
// patch onto the new ground.

// TestScenarioLinkMarksDescendantsRebase pins the mark: the relinked node reports drift through its
// own base memory, its descendants carry the rewire, and the three reports - status, next and the
// document - all say it.
func TestScenarioLinkMarksDescendantsRebase(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the parser", "test -f a.txt")
	buildNode(t, c, root, "a.txt", "one\n")
	mid := addNode(t, c, "the writer", "test -f b.txt", root)
	buildNode(t, c, mid, "b.txt", "two\n")
	leaf := addNode(t, c, "the reader", "test -f c.txt", mid)
	buildNode(t, c, leaf, "c.txt", "three\n")

	other := addNode(t, c, "the second parser", "test -f z.txt")
	buildNode(t, c, other, "z.txt", "zero\n")

	midH, leafH := handleOf(t, c, mid), handleOf(t, c, leaf)
	otherH := handleOf(t, c, other)

	// The rewire adds a parent the node never recorded as a base.
	c.ok("link", mid, "--after", other)

	midView := nodeFor(t, c, mid)
	if midView["needs_rebase"] != true {
		t.Errorf("the relinked node = %v, want needs_rebase", midView["needs_rebase"])
	}
	if from, _ := midView["drifted_from"].([]any); len(from) == 0 || from[0] != otherH {
		t.Errorf("drifted_from = %v, want the new parent %s", midView["drifted_from"], otherH)
	}
	if midView["status"] != "VERIFIED" {
		t.Errorf("status = %v, want the lifecycle axis untouched by a rewire", midView["status"])
	}

	leafView := nodeFor(t, c, leaf)
	if leafView["needs_rebase"] != true {
		t.Errorf("the descendant = %v, want needs_rebase: its patch sits on the shape the old edges made",
			leafView["needs_rebase"])
	}
	if from, _ := leafView["drifted_from"].([]any); len(from) == 0 || from[0] != midH {
		t.Errorf("the descendant names %v, want the rewired ancestor %s", leafView["drifted_from"], midH)
	}

	// The three human reports say it, in the flat grammar: the row carries the fact, the status
	// section names the work, and next offers the one command that clears it.
	status := c.ok("status")
	if !strings.Contains(status, "base drifted: "+midH) || !strings.Contains(status, "base drifted: "+leafH) {
		t.Errorf("wp status must name both drifted nodes:\n%s", status)
	}
	if !strings.Contains(status, "next: wp replay "+midH) {
		t.Errorf("wp status must offer the command that fixes it:\n%s", status)
	}
	if _, _, stderr := c.run("next"); !strings.Contains(stderr, "needs a rebase (2)") {
		t.Errorf("wp next must state the rebase work:\n%s", stderr)
	}
	graph := c.ok("graph")
	if !strings.Contains(graph, "base drifted from "+otherH) {
		t.Errorf("the tree must carry the fact on the node's own row:\n%s", graph)
	}

	// A replay carries the patch onto the new ground and discharges the claim on the node itself.
	doc := c.json("replay", "--json", mid, "--timeout", "60s")
	if doc["status"] != "VERIFIED" {
		t.Fatalf("the replay of a verified node = %v, want VERIFIED\n%v", doc["status"], doc["check"])
	}
	if after := nodeFor(t, c, mid); after["needs_rebase"] == true {
		t.Errorf("the replay must discharge the node's own drift: %v", after["drifted_from"])
	}
	// The descendant keeps its claim until it is replayed too: nothing proved it against the new
	// shape yet.
	if after := nodeFor(t, c, leaf); after["needs_rebase"] != true {
		t.Errorf("the descendant must keep its claim until its own replay: %v", after)
	}
	c.json("replay", "--json", leaf, "--timeout", "60s")
	if after := nodeFor(t, c, leaf); after["needs_rebase"] == true {
		t.Errorf("the replayed descendant must be clear: %v", after["drifted_from"])
	}
}

// TestScenarioLinkDropMarksDrift pins the other direction: taking an edge away changes the ground
// too, because the patch was built with that parent in its base.
func TestScenarioLinkDropMarksDrift(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	first := addNode(t, c, "the parser", "test -f a.txt")
	buildNode(t, c, first, "a.txt", "one\n")
	second := addNode(t, c, "the clock", "test -f k.txt")
	buildNode(t, c, second, "k.txt", "zero\n")
	join := addNode(t, c, "the join", "test -f j.txt", first, second)
	buildNode(t, c, join, "j.txt", "two\n")

	firstH := handleOf(t, c, first)

	c.ok("link", join, "--drop", first)
	view := nodeFor(t, c, join)
	if view["needs_rebase"] != true {
		t.Fatalf("dropping a parent = %v, want needs_rebase", view["needs_rebase"])
	}
	if from, _ := view["drifted_from"].([]any); len(from) == 0 || from[0] != firstH {
		t.Errorf("drifted_from = %v, want the taken-away parent %s", view["drifted_from"], firstH)
	}
	if _, _, stderr := c.run("next"); !strings.Contains(stderr, "needs a rebase (1)") {
		t.Errorf("wp next must state the rebase work:\n%s", stderr)
	}
}
