package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"uuid"
)

// A merged stream's journal is the changelog of the change: it is the one artefact that survives in
// the repository after the sandboxes are gone. When the GRAPH_MERGED record carries only a tree, the
// question "what did this stream actually apply" needs git archaeology; three numbers in the record
// answer it where the decision was made.

func TestGraphMergedCarriesStat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "feat-stat.jsonl")
	l := New("feat-stat", path, NewJSONL(path))
	if _, err := l.Record(KindStreamCreated, uuid.Nil(),
		StreamCreated{Feature: "feat-stat", BaseCommit: "abc123"}); err != nil {
		t.Fatalf("stream: %v", err)
	}

	want := GraphMerged{
		Branch: "main", Tree: "1205f6c1e185", Nodes: []uuid.UUID{idA, idB},
		Files: 14, Additions: 1758, Deletions: 185,
	}
	if _, err := l.Record(KindGraphMerged, uuid.Nil(), want); err != nil {
		t.Fatalf("merge: %v", err)
	}

	events, err := l.ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	var got *GraphMerged
	for _, e := range events {
		if m, ok := e.Data.(*GraphMerged); ok {
			got = m
		}
	}
	if got == nil {
		t.Fatal("the GRAPH_MERGED record did not come back")
	}
	if got.Files != want.Files || got.Additions != want.Additions || got.Deletions != want.Deletions {
		t.Errorf("stat = %d/%d/%d, want %d/%d/%d",
			got.Files, got.Additions, got.Deletions, want.Files, want.Additions, want.Deletions)
	}
	if got.Tree != want.Tree || got.Branch != want.Branch || len(got.Nodes) != 2 {
		t.Errorf("the record lost its other fields: %+v", got)
	}

	// The numbers are written in the same words the report prints, so a reader of the raw journal
	// and a reader of 'wp merge --stat' see one vocabulary.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	for _, needle := range []string{`"files":14`, `"additions":1758`, `"deletions":185`} {
		if !strings.Contains(string(raw), needle) {
			t.Errorf("the journal line must carry %s:\n%s", needle, raw)
		}
	}

	// A partial assembly measures what it applied at that moment; the record after it replaces the
	// measurement, because the branch state is what a reader asks about.
	if _, err := l.Record(KindGraphMerged, uuid.Nil(),
		GraphMerged{Branch: "main", Tree: "9999aaaa", Nodes: []uuid.UUID{idC},
			Partial: true, Files: 3, Additions: 40, Deletions: 2}); err != nil {
		t.Fatalf("partial: %v", err)
	}
	events, err = l.ReplayAll()
	if err != nil {
		t.Fatalf("replay after partial: %v", err)
	}
	last := events[len(events)-1].Data.(*GraphMerged)
	if !last.Partial || last.Files != 3 || last.Additions != 40 {
		t.Errorf("the partial record lost its own measurement: %+v", last)
	}
}

func TestGraphMergedWithoutStatIsStillReadable(t *testing.T) {
	// Journals written before the fields existed must not become corrupt: the absence of a number is
	// the absence of a measurement, not a zero-sized change.
	line := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"GRAPH_MERGED","node":"` +
		uuid.Nil().String() + `","data":{"branch":"main","tree":"deadbeef"}}`
	path := journalWith(t, line)
	l := New("feat-old", path, NewJSONL(path))
	events, err := l.ReplayAll()
	if err != nil {
		t.Fatalf("an old record must still read: %v", err)
	}
	m := events[0].Data.(*GraphMerged)
	if m.Tree != "deadbeef" || m.Files != 0 || !strings.Contains(readOrFail(t, path), "deadbeef") {
		t.Errorf("record = %+v", m)
	}
}
