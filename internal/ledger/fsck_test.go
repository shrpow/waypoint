package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"
)

// The audit exists because reading a journal is all-or-nothing: Load turns the first damaged line
// into an error and returns nothing else. After a crash the operator's question is "what is wrong
// with my .waypoint", and the answer has to be every problem, on the line it sits, while the audit
// itself touches nothing.

// journalWith writes the given lines as a journal file and returns its path.
func journalWith(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stream.jsonl")
	content := strings.Join(lines, "\n")
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

// lineOf renders a record the way storage writes it, so a fixture is a real record with exactly one
// thing broken in it.
func lineOf(t *testing.T, seq int64, kind Kind, node uuid.UUID, data any) string {
	t.Helper()
	raw, err := json.Marshal(Event{
		Seq: seq, TS: time.UnixMilli(1_700_000_000_000 + seq*1000).UTC(),
		Kind: kind, Node: node, Data: data,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// broken is lineOf with a text patch applied to the rendered record, for fixtures that must break
// one field of an otherwise sound record.
func broken(t *testing.T, seq int64, kind Kind, node uuid.UUID, data any, find, replace string) string {
	t.Helper()
	line := lineOf(t, seq, kind, node, data)
	if !strings.Contains(line, find) {
		t.Fatalf("fixture %q does not contain %q", line, find)
	}
	return strings.Replace(line, find, replace, 1)
}

func kindsOf(findings []Finding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Kind)
	}
	return out
}

func findingAt(t *testing.T, findings []Finding, kind string) Finding {
	t.Helper()
	for _, f := range findings {
		if f.Kind == kind {
			return f
		}
	}
	t.Fatalf("no finding of kind %q in %+v", kind, findings)
	return Finding{}
}

func hasFinding(findings []Finding, kind string, line int) bool {
	for _, f := range findings {
		if f.Kind == kind && f.Line == line {
			return true
		}
	}
	return false
}

func findingOn(t *testing.T, findings []Finding, kind string, line int) Finding {
	t.Helper()
	for _, f := range findings {
		if f.Kind == kind && f.Line == line {
			return f
		}
	}
	t.Fatalf("no %q finding on line %d in %+v", kind, line, findings)
	return Finding{}
}

func kindsOfEvents(events []Event) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, string(e.Kind))
	}
	return out
}

func TestFsckFindsBrokenRecords(t *testing.T) {
	path := journalWith(t,
		// 1: a write that was cut off in the middle of the JSON.
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:00Z","type":"NODE_ADDED","node":"`+idA.String()+
			`","data":{"intent":"parse the header","invariant":"go te`,
		// 2: JSON, but not a record.
		`[{"v":1}]`,
		// 3: a record with nothing to classify it by.
		`{"v":1,"seq":3,"ts":"2026-01-01T00:00:01Z"}`,
		// 4: a type name this build does not know.
		`{"v":1,"seq":4,"ts":"2026-01-01T00:00:02Z","type":"NODE_INVENTED","node":"`+idA.String()+
			`","data":{}}`,
		// 5: a payload field that does not exist: the key is dropped and the fact is lost.
		`{"v":1,"seq":5,"ts":"2026-01-01T00:00:03Z","type":"NODE_ADDED","node":"`+idA.String()+
			`","data":{"intent":"x","invarient":"go test ./auth"}}`,
		// 6: a timestamp that is not RFC3339 and a node id that is not a UUID.
		`{"v":1,"seq":6,"ts":"01/01/2026","type":"CHECK_PASSED","node":"not-a-uuid",`+
			`"data":{"cmd":"true"}}`,
		// 7: a node record that names no node.
		`{"v":1,"seq":7,"ts":"2026-01-01T00:00:04Z","type":"CHECK_FAILED","data":{"cmd":"x"}}`,
		// 8: a payload that is not the shape its kind declares.
		`{"v":1,"seq":8,"ts":"2026-01-01T00:00:05Z","type":"NODE_APPROVED","node":"`+idB.String()+
			`","data":"approved"}`,
		// 9: a field of a payload with the wrong type.
		`{"v":1,"seq":9,"ts":"2026-01-01T00:00:06Z","type":"CHECK_PASSED","node":"`+idA.String()+
			`","data":{"cmd":"true","duration_ms":"slow"}}`,
		// 10: a sound record, which the audit still hands back.
		lineOf(t, 10, KindStreamCreated, uuid.Nil(), StreamCreated{Feature: "feat"}),
	)

	result, err := Fsck(path)
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	// Every damaged line is reported: an audit that stopped at the first would say the journal has
	// one problem when it has nine.
	if len(result.Findings) < 9 {
		t.Fatalf("findings = %v, want one per damaged line:\n%+v", kindsOf(result.Findings), result.Findings)
	}
	for line, kinds := range map[int][]string{
		1: {FsckLine},
		2: {FsckLine},
		3: {FsckRecord},
		4: {FsckType},
		5: {FsckPayload},
		6: {FsckTS, FsckNode},
		7: {FsckNode},
		8: {FsckPayload},
		9: {FsckPayload},
	} {
		for _, kind := range kinds {
			if !hasFinding(result.Findings, kind, line) {
				t.Errorf("line %d has no %q finding: %+v", line, kind, result.Findings)
			}
		}
	}
	if hasFinding(result.Findings, FsckSeq, 10) {
		t.Errorf("the sound last record must not also be accused: %+v", result.Findings)
	}

	// The messages say what a reader would otherwise have to guess.
	if f := findingAt(t, result.Findings, FsckType); !strings.Contains(f.Message, "NODE_INVENTED") {
		t.Errorf("the unknown type finding must name it: %q", f.Message)
	}
	if f := findingOn(t, result.Findings, FsckPayload, 5); !strings.Contains(f.Message, "invarient") {
		t.Errorf("a payload finding must name the field the kind does not have: %q", f.Message)
	}
	if f := findingOn(t, result.Findings, FsckPayload, 9); !strings.Contains(f.Message, "duration_ms") {
		t.Errorf("a payload of the wrong shape must name the field: %q", f.Message)
	}
	if f := findingOn(t, result.Findings, FsckLine, 2); !strings.Contains(f.Message, "array") {
		t.Errorf("a line that is JSON but not an object must be told apart: %q", f.Message)
	}
	if f := findingAt(t, result.Findings, FsckRecord); !strings.Contains(f.Message, `"type"`) {
		t.Errorf("a missing envelope field must be named: %q", f.Message)
	}
	for _, f := range result.Findings {
		if f.Line == 0 {
			t.Errorf("a record finding must carry its line: %+v", f)
		}
		if strings.TrimSpace(f.Message) == "" {
			t.Errorf("finding %+v says nothing", f)
		}
	}

	// The records the projection can still use are handed back: the sound one, and the one whose only
	// damage is a key its type does not have. A record with no type, no node or an undecodable
	// payload would be projected as a fact nobody wrote, so it is not.
	if result.Records != 2 || result.Events[0].Kind != KindNodeAdded ||
		result.Events[1].Kind != KindStreamCreated {
		t.Errorf("readable records = %d %v, want the two usable ones",
			result.Records, kindsOfEvents(result.Events))
	}
	if result.Lines != 10 {
		t.Errorf("lines read = %d, want 10", result.Lines)
	}

	// A journal wp wrote is clean, and auditing it leaves nothing behind.
	written := filepath.Join(t.TempDir(), "clean.jsonl")
	storage := NewJSONL(written)
	for i, id := range []uuid.UUID{idA, idB, idC} {
		if err := storage.Append(Event{Seq: int64(i + 1), TS: now(), Kind: KindNodeAdded, Node: id,
			Data: NodeAdded{Intent: "work", Invariant: "true"}}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	before := dirNames(t, filepath.Dir(written))
	clean, err := Fsck(written)
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !clean.Clean() {
		t.Errorf("a journal wp wrote is not clean: %+v", clean.Findings)
	}
	if clean.Records != 3 {
		t.Errorf("records = %d, want 3", clean.Records)
	}
	if after := dirNames(t, filepath.Dir(written)); strings.Join(before, ",") != strings.Join(after, ",") {
		t.Errorf("the audit created files: before %v, after %v", before, after)
	}

	// An empty payload object is how a payload of only omitempty fields is written; the audit must
	// not read it as a missing payload.
	edited := journalWith(t,
		lineOf(t, 1, KindNodeEdited, idA, NodeEdited{}),
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:00Z","type":"NODE_APPROVED","node":"`+idA.String()+`","data":{}}`)
	got, err := Fsck(edited)
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !got.Clean() {
		t.Errorf("a record with an empty payload is sound: %+v", got.Findings)
	}

	// A journal of another version is reported for what it is, not as damage on every line.
	other := broken(t, 1, KindNodeAdded, idA, NodeAdded{Intent: "x", Invariant: "true"}, `"v":1`, `"v":2`)
	versioned, err := Fsck(journalWith(t, other))
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !versioned.Has(FsckVersion) {
		t.Errorf("a record of another journal version must be reported as one: %+v", versioned.Findings)
	}

	// A missing file is a finding, not an error.
	absent, err := Fsck(filepath.Join(t.TempDir(), "gone.jsonl"))
	if err != nil {
		t.Fatalf("fsck of a missing file: %v", err)
	}
	if absent.Clean() || absent.Findings[0].Kind != FsckJournal {
		t.Errorf("a missing journal must be reported as one: %+v", absent.Findings)
	}
}

func TestFsckChecksSeqMonotonicity(t *testing.T) {
	cases := []struct {
		name  string
		seqs  []int64
		match string
	}{
		{"gap", []int64{1, 2, 5}, "missing"},
		{"duplicate", []int64{1, 2, 2, 3}, "repeats"},
		{"reset", []int64{1, 2, 3, 1}, "backwards"},
		{"the first record is not 1", []int64{4, 5, 6}, "numbered from 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := make([]string, 0, len(tc.seqs))
			for _, seq := range tc.seqs {
				lines = append(lines, lineOf(t, seq, KindNodeAdded, idA,
					NodeAdded{Intent: "x", Invariant: "true"}))
			}
			result, err := Fsck(journalWith(t, lines...))
			if err != nil {
				t.Fatalf("fsck: %v", err)
			}
			if !result.Has(FsckSeq) {
				t.Fatalf("seq %v produced no seq finding: %+v", tc.seqs, result.Findings)
			}
			if f := findingAt(t, result.Findings, FsckSeq); !strings.Contains(f.Message, tc.match) {
				t.Errorf("the finding must say %q: %q", tc.match, f.Message)
			}
			if result.Has(FsckLine, FsckType, FsckPayload, FsckTS, FsckNode) {
				t.Errorf("a journal whose only problem is its numbering reported %+v", result.Findings)
			}
		})
	}

	// A gap in the middle does not make every later record look wrong: one finding, on the line of
	// the record that jumped.
	result, err := Fsck(journalWith(t,
		lineOf(t, 1, KindNodeAdded, idA, NodeAdded{Intent: "a", Invariant: "true"}),
		lineOf(t, 2, KindNodeAdded, idB, NodeAdded{Intent: "b", Invariant: "true"}),
		lineOf(t, 4, KindNodeAdded, idC, NodeAdded{Intent: "c", Invariant: "true"}),
		lineOf(t, 5, KindNodeAdded, idA, NodeAdded{Intent: "d", Invariant: "true"})))
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	var seqs []Finding
	for _, f := range result.Findings {
		if f.Kind == FsckSeq {
			seqs = append(seqs, f)
		}
	}
	if len(seqs) != 1 || seqs[0].Line != 3 {
		t.Fatalf("seq findings = %+v, want exactly one on line 3", seqs)
	}
	if !strings.Contains(seqs[0].Message, "1 record") {
		t.Errorf("the finding must count what is missing: %q", seqs[0].Message)
	}

	// Strictly monotonic numbers are clean, whatever the ids and the timestamps do.
	ordered, err := Fsck(journalWith(t,
		lineOf(t, 1, KindNodeAdded, idA, NodeAdded{Intent: "a", Invariant: "true"}),
		lineOf(t, 2, KindCheckPassed, idA, CheckPassed{Cmd: "true"}),
		lineOf(t, 3, KindNodeAdded, idB, NodeAdded{Intent: "b", Invariant: "true"})))
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !ordered.Clean() {
		t.Errorf("a monotonic journal is clean: %+v", ordered.Findings)
	}
	if ordered.Records != 3 {
		t.Errorf("records = %d, want 3", ordered.Records)
	}

	// A cut-off last line is the crash artefact the audit exists for: it is reported, and the
	// records before it are still read.
	truncated := filepath.Join(t.TempDir(), "cut.jsonl")
	head := lineOf(t, 1, KindNodeAdded, idA, NodeAdded{Intent: "a", Invariant: "true"}) + "\n" +
		lineOf(t, 2, KindNodeAdded, idB, NodeAdded{Intent: "b", Invariant: "true"})
	if err := os.WriteFile(truncated, []byte(head), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cut, err := Fsck(truncated)
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !cut.Truncated {
		t.Error("a journal that does not end in a newline is truncated")
	}
	if f := findingAt(t, cut.Findings, FsckLine); !strings.Contains(f.Message, "newline") {
		t.Errorf("the truncation finding must say so: %q", f.Message)
	}
	if cut.Records != 2 {
		t.Errorf("records = %d, want both complete records", cut.Records)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
