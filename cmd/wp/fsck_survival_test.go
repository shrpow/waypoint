package main

import (
	"strings"
	"testing"
)

// The insurance is only insurance while someone can answer for it. A wp/survive ref that no journal
// recorded is state nobody owns - the same class of finding as an orphan sandbox, one level down -
// and a record whose ref has vanished is a promise the store no longer keeps.

// TestScenarioFsckAuditsSurvivalRefs pins both directions of the audit, and that the record reads
// back in the history grammar.
func TestScenarioFsckAuditsSurvivalRefs(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	node := addNode(t, c, "the writer", "test -f b.txt")
	buildNode(t, c, node, "b.txt", "two\n")
	h := handleOf(t, c, node)

	// A removal writes the insurance: the ref and the record travel together.
	c.ok("rm", "--force", "--discard-work", h)

	// The audit is clean while the journal owns the ref.
	if out := c.ok("fsck"); !strings.Contains(out, "no problems found") {
		t.Errorf("a recorded survival ref must not be a finding:\n%s", out)
	}

	// The record reads back in the flat grammar: history names the ref and the commit.
	if history := c.ok("history"); !strings.Contains(history, "wp/survive/main/"+h) {
		t.Errorf("history must carry the save record:\n%s", history)
	}

	// A ref no journal recorded: the finding names the ref.
	gitIn(t, c.dir, "update-ref", "refs/wp/survive/main/dead1234", "HEAD")
	code, stdout, _ := c.run("fsck")
	if code != exitUser {
		t.Fatalf("an unowned survival ref must exit %d, got %d\n%s", exitUser, code, stdout)
	}
	if !strings.Contains(stdout, "refs/wp/survive/main/dead1234") || !strings.Contains(stdout, "no journal recorded") {
		t.Errorf("the audit must name the orphan ref:\n%s", stdout)
	}
	gitIn(t, c.dir, "update-ref", "-d", "refs/wp/survive/main/dead1234")

	// A record whose ref has vanished: the finding names the stream and the ref.
	gitIn(t, c.dir, "update-ref", "-d", "refs/wp/survive/main/"+h)
	code, stdout, _ = c.run("fsck")
	if code != exitUser {
		t.Fatalf("a vanished survival ref must exit %d, got %d\n%s", exitUser, code, stdout)
	}
	if !strings.Contains(stdout, "refs/wp/survive/main/"+h) || !strings.Contains(stdout, "the ref is gone") {
		t.Errorf("the audit must name the vanished ref:\n%s", stdout)
	}
}
