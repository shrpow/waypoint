package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A stream that will never be merged still has to end somewhere. Before 'wp stream archive' the
// choices were a merge that refuses an unfinished graph, or deleting a journal by hand - the second
// being the exact act every other rule in wp forbids, and the thing that actually happened to the
// v0.3.0 and v0.4.0 streams of this repository.

func TestScenarioStreamArchivePutsAPlanAway(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gitOut(t, c, "checkout", "-qb", "plan-shelved")
	c.ok("stream", "new", "plan")
	done := addNode(t, c, "one proved step", "test -f done.txt")
	buildNode(t, c, done, "done.txt", "done\n")
	addNode(t, c, "a step nobody took", "test -f later.txt", done)

	// Without --yes the command refuses, and the refusal carries the counts the decision needs: this
	// is a plan being shelved, and the operator has to see how much of it never landed.
	code, _, stderr := c.run("--json", "stream", "archive", "plan")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("archiving needs an explicit decision: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "1 open") || !strings.Contains(stderr, "--yes") {
		t.Errorf("the refusal must state what is being shelved and the word that accepts it:\n%s", stderr)
	}
	if !strings.Contains(stderr, "wp merge --partial") {
		t.Errorf("the refusal must name the alternative that lands the work instead:\n%s", stderr)
	}

	// A dry run answers the same question and writes nothing.
	dry := c.json("--json", "stream", "archive", "plan", "--dry-run")
	if dry["dry_run"] != true || dry["nodes"] != float64(2) || dry["open"] != float64(1) {
		t.Fatalf("dry run = %v", dry)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "streams", "plan.jsonl")); err != nil {
		t.Errorf("--dry-run moved the journal: %v", err)
	}

	archived := c.json("--json", "stream", "archive", "plan", "--yes", "--reason", "the plan changed shape")
	if archived["archived"] != true {
		t.Fatalf("archive = %v", archived)
	}
	journal := filepath.Join(c.dir, dirName, "streams", "plan.jsonl")
	if _, err := os.Stat(journal); err == nil {
		t.Error("the live journal is still there after the archive")
	}
	body := string(mustRead(t, filepath.Join(c.dir, dirName, "archive", "plan.jsonl")))
	if !strings.Contains(body, `"type":"STREAM_ARCHIVED"`) {
		t.Errorf("the archive must hold the last record of the stream:\n%s", body)
	}
	if !strings.Contains(body, `"reason":"the plan changed shape"`) {
		t.Errorf("the reason belongs in the record, not only in the terminal:\n%s", body)
	}
	if !strings.Contains(body, `"type":"STREAM_UNBOUND"`) {
		t.Errorf("archiving must release the claim the stream wrote:\n%s", body)
	}
	if _, err := os.Stat(ledgerLockPath(t, c, "plan")); err == nil {
		t.Error("the lock of an archived journal was left beside the archive")
	}

	// The branch is free again: an unqualified command no longer answers for the shelved stream.
	here := c.json("--json", "status")
	if here["stream"] == "plan" {
		t.Errorf("the archived stream still answers for the branch: %v", here["stream"])
	}
	listing := c.ok("stream", "list")
	if !strings.Contains(listing, "plan") || !strings.Contains(strings.ToLower(listing), "archiv") {
		t.Errorf("wp stream list must show the archived stream:\n%s", listing)
	}

	// Archiving twice is a confusion, not a no-op, and an archived journal cannot be silently
	// treated as a live stream.
	if code, _, stderr := c.run("--json", "stream", "archive", "plan", "--yes"); code != exitUser ||
		!strings.Contains(stderr, string(CodeStreamExists)) {
		t.Errorf("an archived stream must refuse a second archive: %d\n%s", code, stderr)
	}
	// Reading an archived stream stays allowed - the archive is history, not deletion - but it must be
	// visibly the archive, so nobody plans into it by accident.
	doc := c.json("--json", "status", "-s", "plan")
	if doc["archived"] != true {
		t.Errorf("status of an archived stream = %v, want archived:true", doc["archived"])
	}
	if path, _ := doc["journal"].(string); !strings.Contains(path, "archive") {
		t.Errorf("journal = %q, want the archive path to be the one reported", path)
	}
}

func TestScenarioStreamArchiveInsuresBeforeDestroying(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gitOut(t, c, "checkout", "-qb", "plan-dirty")
	c.ok("stream", "new", "dirtyplan")
	node := addNode(t, c, "work in progress", "test -f work.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "work.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Uncommitted sandbox work is the loss this command must not take quietly, and the refusal names
	// the files it means.
	code, _, stderr := c.run("--json", "stream", "archive", "dirtyplan", "--yes")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("uncommitted work must refuse the archive: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "work.txt") || !strings.Contains(stderr, "--discard-work") {
		t.Errorf("the refusal must name the files and the way through: %s", stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "streams", "dirtyplan.jsonl")); err != nil {
		t.Errorf("a refused archive moved the journal: %v", err)
	}

	out := c.json("--json", "stream", "archive", "dirtyplan", "--yes", "--discard-work")
	saved, _ := out["saved"].([]any)
	if len(saved) != 1 {
		t.Fatalf("saved = %v, want the one node insured before it was destroyed", out["saved"])
	}
	entry, _ := saved[0].(map[string]any)
	ref, _ := entry["ref"].(string)
	if !strings.HasPrefix(ref, "refs/wp/survive/dirtyplan/") {
		t.Errorf("ref = %v, want a survival ref under the stream", entry["ref"])
	}
	if !refExists(t, c.dir, ref) {
		t.Errorf("the survival ref %s does not exist: the work was destroyed un insured", ref)
	}
	// The content is readable from the insurance ref, which is the whole point of writing it.
	if got := gitOut(t, c, "show", ref+":work.txt"); strings.TrimSpace(got) != "uncommitted" {
		t.Errorf("the insurance holds %q, want the uncommitted file", strings.TrimSpace(got))
	}
	if _, err := os.Stat(sandbox); err == nil {
		t.Error("the sandbox of an archived stream is still mounted")
	}
	// The insurance is written into the journal it travels with: a reader of the archive can see
	// that the work was saved, not only that the stream ended.
	body := archivedJournal(t, c, "dirtyplan")
	if n := archivedKinds(t, c, "dirtyplan")[ledger.KindWorkSaved]; n != 1 {
		t.Errorf("the archived journal holds %d WORK_SAVED, want the insurance record:\n%s", n, body)
	}
}

func TestScenarioStreamArchiveDoesNotInsureLandedWork(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gitOut(t, c, "checkout", "-qb", "plan-partial")
	c.ok("stream", "new", "partialplan")
	landed := addNode(t, c, "content that is already in the branch", "test -f a.txt")
	buildNode(t, c, landed, "a.txt", "landed\n")
	addNode(t, c, "a step nobody took", "test -f b.txt", landed)

	// A partial assembly leaves the verified content in the index: that work is in the branch, so
	// archiving the stream must not pin it a second time.
	c.ok("merge", "--partial", "--yes")
	out := c.json("--json", "stream", "archive", "partialplan", "--yes")
	if saved, _ := out["saved"].([]any); len(saved) != 0 {
		t.Errorf("saved = %v, want no insurance for work that already landed", out["saved"])
	}
	// The branch of a merged node is already gone. Removal must be silent about that: a warning for
	// every resource that was cleaned earlier teaches the reader to ignore warnings.
	if warn, _ := out["warnings"].([]any); len(warn) != 0 {
		t.Errorf("warnings = %v, want a clean archive after a partial merge", out["warnings"])
	}
	if out["landed_uninsured"] != float64(1) {
		t.Errorf("landed_uninsured = %v, want the report to say what it skipped and why",
			out["landed_uninsured"])
	}
	body := archivedJournal(t, c, "partialplan")
	if n := archivedKinds(t, c, "partialplan")[ledger.KindWorkSaved]; n != 0 {
		t.Errorf("the archive holds %d WORK_SAVED for landed work, want none:\n%s", n, body)
	}
}

// ledgerLockPath is the lock file of a live journal.
func ledgerLockPath(t *testing.T, c *harness, feature string) string {
	t.Helper()
	return filepath.Join(c.dir, dirName, "streams", feature+".jsonl.lock")
}
