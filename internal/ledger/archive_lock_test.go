package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"uuid"
)

// TestArchiveRemovesTheLockFile keeps .waypoint/ tidy: archiving a finished stream must take
// its advisory lock with it, otherwise every merged feature leaves a stray dot file behind.
func TestArchiveRemovesTheLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "streams", "feat-done.jsonl")
	l := New("feat-done", path, NewJSONL(path))

	if _, err := l.Record(KindStreamCreated, uuid.Nil(), StreamCreated{Feature: "feat-done"}); err != nil {
		t.Fatalf("record: %v", err)
	}
	streamLock := filepath.Join(dir, "streams", ".feat-done.jsonl.lock")
	if _, err := os.Stat(streamLock); err != nil {
		t.Fatalf("recording should have created the lock file: %v", err)
	}

	archive := filepath.Join(dir, "archive")
	dest, err := l.Archive(archive)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("the journal did not reach the archive: %v", err)
	}
	if _, err := os.Stat(streamLock); !os.IsNotExist(err) {
		t.Errorf("the stream lock survived archiving at %s", streamLock)
	}
	if _, err := os.Stat(filepath.Join(archive, ".feat-done.jsonl.lock")); !os.IsNotExist(err) {
		t.Error("an archive-side lock file was left behind")
	}
	// The archived journal still replays, and a fresh writer recreates a lock when needed.
	events, err := New("feat-done", dest, NewJSONL(dest)).ReplayAll()
	if err != nil || len(events) != 1 {
		t.Fatalf("the archived journal does not replay: %d records, %v", len(events), err)
	}
	next := filepath.Join(dir, "streams", "feat-again.jsonl")
	if _, err := New("feat-again", next, NewJSONL(next)).Record(KindStreamCreated,
		uuid.Nil(), StreamCreated{Feature: "feat-again"}); err != nil {
		t.Fatalf("a new stream after archiving: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "streams", ".feat-again.jsonl.lock")); err != nil {
		t.Errorf("the lock of a new stream was not created: %v", err)
	}
}
