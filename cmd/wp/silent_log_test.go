package main

import (
	"strings"
	"testing"
)

// The log a node carries is what the next agent acts on. "(no output; exit code 1)" sends it back to
// read the invariant text and guess where it ran; the recorded run saves that round trip.

func TestScenarioSilentInvariantRecordsTheCommand(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "a step that says nothing", "exit 1")
	sandbox := strings.TrimSpace(c.ok("start", node))

	doc := verifyJSON(t, c, node)
	if doc["status"] != "HEALING" {
		t.Fatalf("status = %v, want HEALING", doc["status"])
	}
	log, _ := doc["check"].(map[string]any)["log"].(string)
	if !strings.Contains(log, "exit 1") || !strings.Contains(log, "(no output; exit code 1)") {
		t.Fatalf("the log must say both the command and the silence:\n%s", log)
	}
	if !strings.Contains(log, sandbox) {
		t.Errorf("the log must name the sandbox it ran in:\n%s", log)
	}
	if !strings.HasPrefix(log, "$ exit 1") {
		t.Errorf("the command line must be copy-pasteable:\n%s", log)
	}

	// The same text is what wp inspect and the journal show, not only the live document.
	inspected := c.json("--json", "inspect", node)["node"].(map[string]any)
	if got, _ := inspected["log"].(string); !strings.Contains(got, "$ exit 1") {
		t.Errorf("inspect log = %q", got)
	}

	// A command that does speak is logged verbatim: no echo, no decoration.
	c2 := newGoProject(t)
	c2.ok("init")
	loud := addNode(t, c2, "a step that explains itself", "echo the reason; exit 1")
	c2.ok("start", loud)
	loudDoc := verifyJSON(t, c2, loud)
	if got := loudDoc["check"].(map[string]any)["log"]; got != "the reason" {
		t.Errorf("a command with output must log its output alone: %q", got)
	}
}
