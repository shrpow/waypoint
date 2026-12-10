package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

// TestLoadWaitsForTheWriter pins the read protocol of a journal. A record is written with one
// append, but the operating system may still let a concurrent reader observe it half-written;
// such a line parses as corruption and the CLI would report a damaged journal that is fine.
// Reading under a shared lock is what makes "the journal is corrupt" mean "it is corrupt".
func TestLoadWaitsForTheWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "streams", "feat-read.jsonl")
	st := NewJSONL(path)

	first := Event{Seq: 1, TS: now(), Kind: KindNodeAdded, Node: idA,
		Data: NodeAdded{Intent: "first", Invariant: "true"}}
	if err := st.Append(first); err != nil {
		t.Fatalf("append: %v", err)
	}

	release, err := st.Exclusive()
	if err != nil {
		t.Fatalf("exclusive: %v", err)
	}

	loaded := make(chan int, 1)
	failed := make(chan error, 1)
	go func() {
		events, err := st.Load()
		if err != nil {
			failed <- err
			return
		}
		loaded <- len(events)
	}()

	select {
	case err := <-failed:
		t.Fatalf("Load failed while a writer holds the lock: %v", err)
	case count := <-loaded:
		t.Errorf("Load returned %d records while a writer held the stream lock: readers must wait "+
			"for the append to finish, otherwise they can observe a half-written record", count)
	case <-time.After(200 * time.Millisecond):
		// expected: the reader is blocked until the writer is done
	}

	second := Event{Seq: 2, TS: now(), Kind: KindNodeAdded, Node: idB,
		Data: NodeAdded{Intent: "written inside the lock", Invariant: "true"}}
	if err := st.AppendLocked(second); err != nil {
		t.Fatalf("append locked: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}

	select {
	case err := <-failed:
		t.Fatalf("Load failed after the writer released the lock: %v", err)
	case count := <-loaded:
		if count != 2 {
			t.Errorf("Load returned %d records, want 2: the writer's record must be visible once released", count)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Load never resumed after the writer released the lock")
	}

	events, err := New("feat-read", path, st).ReplayAll()
	if err != nil || len(events) != 2 {
		t.Fatalf("the journal does not hold both records: %d, %v", len(events), err)
	}
}
