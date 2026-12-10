package main

import (
	"strings"
	"testing"
)

// A wrong flag is a question, and the registry is the answer. For a command that takes nothing of its
// own, the answer has to be a sentence: "wp status takes: " with nothing after the colon reads like a
// truncation and tells the reader the tool does not know its own interface.

func TestUnknownFlagHintWithoutOptions(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	code, _, stderr := c.run("status", "--oneline")
	if code == exitOK {
		t.Fatal("an unknown option must still be refused")
	}
	line := ""
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "hint:") {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatalf("the refusal carries no hint:\n%s", stderr)
	}
	if strings.HasSuffix(line, ":") || strings.HasSuffix(line, ": ") {
		t.Errorf("the hint ends in an empty list:\n%s", line)
	}
	if !strings.Contains(line, "no options") || !strings.Contains(line, "--json") {
		t.Errorf("a command without options must say so and name the globals:\n%s", line)
	}

	// A command with options keeps the list, in the registry's order.
	if code, _, stderr := c.run("merge", "--tomorrow"); code == exitOK ||
		!strings.Contains(stderr, "--dry-run") || !strings.Contains(stderr, "--partial") {
		t.Errorf("a command with options must still list them:\n%s", stderr)
	}

	// The renderer is a single function, so no second site can regress into a trailing colon.
	if got := unknownFlagHint(commands["status"]); got != "wp status takes no options besides --json, --stream and --help" {
		t.Errorf("hint for a command without options = %q", got)
	}
	if got := unknownFlagHint(commands["logs"]); !strings.HasPrefix(got, "wp logs takes: ") ||
		strings.HasSuffix(got, ": ") {
		t.Errorf("hint for a command with options = %q", got)
	}
}
