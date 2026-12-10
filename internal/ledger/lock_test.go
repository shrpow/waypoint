package ledger

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"uuid"
)

// TestConcurrentAppendsAreSerialised is the invariant of the stream lock. Each writer gets its
// own Ledger, so the per-instance mutex cannot help: only the advisory file lock keeps the
// readers of the journal end and the appends in one critical section.
func TestConcurrentAppendsAreSerialised(t *testing.T) {
	const (
		writers   = 8
		perWriter = 25
	)
	path := filepath.Join(t.TempDir(), "streams", "feat-lock.jsonl")

	ledgers := make([]*Ledger, writers)
	for i := range ledgers {
		ledgers[i] = New("feat-lock", path, NewJSONL(path))
	}

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if _, err := ledgers[w].Record(KindNodeAdded, uuid.NewV7(), NodeAdded{
					Intent:    fmt.Sprintf("writer %d record %d", w, i),
					Invariant: "go test ./internal/ledger -run TestConcurrentAppendsAreSerialised",
				}); err != nil {
					t.Errorf("writer %d: record: %v", w, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	events, err := New("feat-lock", path, NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("replay after concurrent writes: %v", err)
	}
	total := writers * perWriter
	if len(events) != total {
		t.Fatalf("the journal holds %d records, want %d: writes were lost or torn", len(events), total)
	}

	seen := make(map[int64]int, total)
	for _, e := range events {
		seen[e.Seq]++
	}
	for seq, count := range seen {
		if count > 1 {
			t.Errorf("sequence number %d was minted %d times: appends were not serialised", seq, count)
		}
	}
	for i := int64(1); i <= int64(total); i++ {
		if seen[i] == 0 {
			t.Errorf("sequence number %d is missing: numbering must stay gapless under contention", i)
		}
	}
	for i, e := range events {
		payload, ok := e.Data.(*NodeAdded)
		if !ok {
			t.Fatalf("record %d decoded as %T, want *NodeAdded", i+1, e.Data)
		}
		if payload.Intent == "" {
			t.Errorf("record %d lost its intent: the line was torn", i+1)
		}
	}
}

func TestLastSeqReadsWithoutLoadingTheJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "streams", "feat-seq.jsonl")
	s := NewJSONL(path)

	if last, err := s.LastSeq(); err != nil || last != 0 {
		t.Errorf("LastSeq of a missing file = %d, %v, want 0", last, err)
	}
	for i := int64(1); i <= 3; i++ {
		if err := s.Append(Event{Seq: i, TS: now(), Kind: KindNodeAdded, Node: idA,
			Data: NodeAdded{Intent: fmt.Sprintf("n%d", i), Invariant: "true"}}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if last, err := s.LastSeq(); err != nil || last != 3 {
		t.Errorf("LastSeq = %d, %v, want 3", last, err)
	}
}

func TestExclusiveSerialisesReadersAndWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "streams", "feat-x.jsonl")
	s := NewJSONL(path)

	release, err := s.Exclusive()
	if err != nil {
		t.Fatalf("exclusive: %v", err)
	}
	if err := s.AppendLocked(Event{Seq: 1, TS: now(), Kind: KindNodeAdded, Node: idA,
		Data: NodeAdded{Intent: "inside the lock", Invariant: "true"}}); err != nil {
		t.Fatalf("append locked: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	events, err := s.Load()
	if err != nil || len(events) != 1 {
		t.Fatalf("the locked write did not land: %d records, %v", len(events), err)
	}
	// Locking twice in a row must not deadlock or corrupt the file.
	second, err := s.Exclusive()
	if err != nil {
		t.Fatalf("re-lock: %v", err)
	}
	_ = second()
}
