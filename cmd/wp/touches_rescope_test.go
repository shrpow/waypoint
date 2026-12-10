package main

import (
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A mask is a promise about files, so re-declaring it has consequences that depend on the snapshot,
// not on the flag. Widening admits work that was already there. Narrowing can leave the snapshot
// holding paths the node no longer claims - and a node whose proof rests on files it has disowned is
// not verified, it is unreviewed.

func TestScenarioTouchWidenKeepsVerified(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := c.json("add", "--json", "the parser and its test",
		"--invariant", "test -f auth/parse.go && test -f auth/parse_test.go",
		"--touches", "auth/parse.go")["node"].(map[string]any)["id"].(string)
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeIn(t, sandbox, "auth/parse.go", "package auth\n")
	writeIn(t, sandbox, "auth/parse_test.go", "package auth\n")
	// The mask is widened before the snapshot is taken, so the work is admissible when it is proved.
	c.ok("edit", node, "--touches", "auth/parse.go", "--touches", "auth/parse_test.go")
	c.ok("verify", node)

	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Fatalf("status = %v, want VERIFIED: a wider mask invalidates nothing", got)
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeStale] != 0 {
		t.Errorf("journal kinds = %v, want no STALE record for a widening", kinds)
	}
}

func TestScenarioTouchNarrowInvalidates(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := c.json("add", "--json", "the parser and its test",
		"--invariant", "test -f auth/parse.go && test -f auth/parse_test.go",
		"--touches", "auth/*")["node"].(map[string]any)["id"].(string)
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeIn(t, sandbox, "auth/parse.go", "package auth\n")
	writeIn(t, sandbox, "auth/parse_test.go", "package auth\n")
	c.ok("verify", node)
	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Fatalf("fixture: status = %v", got)
	}
	before := journalKinds(t, c, "main")[ledger.KindNodeCommitted]

	// The scope is taken back to one file. The snapshot still changes two, so the node now holds work
	// it no longer claims, and the only honest state is STALE with the paths named.
	c.ok("edit", node, "--touches", "auth/parse.go")
	after := nodeFor(t, c, node)
	if after["status"] != "STALE" {
		t.Errorf("status = %v after narrowing past the snapshot, want STALE", after["status"])
	}
	if drift, _ := after["drifted_from"].([]any); drift != nil {
		t.Errorf("a narrowing is not drift: %v", drift)
	}
	// The reason is recorded in the journal, not only on the screen: a later reader of the archive
	// has to be able to tell why a green node went back to needing a replay.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeStale] == 0 {
		t.Errorf("journal kinds = %v, want the narrowing recorded as a stale claim", kinds)
	}
	notes := staleNotes(t, c)
	if !strings.Contains(notes, "out of scope") || !strings.Contains(notes, "auth/parse_test.go") {
		t.Errorf("the record must name the paths the node disowned: %s", notes)
	}

	// A snapshot is not retaken quietly: 'wp verify' refuses while the node's own work is outside the
	// mask it declared, and says so.
	code, _, stderr := c.run("--json", "verify", node)
	if code == exitOK {
		t.Fatal("verify must refuse a node whose snapshot is outside its scope")
	}
	if !strings.Contains(stderr, "auth/parse_test.go") {
		t.Errorf("the refusal must name the offending path: %d\n%s", code, stderr)
	}
	if journalKinds(t, c, "main")[ledger.KindNodeCommitted] != before {
		t.Error("the refused verify took a snapshot anyway")
	}

	// Widening the mask back does not undo the decision that was already taken. The node was found to
	// hold work it had disowned, and only a fresh proof says what it holds now - so it stays STALE
	// until 'wp verify' runs. A release that re-greened on a flag would be a status that lies twice.
	c.ok("edit", node, "--touches", "auth/*")
	widened := nodeFor(t, c, node)
	if widened["status"] == "VERIFIED" {
		t.Errorf("status = %v after widening back: a flag cannot prove a snapshot, only a run can",
			widened["status"])
	}
	// The refused verify left the node HEALING (the first violation spends an attempt, as it has
	// since 0.3.0); what matters is that it is still the operator's work to finish.
	if widened["workable"] != true {
		t.Errorf("the node stopped being workable after the mask came back: %v", widened)
	}
	c.ok("verify", node)
	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Errorf("after the mask was widened back, status = %v, want VERIFIED", got)
	}
}

// staleNotes concatenates the notes of every STALE record in the journal.
func staleNotes(t *testing.T, c *harness) string {
	t.Helper()
	records, err := c.journal("main").ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	var out strings.Builder
	for _, rec := range records {
		if stale, ok := rec.Data.(*ledger.NodeStale); ok && rec.Kind == ledger.KindNodeStale {
			out.WriteString(stale.Note + "\n")
		}
	}
	return out.String()
}
