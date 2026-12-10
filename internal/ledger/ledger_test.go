package ledger

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"
)

func openLedger(t *testing.T, name string) *Ledger {
	t.Helper()
	path := filepath.Join(t.TempDir(), "streams", name+".jsonl")
	return New(name, path, NewJSONL(path))
}

func addRecord(t *testing.T, l *Ledger, id uuid.UUID, intent string) Event {
	t.Helper()
	e, err := l.Record(KindNodeAdded, id, NodeAdded{Intent: intent, Invariant: "go test ./x -run Test" + intent})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	return e
}

func TestRecordNumbersAndReplaysAcrossInstances(t *testing.T) {
	l := openLedger(t, "feat-a")

	ok, err := l.Exists()
	if err != nil {
		t.Fatalf("exists: %v", err)
	}
	if ok {
		t.Fatal("a fresh ledger must not exist on disk yet")
	}

	first := addRecord(t, l, idA, "Alpha")
	second := addRecord(t, l, idB, "Beta")
	if first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("sequence numbers = %d, %d, want 1, 2", first.Seq, second.Seq)
	}
	if !second.TS.After(first.TS.Truncate(0)) && second.TS != first.TS {
		t.Errorf("timestamps must not go backwards: %v then %v", first.TS, second.TS)
	}
	if second.TS.Location() != time.UTC {
		t.Errorf("timestamp is not UTC: %v", second.TS)
	}

	// A new process reads what the previous one wrote.
	reopened := New(l.Feature(), l.Path(), NewJSONL(l.Path()))
	events, err := reopened.ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("replayed %d records, want 2", len(events))
	}
	if events[0].Short() != Short(idA) || events[1].Short() != Short(idB) {
		t.Errorf("replayed the wrong ids: %s %s", events[0].Short(), events[1].Short())
	}
	third, err := reopened.Record(KindNodeAdded, idC, NodeAdded{Intent: "Gamma", Invariant: "true"})
	if err != nil {
		t.Fatalf("record after replay: %v", err)
	}
	if third.Seq != 3 {
		t.Errorf("seq = %d, want 3: numbering must continue the file, not the process", third.Seq)
	}
}

func TestReplayAllReturnsACopy(t *testing.T) {
	l := openLedger(t, "feat-b")
	addRecord(t, l, idA, "Alpha")

	events, err := l.ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	events[0].Kind = Kind("CLOBBERED")
	events[0].Data = nil

	again, err := l.ReplayAll()
	if err != nil {
		t.Fatalf("replay again: %v", err)
	}
	if again[0].Kind != KindNodeAdded || again[0].Data == nil {
		t.Error("ReplayAll must hand out a copy the caller cannot use to corrupt the ledger")
	}
}

func TestRecordValidatesPayload(t *testing.T) {
	l := openLedger(t, "feat-c")
	if _, err := l.Record(KindNodeAdded, idA, CheckPassed{Cmd: "true"}); err == nil {
		t.Error("a mismatched payload must be refused")
	}
	if _, err := l.Record(KindNodeAdded, idA, nil); err == nil {
		t.Error("a record without a payload must be refused")
	}
	if _, err := l.Record(Kind("NOPE"), idA, NodeAdded{}); err == nil {
		t.Error("an unknown kind must be refused")
	}
	if _, err := l.Record(KindNodeAdded, idA, &NodeAdded{Intent: "pointer payload"}); err != nil {
		t.Errorf("a pointer payload should be accepted: %v", err)
	}
	if count, err := l.Count(); err != nil || count != 1 {
		t.Errorf("only the valid record should be stored, count = %d err = %v", count, err)
	}
}

func TestReplayAllReportsCorruptJournal(t *testing.T) {
	l := openLedger(t, "feat-d")
	addRecord(t, l, idA, "Alpha")

	f, err := os.OpenFile(l.Path(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := f.WriteString("{ this is not json }\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.Close()

	// The ledger of the writing process keeps its cache; a fresh read must see
	// the damage.
	reader := New(l.Feature(), l.Path(), NewJSONL(l.Path()))
	_, err = reader.ReplayAll()
	if err == nil {
		t.Fatal("a damaged journal must be an error, not a silent skip")
	}
	if !IsCorrupt(err) {
		t.Fatalf("error %v is not a CorruptError", err)
	}
	var ce *CorruptError
	if !errors.As(err, &ce) || ce.Line != 2 {
		t.Errorf("error should name line 2: %v", err)
	}
}

func TestArchiveMovesTheJournal(t *testing.T) {
	l := openLedger(t, "feat-e")
	addRecord(t, l, idA, "Alpha")
	archive := filepath.Join(filepath.Dir(l.Path()), "..", "archive")

	dest, err := l.Archive(archive)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if filepath.Base(dest) != "feat-e.jsonl" {
		t.Errorf("archived to %q, want the stream name kept", dest)
	}
	if _, err := os.Stat(l.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Error("the stream file must be gone after archiving")
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("archive file missing: %v", err)
	}
	// The same feature name must not be archived over an older run.
	reopened := New(l.Feature(), l.Path(), NewJSONL(l.Path()))
	addRecord(t, reopened, idB, "Beta again")
	if _, err := reopened.Archive(archive); err == nil {
		t.Error("archiving over an existing file must be refused")
	}
}

func TestKindsAreStableNames(t *testing.T) {
	// These strings are the on-disk format: renaming one breaks every journal.
	want := []Kind{
		"ATTEMPTS_RESET", "CHECK_FAILED", "CHECK_PASSED", "CHECK_RAN", "GRAPH_MERGED",
		"MERGE_ABORTED", "MERGE_STARTED", "NODE_ABORTED",
		"NODE_ADDED", "NODE_APPROVED", "NODE_COMMITTED", "NODE_DISCARDED", "NODE_EDITED",
		"NODE_FORKED", "NODE_RELINKED", "NODE_REMOVED", "NODE_REPLAYED", "NODE_STALE",
		"NODE_STARTED", "STREAM_ARCHIVED", "STREAM_BOUND", "STREAM_CREATED", "STREAM_UNBOUND",
		"WORKTREE_REMOVED",
		"WORK_SAVED",
	}
	got := Kinds()
	if len(got) != len(want) {
		t.Fatalf("got %d kinds, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("kind %d = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestJournalFileIsOneObjectPerLine(t *testing.T) {
	l := openLedger(t, "feat-f")
	addRecord(t, l, idA, "Alpha")
	addRecord(t, l, idB, "Beta")

	raw, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("journal has %d lines, want 2:\n%s", len(lines), raw)
	}
	for i, line := range lines {
		var generic map[string]any
		if err := json.Unmarshal([]byte(line), &generic); err != nil {
			t.Fatalf("line %d is not a JSON object: %v", i+1, err)
		}
		for _, key := range []string{"v", "seq", "ts", "type", "data"} {
			if _, ok := generic[key]; !ok {
				t.Errorf("line %d has no %q field", i+1, key)
			}
		}
	}
}

func TestRecordNormalisesPayloadShape(t *testing.T) {
	l := openLedger(t, "feat-g")
	// Callers pass structs by value; readers must always get one shape back, or the
	// projection would have to handle both.
	if _, err := l.Record(KindNodeAdded, idA, NodeAdded{Intent: "Alpha", Invariant: "true"}); err != nil {
		t.Fatalf("value payload: %v", err)
	}
	if _, err := l.Record(KindNodeAdded, idB, &NodeAdded{Intent: "Beta", Invariant: "true"}); err != nil {
		t.Fatalf("pointer payload: %v", err)
	}
	events, err := New(l.Feature(), l.Path(), NewJSONL(l.Path())).ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	for i, e := range events {
		if _, ok := e.Data.(*NodeAdded); !ok {
			t.Errorf("record %d decoded as %T, want *NodeAdded", i+1, e.Data)
		}
	}
}
