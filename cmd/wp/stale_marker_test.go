package main

import (
	"path/filepath"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/graph"
)

// A STALE marker is a claim about the future of a node: "replay me". Once the node has been proved
// again - by a passing invariant or by a human approval - the claim is discharged, and carrying it
// into VERIFIED makes the graph say two contradictory things about one node. The common shape of the
// bug was "p VERIFIED, stale by p": the edit that marked the node named the node itself as the cause.

func TestScenarioStaleMarkerClearedOnVerify(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	parent := addNode(t, c, "the parser", "test -f a.txt")
	child := addNode(t, c, "the keystore", "test -f c.txt", parent)
	buildNode(t, c, parent, "a.txt", "one\n")
	buildNode(t, c, child, "c.txt", "three\n")

	// Editing the parent makes it stale with itself as the cause, and the child stale by the parent.
	c.ok("--json", "edit", parent, "the parser, again")
	view := nodeFor(t, c, parent)
	if view["status"] != "STALE" || view["stale_cause"] != view["id"] {
		t.Fatalf("the edited node = %v / %v, want STALE by itself", view["status"], view["stale_cause"])
	}
	if !strings.Contains(c.ok("status"), "stale by") {
		t.Fatal("the header must show the cause while the node really is stale")
	}

	// Re-verifying the parent clears its own marker. The child stays stale: nothing has proved it.
	c.ok("verify", parent)
	after := nodeFor(t, c, parent)
	if after["status"] != "VERIFIED" {
		t.Fatalf("status = %v, want VERIFIED", after["status"])
	}
	if _, present := after["stale_cause"]; present {
		t.Errorf("a verified node must not carry a stale cause: %v", after["stale_cause"])
	}
	human := c.ok("status")
	if strings.Contains(human, handleOf(t, c, parent)+"  VERIFIED"+"  stale by") {
		t.Errorf("the state line contradicts itself:\n%s", human)
	}
	if open := nodeFor(t, c, child); open["stale_cause"] != view["id"] {
		t.Errorf("the descendant keeps its cause until it is replayed: %v", open["stale_cause"])
	}

	// Approval discharges it too: a human accepting the node is the same fact for the projection.
	c.ok("--json", "edit", child, "the keystore, wider", "--invariant", "test -f c.txt")
	if before := nodeFor(t, c, child); before["status"] != "STALE" {
		t.Fatalf("status = %v, want STALE", before["status"])
	}
	c.ok("verify", child)

	// A gated node: REVIEW, then approve. The marker must not survive the human decision either.
	gatedRow := strings.Fields(strings.SplitN(c.ok("add", "the gate", "--invariant", "test -f a.txt",
		"--review"), "\n", 2)[0])[0]
	gated := graphIDs(t, c)[gatedRow] // the uuid behind the printed handle, which is what a command takes
	build := strings.TrimSpace(c.ok("start", gated))
	writeFile(t, filepath.Join(build, "a.txt"), "one\n")
	if doc := c.json("--json", "verify", gated); doc["status"] != "REVIEW" {
		t.Fatalf("a gated node should wait at REVIEW, got %v", doc["status"])
	}
	c.ok("edit", gated, "the gate, retitled")
	if before := nodeFor(t, c, gatedRow); before["status"] != "STALE" {
		t.Fatalf("the retitled node = %v, want STALE", before["status"])
	}
	// A passing run brings the gated node back to REVIEW, and the stale cause goes with it.
	doc := verifyJSON(t, c, gated)
	if doc["status"] != "REVIEW" {
		t.Fatalf("verify of a gated node = %v, want REVIEW", doc["status"])
	}
	if _, present := doc["node"].(map[string]any)["stale_cause"]; present {
		t.Errorf("a re-checked node must not report a stale cause: %v", doc["node"])
	}
	c.ok("approve", gated)
	approved := nodeFor(t, c, gatedRow)
	if approved["status"] != "VERIFIED" {
		t.Errorf("approve = %v", approved["status"])
	}
	if _, present := approved["stale_cause"]; present {
		t.Errorf("an approved node must not report a stale cause: %v", approved["stale_cause"])
	}
}

func TestStaleCauseIsClearedInTheProjection(t *testing.T) {
	cause := uuid.MustParse("01a24054-2f02-7714-8f96-6f623e8f5ef0")
	events := []graph.Event{
		{Kind: graph.EventStreamCreated, BaseCommit: "base"},
		{Kind: graph.EventNodeAdded, Node: cause, Intent: "i", Invariant: "go test ./x"},
		{Kind: graph.EventNodeStale, Node: cause, Cause: cause, Note: "edited"},
		{Kind: graph.EventCheckPassed, Node: cause},
	}
	g, err := graph.Build("feat-test", events)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	node := g.Nodes()[0]
	if node.Status != graph.StatusVerified {
		t.Errorf("status = %v, want VERIFIED", node.Status)
	}
	if node.StaleCause != uuid.MustParse("00000000-0000-0000-0000-000000000000") {
		t.Errorf("StaleCause = %v, want it cleared by the passing run", node.StaleCause)
	}
}
