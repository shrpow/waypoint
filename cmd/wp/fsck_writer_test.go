package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A journal is written across releases, and a record means what its author's code meant. This
// repository lived the confusion: the released 0.3.1 binary appended 0.3.1 stale semantics into the
// journal of a stream planned for 0.4.0, and nothing in the file said who had done it.

func TestScenarioFsckReportsJournalWriter(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// A few real records, so there is a handover to forge into.
	root := addNode(t, c, "one step", "test -f a.txt")
	buildNode(t, c, root, "a.txt", "written\n")

	// The journal this build wrote needs no explanation: author and binary agree.
	first := c.ok("fsck")
	if strings.Contains(first, "written by wp") {
		t.Errorf("a journal written by this build must not be reported: %s", first)
	}
	doc := c.json("--json", "fsck")
	if rows, ok := doc["streams"].([]any); ok && len(rows) > 0 {
		stream, _ := rows[0].(map[string]any)
		writers, _ := stream["writers"].([]any)
		if len(writers) == 0 {
			t.Fatalf("the document must name who wrote the journal: %v", stream)
		}
		span, _ := writers[0].(map[string]any)
		if span["wp"] != ledger.BuildVersion {
			t.Errorf("writer = %v, want the running build %q", span["wp"], ledger.BuildVersion)
		}
	}

	// Another build appended records: the audit says how many, who, and where the handover happened.
	journal := filepath.Join(c.dir, dirName, "streams", "main.jsonl")
	body := string(mustRead(t, journal))
	stamp := `"wp":"` + ledger.BuildVersion + `"`
	// Only the last two records are forged, so the journal shows a handover rather than a different
	// author throughout: the two facts a reader needs are who disagreed, and at which sequence the
	// writing changed hands.
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("the fixture needs at least three records to forge a handover, got %d", len(lines))
	}
	for i := len(lines) - 2; i < len(lines); i++ {
		lines[i] = strings.Replace(lines[i], stamp, `"wp":"0.3.1"`, 1)
	}
	body = strings.Join(lines, "\n") + "\n"
	if !strings.Contains(body, `"wp":"0.3.1"`) {
		t.Fatalf("the fixture did not forge another author: %s", body)
	}
	if err := os.WriteFile(journal, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Provenance is reported as a warning: the audit tells the reader, and the exit code stays about
	// damage. A journal that survived a release bump is the normal case, not an alarm.
	code, report, warn := c.run("fsck")
	if code != exitOK {
		t.Fatalf("a writer disagreement must not fail the audit, exit %d\n%s\n%s", code, report, warn)
	}
	report = report + warn
	if !strings.Contains(report, "written by wp 0.3.1") || !strings.Contains(report, ledger.BuildVersion) {
		t.Errorf("the finding must name both the author and the running build:\n%s", report)
	}
	if !strings.Contains(report, "changed writer at seq") {
		t.Errorf("the audit must say where the journal changed hands:\n%s", report)
	}

	// It is history, not damage: --fix must not rewrite a record to make the complaint disappear.
	code, fixedOut, _ := c.run("--json", "fsck", "--fix")
	if code != exitOK {
		t.Fatalf("--fix must not fail over provenance, exit %d\n%s", code, fixedOut)
	}
	if strings.Contains(fixedOut, `"writer_notes":null`) {
		t.Errorf("the document must carry the provenance notes: %s", fixedOut)
	}
	if strings.Contains(fixedOut, `"fixable": true`) || strings.Contains(fixedOut, `"fixable":true`) {
		t.Errorf("a writer disagreement is not something to fix: %s", fixedOut)
	}
	if string(mustRead(t, journal)) != body {
		t.Error("'wp fsck --fix' rewrote the authors of a journal")
	}
}

func TestScenarioFsckAcceptsAnUnattributedJournal(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	legacy := filepath.Join(c.dir, dirName, "streams", "legacy.jsonl")
	line := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","node":"` +
		`00000000-0000-0000-0000-000000000000","data":{"feature":"legacy","branch":"main"}}` + "\n"
	if err := os.WriteFile(legacy, []byte(line), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// A journal from before the field existed is not a problem, and calling it one would make every
	// upgrade look like corruption. The audit may say the author is unknown; it must not complain.
	_, report, _ := c.run("fsck", "legacy")
	if strings.Contains(report, "written by wp") {
		t.Errorf("an unattributed journal has no author to report:\n%s", report)
	}
	if strings.Contains(report, "unknown record field") {
		t.Errorf("the writer key must be part of the accepted envelope:\n%s", report)
	}
}
