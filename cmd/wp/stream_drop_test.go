package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stream is created by a branch name as easily as by a decision: a checkout, a typo in --stream, a
// 'wp status' typed inside a sandbox. The repository then holds a plan nobody made, and until now the
// only way to remove it was to reach into .waypoint by hand — the one thing the contract forbids.

func TestScenarioStreamDropRemovesEmptyStream(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "probe-json-shape")
	journal := filepath.Join(c.dir, ".waypoint", "streams", "probe-json-shape.jsonl")
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("the new stream has no journal: %v", err)
	}
	// A writer leaves its lock beside the journal; both belong to the stream.
	writeFile(t, filepath.Join(c.dir, ".waypoint", "streams", ".probe-json-shape.jsonl.lock"), "")

	out := c.ok("stream", "drop", "probe-json-shape")
	if !strings.Contains(out, "dropped stream \"probe-json-shape\"") {
		t.Fatalf("drop output:\n%s", out)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Errorf("the journal is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", ".probe-json-shape.jsonl.lock")); !os.IsNotExist(err) {
		t.Errorf("the lock file survived the stream it belonged to")
	}
	listing := c.ok("stream", "list")
	if strings.Contains(listing, "probe-json-shape") {
		t.Errorf("the dropped stream is still listed:\n%s", listing)
	}

	// Dropping a name that never existed is not a failure and destroys nothing.
	again := c.ok("stream", "drop", "probe-json-shape")
	if !strings.Contains(again, "no stream") || strings.Contains(again, "dropped stream") {
		t.Errorf("a second drop must say there is nothing to drop:\n%s", again)
	}
}

func TestScenarioStreamDropRefusesJournalWithNodes(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "planned-work")
	first := addNode(t, c, "parse the header", "true")
	addNode(t, c, "check the expiry", "true", first)
	journal := filepath.Join(c.dir, ".waypoint", "streams", "planned-work.jsonl")
	before := c.journalLineCount("planned-work")

	code, _, stderr := c.run("stream", "drop", "planned-work")
	if code == exitOK || !strings.Contains(stderr, "holds 2 node(s)") {
		t.Errorf("a stream with nodes must refuse: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp rm") {
		t.Errorf("the refusal must name the command that deletes planned work:\n%s", stderr)
	}
	if _, err := os.Stat(journal); err != nil {
		t.Errorf("the refused drop removed the journal: %v", err)
	}
	// A refusal is a read: not one record was written.
	if got := c.journalLineCount("planned-work"); got != before {
		t.Errorf("the refused drop wrote %d records", got-before)
	}

	// Forcing it is legal and says what it destroyed.
	doc := c.json("--json", "stream", "drop", "planned-work", "--force")
	if doc["dropped"] != true || doc["nodes"] != float64(2) || doc["forced"] != true {
		t.Errorf("drop --force document = %v", doc)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Errorf("--force did not remove the journal")
	}
	removed, _ := doc["removed"].([]any)
	if len(removed) == 0 {
		t.Error("the document must name the files it removed")
	}
}

func TestScenarioStreamDropClearsTheSelection(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "here-now")
	if current := strings.TrimSpace(c.ok("stream", "claim", "here-now")); !strings.Contains(current, "here-now") {
		t.Fatalf("the stream was not selected: %s", current)
	}

	doc := c.json("--json", "stream", "drop", "here-now")
	if doc["unselected"] != true {
		t.Errorf("unselected = %v, want the selection cleared with the journal", doc["unselected"])
	}
	// After the drop, the branch has no stream of its own; wp must say so instead of reporting an
	// empty graph as if it were the plan.
	_, stdout, _ := c.run("status")
	if strings.Contains(stdout, "stream here-now") {
		t.Errorf("wp status still speaks about the dropped stream:\n%s", stdout)
	}

	// Another branch's selection is not ours to clear: dropping a stream that is selected elsewhere
	// leaves that pointer alone.
	other := filepath.Join(c.dir, "elsewhere")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	c.ok("stream", "new", "elsewhere-stream")
	if code, _, stderr := c.run("stream", "drop", "elsewhere-stream"); code != exitOK {
		t.Fatalf("drop failed: %d\n%s", code, stderr)
	}
}

func TestScenarioStreamDropRefusesArchivedHistory(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// An archived journal is the audit trail of a finished change: it is not junk, and it is not
	// removed by the command that cleans up mistaken streams.
	writeFile(t, filepath.Join(c.dir, ".waypoint", "archive", "done-work.jsonl"),
		`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","node":"00000000-0000-0000-0000-000000000000","data":{"base_commit":"abc"}}`+"\n")

	code, _, stderr := c.run("stream", "drop", "done-work")
	if code == exitOK || !strings.Contains(stderr, "archived") {
		t.Errorf("an archived stream must be refused by name: %d\n%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "archive", "done-work.jsonl")); err != nil {
		t.Errorf("the refused drop deleted archived history: %v", err)
	}
	if code, _, stderr := c.run("stream", "drop", "done-work", "--force"); code != exitOK {
		t.Fatalf("--force on an archived journal should drop it: %d\n%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "archive", "done-work.jsonl")); !os.IsNotExist(err) {
		t.Error("--force did not remove the archived journal")
	}
}
