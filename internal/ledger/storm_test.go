package ledger

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"uuid"
)

// TestJournalSurvivesReaderWriterStorm is the regression net for the stream locks: several
// writers append fat records (the shape of a stored invariant failure) while readers replay the
// journal again and again. Nothing may be lost, reordered, shrunk or reported as damage.
func TestJournalSurvivesReaderWriterStorm(t *testing.T) {
	const (
		writers   = 4
		readers   = 4
		perWriter = 25
		logSize   = 8 << 10
		reads     = 30
	)
	path := filepath.Join(t.TempDir(), "streams", "feat-storm.jsonl")
	total := writers * perWriter

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			l := New("feat-storm", path, NewJSONL(path))
			for i := 0; i < perWriter; i++ {
				if _, err := l.Record(KindCheckFailed, uuid.NewV7(), CheckFailed{
					Cmd:        fmt.Sprintf("go test ./internal/ledger -run TestJournalSurvivesReaderWriterStorm (w%d)", w),
					Attempt:    i + 1,
					DurationMS: int64(i),
					Log:        strings.Repeat("output line for writer\n", logSize/23),
				}); err != nil {
					t.Errorf("writer %d: %v", w, err)
					return
				}
			}
		}(w)
	}
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen := 0
			for i := 0; i < reads; i++ {
				events, err := New("feat-storm", path, NewJSONL(path)).ReplayAll()
				if err != nil {
					t.Errorf("a reader found the journal damaged: %v", err)
					return
				}
				if len(events) < seen {
					t.Errorf("the journal shrank from %d to %d records", seen, len(events))
					return
				}
				seen = len(events)
			}
		}()
	}
	wg.Wait()

	events, err := New("feat-storm", path, NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("replay after the storm: %v", err)
	}
	if len(events) != total {
		t.Fatalf("the journal holds %d records, want %d", len(events), total)
	}
	wantLog := strings.Repeat("output line for writer\n", logSize/23)
	numbers := make(map[int64]int, total)
	for _, e := range events {
		numbers[e.Seq]++
		payload, ok := e.Data.(*CheckFailed)
		if !ok {
			t.Fatalf("record %d decoded as %T", e.Seq, e.Data)
		}
		if payload.Log != wantLog {
			t.Errorf("record %d holds %d bytes of stored output, want the exact %d bytes",
				e.Seq, len(payload.Log), len(wantLog))
		}
	}
	for seq, count := range numbers {
		if count > 1 {
			t.Errorf("sequence number %d appears %d times", seq, count)
		}
	}
	for i := int64(1); i <= int64(total); i++ {
		if numbers[i] == 0 {
			t.Errorf("sequence number %d is missing", i)
		}
	}
}
