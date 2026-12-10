package main

import (
	"strings"
	"testing"
)

// TestScenarioNextListsOneLinePerNode pins the shape of the work queue: one flat line per node, with
// the command to type on the same line. The old layout spent four lines on a node, which on a busy
// stream turned the queue into a scroll of indented fragments that neither a human nor markdown reads.

func TestScenarioNextListsOneLinePerNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser", "test -f auth/parse.go")
	child := addNode(t, c, "cover the expiry", "test -f auth/clock.go", root)

	out := c.ok("next")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	rows := 0
	for _, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Errorf("no line of the queue may be indented:\n%q", line)
		}
		if strings.Contains(line, "READY") || strings.Contains(line, "HEALING") {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("the queue offered %d rows, want the one ready node:\n%s", rows, out)
	}
	row := ""
	for _, line := range lines {
		if strings.Contains(line, "READY") {
			row = line
		}
	}
	if !strings.HasPrefix(row, handleOf(t, c, root)+" READY ") {
		t.Errorf("a row must start with the handle and the status:\n%q", row)
	}
	if !strings.Contains(row, "fix the parser") {
		t.Errorf("the row must carry the intent:\n%q", row)
	}
	if !strings.Contains(row, "next: wp start "+handleOf(t, c, root)) {
		t.Errorf("the row must end with the command to type:\n%q", row)
	}
	if !strings.Contains(row, "tries 0/3, 3 left") {
		t.Errorf("the row must state the budget:\n%q", row)
	}
	if !strings.Contains(row, "invariant test -f auth/parse.go") {
		t.Errorf("a node offered for a first start must show what will run:\n%q", row)
	}

	// A healing node: the budget and the sandbox travel on the row, and the command is the re-verify.
	s0 := strings.TrimSpace(c.ok("start", root))
	writeFile(t, s0+"/auth/parse.go", "package auth\n")
	c.ok("verify", root)
	s1 := strings.TrimSpace(c.ok("start", child))
	writeFile(t, s1+"/auth/other.txt", "x\n")
	c.run("verify", child)
	healed := c.ok("next")
	if !strings.Contains(healed, handleOf(t, c, child)+" HEALING") {
		t.Errorf("the healing node must be offered:\n%s", healed)
	}
	if !strings.Contains(healed, "tries 1/3, 2 left") {
		t.Errorf("the spent attempt must be on the row:\n%s", healed)
	}
	if !strings.Contains(healed, "next: wp inspect "+handleOf(t, c, child)+", fix, then wp verify ") {
		t.Errorf("the row must say to re-verify:\n%s", healed)
	}
	if strings.Contains(healed, "\n        invariant") || strings.Contains(healed, "\n        worktree") {
		t.Errorf("the queue still prints continuation lines:\n%s", healed)
	}
}
