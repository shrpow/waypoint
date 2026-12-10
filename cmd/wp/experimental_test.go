package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Hiding a shape from the agent contract only helps if the tool still admits it exists. The line
// between "an agent must not build on this" and "a human cannot find this" is the help page, and this
// test is what keeps it that way.

func TestScenarioHelpMarksExperimental(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// wp fork: the whole verb is experimental.
	forkHelp := c.ok("help", "fork")
	if !strings.Contains(forkHelp, "Experimental (this command)") {
		t.Errorf("wp help fork must mark the command experimental:\n%s", forkHelp)
	}
	if !strings.Contains(forkHelp, "--invariant") {
		t.Errorf("the option list must show the option fork keeps:\n%s", forkHelp)
	}
	// '--limit' was a numeric cap on how many hypotheses may compete. It measured the wrong thing
	// and it is gone, so the help must not even know the word.
	if strings.Contains(forkHelp, "--limit") {
		t.Errorf("the retired --limit must not appear in the option list:\n%s", forkHelp)
	}
	if !strings.Contains(forkHelp, "not part of the agent contract") {
		t.Errorf("the warning must say what 'experimental' costs:\n%s", forkHelp)
	}

	// wp merge: an ordinary command with no experimental option left. '--force' confirmed three
	// different losses at once, so it is gone by name and the honest one -- 'wp merge --partial'
	// lands what is verified and keeps the stream open -- is an ordinary documented option.
	mergeHelp := c.ok("help", "merge")
	if strings.Contains(mergeHelp, "--force") {
		t.Errorf("the retired --force must not be advertised in the help:\n%s", mergeHelp)
	}
	if !strings.Contains(mergeHelp, "--partial") {
		t.Errorf("wp help merge must show --partial:\n%s", mergeHelp)
	}
	if !strings.Contains(mergeHelp, "--dry-run") || !strings.Contains(mergeHelp, "--yes") {
		t.Errorf("the documented options must stay unmarked:\n%s", mergeHelp)
	}
	code, _, stderr := c.run("--json", "merge", "--force")
	if code != exitUser || !strings.Contains(stderr, "flag provided but not defined: -force") {
		t.Errorf("--force must be an unknown option now: %d\n%s", code, stderr)
	}
	// The registry still answers the question the typo asked: which options merge does take.
	if !strings.Contains(stderr, "--partial") || !strings.Contains(stderr, "--yes") {
		t.Errorf("the unknown-flag hint must list the live options: %s", stderr)
	}

	// The command still works: 'experimental' is a statement about the contract, not a gate.
	node := addNode(t, c, "one way", "true")
	forked := strings.Fields(strings.SplitN(c.ok("fork", node, "the other way"), "\n", 2)[0])[0]
	if forked == "" || forked == node {
		t.Fatalf("wp fork did not create a sibling: %q", forked)
	}
	if listing := c.ok("status"); !strings.Contains(listing, "fork of") {
		t.Errorf("the graph still records the family:\n%s", listing)
	}

	// The contract an agent reads says nothing about either shape.
	raw, err := os.ReadFile(filepath.Join(c.dir, ".waypoint", "AGENTS.md"))
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	contract := string(raw)
	for _, forbidden := range []string{"wp fork", "wp merge --force", "--limit"} {
		if strings.Contains(contract, forbidden) {
			t.Errorf("the agent contract still advertises %q", forbidden)
		}
	}
	for _, kept := range []string{"wp merge --dry-run", "wp rm"} {
		if !strings.Contains(contract, kept) {
			t.Errorf("the contract lost the advice about %q", kept)
		}
	}
}
