package main

import (
	"strings"
	"testing"

	"waypoint/internal/ledger"
)

// A --review node is the one stop wp promises a human. These tests hold that promise from the
// other side: nothing that merely reads the graph may close the gate, and the command that does
// close it writes exactly one record.

func TestScenarioReadOnlyCommandsNeverApprove(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	plain := addNode(t, c, "parse the header", "test -f auth/parse.go")
	c.ok("start", plain)
	c.ok("verify", plain)
	gated := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f auth/parse.go && go vet ./auth", "--review",
		"--after", plain), "\n", 2)[0])[0]
	c.ok("start", gated)
	if out := c.ok("verify", gated); !strings.Contains(out, "REVIEW") {
		t.Fatalf("a passing gated node must wait in REVIEW:\n%s", out)
	}

	before := c.journalLineCount("main")
	reads := [][]string{
		{"status"}, {"status", "--json"}, {"next"}, {"next", "--json"},
		{"inspect", gated}, {"inspect", gated, "--json"},
		{"merge", "--dry-run"}, {"merge", "--dry-run", "--json"},
		{"stream", "list"}, {"version"},
	}
	for _, args := range reads {
		code, stdout, stderr := c.run(args...)
		if code != exitOK {
			t.Fatalf("wp %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
		}
	}

	if after := c.journalLineCount("main"); after != before {
		t.Errorf("read-only commands appended %d records, want 0", after-before)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 0 {
		t.Errorf("the journal holds %d NODE_APPROVED records, want 0 before any approval", got)
	}
	if got := nodeFor(t, c, gated)["status"]; got != "REVIEW" {
		t.Errorf("status = %v, want REVIEW: a read must not move the gate", got)
	}
	if human := c.json("status", "--json")["needs_human"].([]any); len(human) != 1 {
		t.Errorf("needs_human = %v, want the gated node still waiting", human)
	}
}

func TestScenarioApproveWritesOneApprovedEvent(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	plain := addNode(t, c, "parse the header", "test -f auth/parse.go")
	gated := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f auth/parse.go && go vet ./auth", "--review",
		"--after", plain), "\n", 2)[0])[0]

	// VERIFIED without a gate is reached by a passing check, and an approval record is not what
	// makes it so: a journal where VERIFIED nodes carried approvals could not be told apart from
	// one where a human had said yes.
	c.ok("start", plain)
	c.ok("verify", plain)
	if got := nodeFor(t, c, plain)["status"]; got != "VERIFIED" {
		t.Fatalf("status = %v, want VERIFIED", got)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 0 {
		t.Errorf("a node without a gate must not be approved: %d NODE_APPROVED records", got)
	}
	if code, _, stderr := c.run("approve", plain); code == exitOK ||
		!strings.Contains(stderr, "nothing to approve") {
		t.Errorf("approving an unguarded node must be refused: %d\n%s", code, stderr)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 0 {
		t.Errorf("the refused approval still wrote records: %d", got)
	}

	// The gated child: one approval, one record, and it names the snapshot it accepted.
	c.ok("start", gated)
	c.ok("verify", gated)
	before := c.journalLineCount("main")
	snapshot := nodeFor(t, c, gated)["commit"].(string)
	if out := c.ok("approve", gated); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("approve output:\n%s", out)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 1 {
		t.Errorf("NODE_APPROVED records = %d, want exactly 1", got)
	}
	if got := c.journalLineCount("main"); got != before+1 {
		t.Errorf("the journal grew by %d records, want 1", got-before)
	}
	history := c.json("inspect", gated, "--json")["node"].(map[string]any)["history"].([]any)
	found := ""
	for _, item := range history {
		rec := item.(map[string]any)
		if rec["type"] == "NODE_APPROVED" {
			found = rec["detail"].(string)
		}
	}
	if found == "" || !strings.Contains(found, shortCommit(snapshot)) {
		t.Errorf("the approval must record the accepted snapshot %s, history says %q",
			snapshot, found)
	}

	// A second approve is a no-op that says so, and writes nothing.
	before = c.journalLineCount("main")
	if code, _, stderr := c.run("approve", gated); code == exitOK ||
		!strings.Contains(stderr, "nothing to approve") {
		t.Errorf("a closed gate must refuse again: %d\n%s", code, stderr)
	}
	if got := c.journalLineCount("main"); got != before {
		t.Errorf("the refused approve wrote %d records, want 0", got-before)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 1 {
		t.Errorf("NODE_APPROVED records = %d, want the single real approval", got)
	}
}
