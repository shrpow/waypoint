package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A person reviewing a gated node asks for one line to change. Today that small fix has two
// outcomes, and both are wrong: 'wp verify' refuses the node because it is already green, so the
// snapshot the approver reads is not the code in the sandbox; or the operator reaches for 'wp edit'
// with the same intent and the same invariant, which spends an attempt, marks every descendant STALE
// and states a change of requirement that never happened.
//
// 'wp verify <id> --recheck' is the third door: re-snapshot, re-prove, keep the status, spend
// nothing. A failure still costs an attempt, so the flag is not a way to shop for a green run.

func TestScenarioVerifyRecheckKeepsReviewGate(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gated := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f api.go", "--review"), "\n", 2)[0])[0]
	sandbox := strings.TrimSpace(c.ok("start", gated))
	writeFile(t, filepath.Join(sandbox, "api.go"), "package api\n\n// V1 is the reviewed shape.\n")
	if out := c.ok("verify", gated); !strings.Contains(out, "REVIEW") {
		t.Fatalf("a gated node that passed must wait in REVIEW:\n%s", out)
	}

	before := nodeFor(t, c, gated)
	lines := c.journalLineCount("main")

	// The reviewer asks for a rename; the agent does it inside the sandbox.
	writeFile(t, filepath.Join(sandbox, "api.go"), "package api\n\n// V2 is the reviewed shape.\n")

	// A plain verify still refuses: the node is not work, it is an answer waiting to be given.
	if code, _, stderr := c.run("verify", gated); code == exitOK ||
		!strings.Contains(stderr, "--recheck") {
		t.Errorf("the refusal of a REVIEW node must name the recheck door: %d\n%s", code, stderr)
	}

	out := c.ok("verify", gated, "--recheck")
	if !strings.Contains(out, "REVIEW") {
		t.Errorf("a passing recheck must leave the gate closed:\n%s", out)
	}
	after := nodeFor(t, c, gated)
	if after["status"] != "REVIEW" {
		t.Errorf("status = %v, want REVIEW", after["status"])
	}
	if after["commit"] == before["commit"] || after["commit"] == "" {
		t.Errorf("the snapshot did not move: %v, was %v", after["commit"], before["commit"])
	}
	if after["attempts"] != before["attempts"] {
		t.Errorf("attempts = %v, want the unchanged %v", after["attempts"], before["attempts"])
	}

	// The diff the approver is about to read is the new code, not the old snapshot.
	patch := c.json("inspect", gated, "--diff", "--json")["node"].(map[string]any)["diff"].(string)
	if !strings.Contains(patch, "V2") || strings.Contains(patch, "V1 is") {
		t.Errorf("the reviewed diff must show the re-checked content:\n%s", patch)
	}

	// Nothing was invalidated and no requirement was re-described: the two records a fake 'wp edit'
	// would have written are absent, and the journal only grew by the recheck itself.
	history := c.json("inspect", gated, "--json")["node"].(map[string]any)["history"].([]any)
	kinds := map[string]int{}
	for _, item := range history {
		rec := item.(map[string]any)
		kinds[rec["type"].(string)]++
	}
	if kinds["NODE_EDITED"] != 0 || kinds["NODE_STALE"] != 0 {
		t.Errorf("a recheck must not touch the requirement or invalidate descendants: %v", kinds)
	}
	if kinds["NODE_COMMITTED"] != 2 || kinds["CHECK_PASSED"] != 2 {
		t.Errorf("the recheck must be auditable as a second snapshot and run: %v", kinds)
	}
	if got := c.journalLineCount("main"); got <= lines {
		t.Errorf("the journal stayed at %d records, want the recheck recorded", got)
	}
	// The message names what happened, so 'wp inspect' can tell a recheck from a retry.
	// The branch commit says what happened, so a recheck is not mistaken for a healing retry.
	if subject := gitIn(t, sandbox, "log", "-1", "--format=%s"); !strings.Contains(subject, "recheck") {
		t.Errorf("the snapshot commit is %q, want it labelled a recheck", subject)
	}

	// Approving afterwards still works: the gate was never moved, only re-proven.
	if out := c.ok("approve", gated); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("approving after a recheck must close the node:\n%s", out)
	}
}

func TestScenarioRecheckSpendsNoAttempt(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gated := strings.Fields(strings.SplitN(c.ok("add", "guard the endpoint",
		"--invariant", "grep -q GATE api.go", "--review"), "\n", 2)[0])[0]
	sandbox := strings.TrimSpace(c.ok("start", gated))
	writeFile(t, filepath.Join(sandbox, "api.go"), "// GATE\n")
	c.ok("verify", gated)

	// Three successful rechecks cost nothing: the budget is for repairs, not for re-proofs.
	for i := 1; i <= 3; i++ {
		writeFile(t, filepath.Join(sandbox, "api.go"), "// GATE, touched again\n")
		if out := c.ok("verify", gated, "--recheck"); !strings.Contains(out, "REVIEW") {
			t.Fatalf("recheck %d must keep the gate:\n%s", i, out)
		}
		if got := nodeFor(t, c, gated)["attempts"]; got != float64(0) {
			t.Fatalf("recheck %d spent an attempt: %v", i, got)
		}
	}

	// A failing recheck is a real failure and pays for it: the flag cannot launder a broken node.
	writeFile(t, filepath.Join(sandbox, "api.go"), "// taken away\n")
	code, stdout, stderr := c.run("--json", "verify", gated, "--recheck")
	if code != exitCheck {
		t.Fatalf("a failing recheck must exit %d, got %d\n%s\n%s", exitCheck, code, stdout, stderr)
	}
	doc := decode(t, stdout)
	if doc["status"] != "HEALING" {
		t.Errorf("status = %v, want HEALING after a failing recheck", doc["status"])
	}
	if doc["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want the failed run counted", doc["attempts"])
	}

	// From HEALING the node is ordinary work again, and --recheck is not the door for it.
	if code, _, stderr := c.run("verify", gated, "--recheck"); code == exitOK ||
		!strings.Contains(stderr, "already accepted") {
		t.Errorf("--recheck must refuse work that is not accepted yet: %d\n%s", code, stderr)
	}
	writeFile(t, filepath.Join(sandbox, "api.go"), "// GATE again\n")
	if out := c.ok("verify", gated); !strings.Contains(out, "REVIEW") {
		t.Fatalf("the healed node must go back behind its gate:\n%s", out)
	}
	if got := nodeFor(t, c, gated)["attempts"]; got != float64(1) {
		t.Errorf("attempts = %v, want the one failure kept", got)
	}
}
