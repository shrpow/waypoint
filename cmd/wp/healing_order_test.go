package main

import (
	"strings"
	"testing"
	"waypoint/internal/graph"
)

// A failing node writes several lines. The one that says why has to come first: in a terminal
// scrolled by a worker, "status HEALING, attempts left 2" above the reason reads as if the state
// were the problem and the error a footnote.

func TestScenarioHealingOrder(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "a step that fails", "exit 1")
	c.ok("start", node)

	code, _, stderr := c.run("verify", node)
	if code != exitCheck {
		t.Fatalf("the failing invariant must exit %d, got %d\n%s", exitCheck, code, stderr)
	}
	assertFailurePrecedesState(t, stderr)
	if !strings.Contains(stderr, "status HEALING") {
		t.Errorf("the state line must say what the node became:\n%s", stderr)
	}

	// Spend the budget: the same ordering holds for the terminal state.
	var blocked string
	for i := 0; i < graph.MaxAttempts-1; i++ {
		_, _, blocked = c.run("verify", node)
	}
	if !strings.Contains(blocked, "is BLOCKED") && !strings.Contains(blocked, "attempts left 0") {
		t.Fatalf("the node should be blocked by now:\n%s", blocked)
	}
	assertFailurePrecedesState(t, blocked)
	if !strings.Contains(blocked, "state: status BLOCKED, attempts left 0") {
		t.Errorf("the state must report an exhausted budget:\n%s", blocked)
	}

	// Re-running a blocked node by hand must not report a negative budget.
	_, _, again := c.run("verify", node)
	assertFailurePrecedesState(t, again)
	if strings.Contains(again, "attempts left -") {
		t.Errorf("attempts left cannot be negative:\n%s", again)
	}

	// Machine output is unaffected: the document on stdout already carries status and attempts, so
	// the error object must not grow a second copy of them.
	code, stdout, stderr := c.run("--json", "verify", node)
	if code != exitCheck {
		t.Fatalf("json verify = %d\n%s", code, stderr)
	}
	doc := decode(t, stdout)
	if doc["status"] != "BLOCKED" {
		t.Errorf("document status = %v", doc["status"])
	}
	if strings.Contains(stderr, "state:") {
		t.Errorf("--json must not repeat the state on stderr:\n%s", stderr)
	}
}

// assertFailurePrecedesState checks the failure, its hint and the resulting state arrive in that
// order - the order a reader needs.
func assertFailurePrecedesState(t *testing.T, stderr string) {
	t.Helper()
	failure := strings.Index(stderr, "wp: node")
	hint := strings.Index(stderr, "hint:")
	state := strings.Index(stderr, "state: status")
	if failure < 0 || hint < 0 || state < 0 {
		t.Fatalf("the message is incomplete:\n%s", stderr)
	}
	if !(failure < hint && hint < state) {
		t.Errorf("want wp: ... / hint: ... / state: ... in that order:\n%s", stderr)
	}
}
