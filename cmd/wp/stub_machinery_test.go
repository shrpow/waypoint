package main

import (
	"os"
	"strings"
	"testing"
)

// The stub machinery belonged to the 0.3.x plan, where verbs were declared before they worked. Every
// command has had an implementation for two releases, so the field, the code and the help branch were
// three ways of telling a user that the interface contains something it does not - and a fingerprint
// axis (stub=-) that no build can ever change.

func TestNoStubMachineryLeft(t *testing.T) {
	for _, name := range []string{"main.go", "commands.go", "errors.go", "version.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		text := string(raw)
		if strings.Contains(text, "milestone string") {
			t.Errorf("%s still declares the milestone field", name)
		}
		if strings.Contains(text, "CodeNotImplemented") || strings.Contains(text, `"not_implemented"`) {
			t.Errorf("%s still carries the not_implemented error", name)
		}
		if strings.Contains(text, "stub=") {
			t.Errorf("%s still hashes a stub axis into the surface fingerprint", name)
		}
	}

	// Every registered verb is implemented: the dispatcher's guard cannot be reached by design.
	for name, cmd := range commands {
		if cmd.run == nil {
			t.Errorf("wp %s is declared without an implementation", name)
		}
	}

	// The reference cannot promise the code either.
	reference := docsText
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	if strings.Contains(reference, "not_implemented") {
		t.Error("'wp docs' still describes an error no command can return")
	}

	c := newGoProject(t)
	c.ok("init")
	// Help says nothing about milestones or stubs for a real command.
	out := c.ok("help", "status")
	if strings.Contains(out, "milestone") || strings.Contains(out, "Not implemented") {
		t.Errorf("wp help status advertises unimplemented state:\n%s", out)
	}
	listing := c.ok("--help")
	if strings.Contains(listing, "milestone M") {
		t.Errorf("the command table annotates a milestone:\n%s", listing)
	}
}
