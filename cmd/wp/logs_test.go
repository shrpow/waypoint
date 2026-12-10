package main

import (
	"strings"
	"testing"
)

// The failure output is what an agent acts on. Reading it should be one command, not a JSON pipe
// through jq, and not a scroll past the intent, the invariant and the diff of 'wp inspect'.

func TestScenarioLogsTailsInvariantOutput(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// An invariant that speaks: the recorded output is what 'wp logs' exists to show.
	node := addNode(t, c, "write the endpoint",
		`sh -c 'seq 1 40; echo "compile: missing function main"; test -f endpoint.go && grep -q FUNC endpoint.go'`)
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, sandbox+"/endpoint.go", "package main\n\n// no function yet\n")

	code, _, _ := c.run("verify", node)
	if code == exitOK {
		t.Fatal("precondition: the invariant must fail")
	}

	out := c.ok("logs", node)
	if !strings.Contains(out, "missing function main") {
		t.Errorf("the recorded output must be printed: %q\n---\n%s", out, c.ok("inspect", node))
	}
	if !strings.Contains(out, "exit 1") {
		t.Errorf("the header must state the outcome:\n%s", out)
	}
	if !strings.Contains(out, "exit 1 in") {
		t.Errorf("the header must carry the duration:\n%s", out)
	}
	if !strings.Contains(out, "wp verify") && !strings.Contains(out, "wp inspect") {
		t.Errorf("the next step must be named:\n%s", out)
	}

	// --tail keeps the last lines, which is where the reason is, and says what it clipped.
	writeFile(t, sandbox+"/endpoint.go", strings.Repeat("// filler\n", 60)+"// no function yet\n")
	c.run("verify", node)
	clipped := c.ok("logs", node, "--tail", "3")
	if lines := len(strings.Split(strings.TrimRight(clipped, "\n"), "\n")); lines > 7 {
		t.Errorf("--tail 3 printed %d lines:\n%s", lines, clipped)
	}
	if !strings.Contains(clipped, "missing function main") {
		t.Errorf("the tail must keep the reason:\n%s", clipped)
	}
	if _, _, stderr := c.run("logs", node, "--tail", "3"); !strings.Contains(stderr, "of ") {
		t.Error("--tail must say how much it clipped")
	}

	doc := c.json("logs", node, "--tail", "2", "--json")
	run, _ := doc["run"].(map[string]any)
	if run == nil {
		t.Fatalf("no run object: %v", keysOf(doc))
	}
	for _, field := range []string{"seq", "type", "cmd", "exit_code", "lines", "shown", "log"} {
		if run[field] == nil {
			t.Errorf("run is missing %q: %v", field, run)
		}
	}
	if run["shown"].(float64) > run["lines"].(float64) {
		t.Errorf("shown %v exceeds lines %v", run["shown"], run["lines"])
	}
	if run["type"] != "CHECK_FAILED" {
		t.Errorf("type = %v, want the failing run the node last recorded", run["type"])
	}

	// A node that never ran says so, and points at the command that costs nothing.
	quiet := newGoProject(t)
	quiet.ok("init")
	unrun := addNode(t, quiet, "later", "true")
	quiet.ok("start", unrun)
	loggedOut := quiet.ok("logs", unrun)
	if !strings.Contains(loggedOut, "no invariant has run") ||
		!strings.Contains(loggedOut, "wp verify --dry-run") {
		t.Errorf("an unrun node must be answered honestly:\n%s", loggedOut)
	}

	// --tail with a word is refused, not ignored.
	if code, _, stderr := c.run("logs", node, "--tail", "many"); code == exitOK ||
		!strings.Contains(stderr, "--tail") {
		t.Errorf("a bad --tail = %d\n%s", code, stderr)
	}
}
