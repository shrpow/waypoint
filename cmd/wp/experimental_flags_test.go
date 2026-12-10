package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 'experimental' exists for whole commands - wp fork is the one shape a release has not agreed to
// keep. A per-option variant of the same marker would let a flag be documented, advertised as
// negotiable and absent from the contract at once, and since the 0.5.0 cuts nothing declared it: the
// renderer kept a branch for a case that cannot happen, which is how a help page starts describing an
// interface that no command has.

func TestExperimentalFlagsAreGone(t *testing.T) {
	for _, name := range []string{"main.go", "commands.go", "args.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(raw), "experimentalFlags") {
			t.Errorf("%s still carries the per-option experimental marker", name)
		}
	}
	for name, cmd := range commands {
		if cmd.experimental && name == "fork" {
			continue
		}
		if cmd.experimental {
			t.Logf("wp %s is marked experimental", name)
		}
	}

	c := newGoProject(t)
	c.ok("init")

	// The command-level marker survives untouched: the contract still owes an agent the warning.
	forkHelp := c.ok("help", "fork")
	if !strings.Contains(forkHelp, "Experimental (this command)") {
		t.Errorf("wp help fork must still mark the command experimental:\n%s", forkHelp)
	}
	if strings.Contains(forkHelp, "Experimental (--") {
		t.Errorf("the help invented a per-option marker:\n%s", forkHelp)
	}
	// A normal command's help names no experiment at all.
	statusHelp := c.ok("help", "status")
	if strings.Contains(statusHelp, "Experimental") {
		t.Errorf("wp help status advertises experiment on a normal verb:\n%s", statusHelp)
	}
	// And the contract still keeps the experimental verb out of it.
	contract := string(mustRead(t, filepath.Join(c.dir, dirName, "AGENTS.md")))
	if strings.Contains(contract, "wp fork") {
		t.Error("the agent contract advertises the experimental wp fork")
	}
}
