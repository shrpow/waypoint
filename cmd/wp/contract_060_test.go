package main

import (
	"strings"
	"testing"
)

// The contract is the text an agent obeys without asking. 0.6.0 changed three things an agent meets
// on its own - a verify that refuses a moved base, a blocked section that aggregates, and a mask
// grammar with two different wildcards - so the one screen has to carry them or the release changed
// the tool and left the worker with the old rules.

func TestAgentsContractCovers060(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	contract := string(mustRead(t, srcJoin(c.dir, dirName, "AGENTS.md")))

	for _, want := range []string{
		"wp verify <id> --dry-run",              // the proof that does not move state
		"wp replay <id>",                        // the answer to a refused verify
		"blocked: N node(s) waiting on parents", // the aggregated row, in the words it prints
		"`\"pkg/**\"`", "full list in `--json`", // mask grammar and where the detail lives
		"no files of its own",                     // the empty-delta fact
		"wp stream archive <feature> --yes",       // the way to close a stream without deleting it
		"Never run full test suites",              // the invariant bound, still in its approved words
		"only on leaf or final integration nodes", // the gate rule
		"Never edit `.waypoint/streams/*.jsonl`",  // the prohibition that motivated --touches
	} {
		if !strings.Contains(contract, want) {
			t.Errorf("the contract does not teach %q", want)
		}
	}

	// The cut vocabulary stays out of the contract: no agent should be told to type it.
	for _, gone := range []string{"wp check", "wp stream use", ".waypoint/active", "wp merge --force",
		"wp status --oneline", "not_implemented", "milestone"} {
		if strings.Contains(contract, gone) {
			t.Errorf("the contract still advertises the removed %q", gone)
		}
	}
}
