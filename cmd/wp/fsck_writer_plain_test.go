package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A report about someone's change of work should not turn into a tutorial on building the tool.
// "this build is X, the journal was written by Y" is the whole fact; what to do about it is the
// reader's own craft, and spelling out wp's build recipe in every warning is internal kitchen
// dressed as advice.

func TestWriterWarningHasNoBuildRecipe(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "one step", "test -f a.txt")

	journal := filepath.Join(c.dir, dirName, "streams", "main.jsonl")
	body := strings.Replace(string(mustRead(t, journal)),
		`"wp":"`+ledger.BuildVersion+`"`, `"wp":"0.3.1"`, 1)
	if !strings.Contains(body, `"wp":"0.3.1"`) {
		t.Fatalf("the fixture did not forge an author: %s", body)
	}
	if err := os.WriteFile(journal, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	code, stdout, stderr := c.run("fsck")
	if code != exitOK {
		t.Fatalf("provenance must not fail the audit, exit %d\n%s", code, stderr)
	}
	report := stdout + stderr
	if !strings.Contains(report, "written by wp 0.3.1") ||
		!strings.Contains(report, "this build is "+ledger.BuildVersion) {
		t.Fatalf("the warning must name both versions:\n%s", report)
	}

	// No build recipe, no path into the tool's own source.
	for _, kitchen := range []string{"go install", "./cmd/wp", "make ", "go build"} {
		if strings.Contains(report, kitchen) {
			t.Errorf("the warning tells the reader how to build wp (%q):\n%s", kitchen, report)
		}
	}
	doc := c.json("--json", "fsck")
	if _, present := doc["writer_remedy"]; present {
		t.Error("--json still carries writer_remedy")
	}
	raw, err := os.ReadFile("fsck.go")
	if err != nil {
		t.Fatalf("read the audit: %v", err)
	}
	if strings.Contains(string(raw), "go install") {
		t.Error("the audit source still prints a build recipe")
	}
}
