package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A warning that stops at "something is different" pushes the reader into a manual. The provenance
// warning has one job beyond naming the mismatch: to say what to type.

func TestScenarioFsckWriterWarningNamesVersions(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "one step", "test -f a.txt")

	journal := filepath.Join(c.dir, dirName, "streams", "main.jsonl")
	body := strings.Replace(string(mustRead(t, journal)), `"wp":"`+ledger.BuildVersion+`"`, `"wp":"0.3.1"`, 1)
	if !strings.Contains(body, `"wp":"0.3.1"`) {
		t.Fatalf("the fixture did not forge an author: %s", body)
	}
	if err := os.WriteFile(journal, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	code, stdout, stderr := c.run("fsck")
	if code != exitOK {
		t.Fatalf("provenance must not fail the audit, exit %d\n%s\n%s", code, stdout, stderr)
	}
	report := stdout + stderr
	if !strings.Contains(report, "written by wp 0.3.1") {
		t.Fatalf("the warning must name the author:\n%s", report)
	}
	// The warning names both versions and stops there.
	if !strings.Contains(report, "this build is "+ledger.BuildVersion) {
		t.Errorf("the warning must name the running build:\n%s", report)
	}

	// And in the document, where an agent reads it.
	doc := c.json("--json", "fsck")
	if _, present := doc["writer_remedy"]; present {
		t.Error("the document still carries a remedy field with a build recipe")
	}
	if notes, _ := doc["writer_notes"].([]any); len(notes) == 0 {
		t.Error("writer_notes is empty while the report warns")
	}
	// Provenance is never offered as something to fix.
	if fixed := c.json("--json", "fsck", "--fix"); fixed["fixable"] != false && fixed["fixable"] != nil {
		if count, ok := fixed["fixable"].(float64); ok && count > 0 {
			t.Errorf("--fix must not offer to repair authorship: %v", fixed["fixable"])
		}
	}
}
