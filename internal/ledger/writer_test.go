package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"uuid"
)

// A journal is a record of decisions, and one decision this repository could not answer was "who
// wrote this line". The 0.3.1 binary appended 0.3.1 semantics into a 0.4.0 stream, and by the time
// the rows looked wrong, nothing in the file said which build had produced them.

func TestWriterStampedOnEveryRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "writer.jsonl")
	old := BuildVersion
	BuildVersion = "0.5.0-test"
	defer func() { BuildVersion = old }()

	l := New("writer", path, NewJSONL(path))
	node := uuid.NewV7()
	for _, kind := range AllKinds() {
		payload, ok := testPayloadFor(kind)
		if !ok {
			t.Fatalf("the test has no payload for %s", kind)
		}
		if _, err := l.Record(kind, node, payload); err != nil {
			t.Fatalf("record %s: %v", kind, err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the journal: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(AllKinds()) {
		t.Fatalf("journal holds %d lines, want %d records", len(lines), len(AllKinds()))
	}
	for i, line := range lines {
		var env struct {
			V    int    `json:"v"`
			WP   string `json:"wp"`
			Kind string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("line %d does not parse: %v\n%s", i+1, err, line)
		}
		// The claim of this release: an extra optional key is not a new schema.
		if env.V != 1 {
			t.Errorf("line %d: v = %d, want the schema to stay at 1", i+1, env.V)
		}
		if env.WP != "0.5.0-test" {
			t.Errorf("line %d (%s): writer = %q, want the build that wrote it", i+1, env.Kind, env.WP)
		}
	}
}

func TestLegacyJournalReadsWithoutWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.jsonl")
	body := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","node":"` +
		`00000000-0000-0000-0000-000000000000","data":{"feature":"legacy"}}` + "\n" +
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"` +
		`00000000-0000-0000-0000-000000000001","data":{"intent":"one step","invariant":"true"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// A journal written before the field existed must replay unchanged. Refusing it would make the
	// addition a breaking change, which is exactly what keeping v:1 was meant to avoid.
	events, err := New("legacy", path, NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("the legacy journal does not replay: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	for _, ev := range events {
		if ev.Writer != "" {
			t.Errorf("%s: writer = %q, want empty rather than a guessed version", ev.Kind, ev.Writer)
		}
	}
	// And the audit says nothing: an unattributed record is history, not damage.
	report, err := Fsck(path)
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	for _, f := range report.Findings {
		if strings.Contains(strings.ToLower(f.Message), "writer") {
			t.Errorf("a journal without authors is not a finding: %s", f.Message)
		}
	}
}

func TestWriterSurvivesTheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "round.jsonl")
	old := BuildVersion
	BuildVersion = "0.5.0-round"
	defer func() { BuildVersion = old }()

	l := New("round", path, NewJSONL(path))
	if _, err := l.Record(KindStreamCreated, uuid.Nil(), &StreamCreated{Feature: "round", Branch: "main"}); err != nil {
		t.Fatalf("record: %v", err)
	}
	events, err := New("round", path, NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if events[0].Writer != "0.5.0-round" {
		t.Errorf("writer after replay = %q, want the version that wrote it", events[0].Writer)
	}
}

// testPayloadFor builds the zero payload the registry names for a kind, so the test covers every
// record type the store knows without a hand-written list that goes stale.
func testPayloadFor(kind Kind) (any, bool) {
	make, ok := registry[kind]
	if !ok {
		return nil, false
	}
	return make(), true
}
