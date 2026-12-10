package ledger

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONLMissingFileIsEmpty(t *testing.T) {
	s := NewJSONL(filepath.Join(t.TempDir(), "nope", "stream.jsonl"))
	ok, err := s.Exists()
	if err != nil {
		t.Fatalf("exists: %v", err)
	}
	if ok {
		t.Error("Exists() = true for a file that is not there")
	}
	events, err := s.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("load returned %d events, want none", len(events))
	}
}

func TestJSONLAppendCreatesParentsAndSingleWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deep", "nested", "stream.jsonl")
	s := NewJSONL(path)
	for i, id := range []string{"Alpha", "Beta", "Gamma"} {
		if err := s.Append(Event{Seq: int64(i + 1), TS: now(), Kind: KindNodeAdded,
			Node: idA, Data: NodeAdded{Intent: id, Invariant: "true"}}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	events, err := s.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("loaded %d records, want 3", len(events))
	}
	if _, ok := events[2].Data.(*NodeAdded); !ok {
		t.Errorf("decoded payload is %T", events[2].Data)
	}
}

func TestJSONLLoadToleratesBlankLinesAndCRLF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stream.jsonl")
	rec, err := jsonLine(Event{Seq: 1, TS: now(), Kind: KindNodeAdded, Node: idA,
		Data: NodeAdded{Intent: "Alpha", Invariant: "true"}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	content := "\r\n" + rec + "\r\n\n" + rec + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	events, err := NewJSONL(path).Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("loaded %d records, want 2 (blank lines must be skipped)", len(events))
	}
}

func TestJSONLRejectsOversizedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stream.jsonl")
	huge := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"CHECK_FAILED","node":"` +
		idA.String() + `","data":{"cmd":"x","attempt":1,"log":"` +
		strings.Repeat("y", maxLineBytes+16) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(huge), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := NewJSONL(path).Load()
	if err == nil {
		t.Fatal("an oversized record must be reported")
	}
	if !IsCorrupt(err) {
		t.Errorf("error is not a CorruptError: %v", err)
	}
}

func TestJSONLMoveRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "streams", "feat.jsonl")
	s := NewJSONL(src)
	if err := s.Append(Event{Seq: 1, TS: now(), Kind: KindNodeAdded, Node: idA,
		Data: NodeAdded{Intent: "Alpha", Invariant: "true"}}); err != nil {
		t.Fatalf("append: %v", err)
	}

	dest := filepath.Join(dir, "archive", "feat.jsonl")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(dest, []byte("old run\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := s.Move(dest); err == nil {
		t.Fatal("moving over an existing archive must be refused")
	}
	if _, err := os.Stat(src); err != nil {
		t.Error("a refused move must leave the journal where it was")
	}
	if err := NewJSONL(filepath.Join(dir, "missing.jsonl")).Move(dest); err == nil {
		t.Error("moving a missing journal must be an error")
	}
}

func TestIsCorruptOnWrappedError(t *testing.T) {
	if IsCorrupt(errors.New("plain")) {
		t.Error("plain errors are not corrupt journals")
	}
	wrapped := errors.Join(&CorruptError{Path: "x", Line: 3, Err: errors.New("bad")}, errors.New("context"))
	if !IsCorrupt(wrapped) {
		t.Error("CorruptError must be found through wrapping")
	}
}

func jsonLine(e Event) (string, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
