package main

import (
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// wp link is the correction the graph used to lack. Two siblings planned in parallel turn out to
// touch the same files, and the only way to fix the shape of the plan used to be wp rm --force plus
// recreating the nodes - which destroys the snapshot, the journal history and the attempt budget of
// work that is already done. A rewire is one NODE_RELINKED record and nothing else changes.

// TestScenarioLinkRewsEdges pins that a rewire replaces the edge set, in both directions of every
// edge, and that the tree and the document say the same thing afterwards.
func TestScenarioLinkRewsEdges(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the parser", "test -f a.txt")
	left := addNode(t, c, "the writer", "test -f b.txt", root)
	right := addNode(t, c, "the reader", "test -f c.txt", root)
	join := addNode(t, c, "the join", "test -f d.txt", left)

	// Move the join from the left sibling to the right one: --after adds, --drop takes away, and
	// together they replace the edge set.
	c.ok("link", join, "--after", right, "--drop", left)
	node := nodeFor(t, c, join)
	parents := pairStrings(t, node["parents"])
	if len(parents) != 1 || parents[0] != handleOf(t, c, right) {
		t.Fatalf("parents = %v, want only %s", parents, handleOf(t, c, right))
	}
	if _, present := node["parent_ids"]; !present {
		t.Errorf("the document must keep the uuids as well: %v", node)
	}

	// Both directions agree: the left sibling no longer lists the join, the right one does.
	edges := pairList(t, c.json("--json", "graph")["edges"])
	want := [][2]string{{handleOf(t, c, root), handleOf(t, c, left)},
		{handleOf(t, c, root), handleOf(t, c, right)},
		{handleOf(t, c, right), handleOf(t, c, join)}}
	if len(edges) != len(want) {
		t.Fatalf("edges = %v, want %v", edges, want)
	}
	for i := range want {
		if edges[i] != want[i] {
			t.Errorf("edge %d = %v, want %v", i, edges[i], want[i])
		}
	}
	tree := c.ok("graph")
	joinLine, _ := nodeLine(t, treeLines(t, tree), handleOf(t, c, join))
	if !strings.Contains(joinLine, strings.ToLower(handleOf(t, c, right))) &&
		!strings.Contains(tree, handleOf(t, c, right)) {
		t.Errorf("the tree must show the new parent:\n%s", tree)
	}

	// --drop takes an edge away, and dropping the last one makes the node a root.
	c.ok("link", join, "--drop", right)
	if got := pairStrings(t, nodeFor(t, c, join)["parents"]); len(got) != 0 {
		t.Errorf("parents = %v, want the node to be a root", got)
	}
	if workable := nodeFor(t, c, join)["workable"]; workable != true {
		t.Errorf("a root with nothing above it is workable: %v", nodeFor(t, c, join))
	}
}

// TestLinkKeepsSnapshotAndHistory is the reason the command exists: everything the node already is
// survives the rewire.
func TestLinkKeepsSnapshotAndHistory(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the parser", "test -f a.txt")
	buildNode(t, c, root, "a.txt", "one\n")
	sibling := addNode(t, c, "the helper", "test -f h.txt", root)
	buildNode(t, c, sibling, "h.txt", "helper\n")
	target := addNode(t, c, "the writer", "test -f b.txt", root)
	buildNode(t, c, target, "b.txt", "two\n")

	before := nodeFor(t, c, target)
	wantCommit, _ := before["commit"].(string)
	if wantCommit == "" {
		t.Fatalf("precondition: the node should hold a snapshot, got %v", before)
	}

	c.ok("link", target, "--after", sibling)
	after := nodeFor(t, c, target)
	if got, _ := after["commit"].(string); got != wantCommit {
		t.Errorf("the snapshot moved: %q became %q", wantCommit, got)
	}
	if after["status"] != before["status"] {
		t.Errorf("status moved: %v became %v", before["status"], after["status"])
	}
	if after["intent"] != before["intent"] || after["invariant"] != before["invariant"] {
		t.Errorf("the content of the node changed: %v / %v", after["intent"], after["invariant"])
	}
	if after["handle"] != before["handle"] {
		t.Errorf("the handle changed: %v became %v", before["handle"], after["handle"])
	}
	// A new parent the node never recorded as a base reads as drift: the change is still true, the
	// ground is not, and wp replay is what carries it over.
	if after["needs_rebase"] != true {
		t.Errorf("the node proved itself against the old parents, it must report drift: %v", after)
	}

	// The journal keeps every earlier record and gains exactly one rewire.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeRelinked] != 1 {
		t.Errorf("journal = %v, want exactly one NODE_RELINKED", kinds)
	}
	if kinds[ledger.KindCheckPassed] != 3 || kinds[ledger.KindNodeCommitted] != 3 {
		t.Errorf("the records of the verified node must survive: %v", kinds)
	}
	history := c.ok("history")
	if !strings.Contains(history, "NODE_RELINKED") {
		t.Errorf("the rewire must be readable in history:\n%s", history)
	}
}

// pairStrings reads a JSON array of strings.
func pairStrings(t *testing.T, raw any) []string {
	t.Helper()
	list, _ := raw.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}
