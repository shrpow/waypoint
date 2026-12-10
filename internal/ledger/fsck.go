package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
	"uuid"
)

// Fsck is the read-only audit of one journal file. Where Load answers "rebuild the state or fail",
// Fsck answers "what is wrong with this file, all of it": a crash, an interrupted run or a hand edit
// leaves a store half-repaired, and the operator needs the list of problems, not the first one.
//
// The audit deliberately does not share a reader with Load:
//
//   - Load turns the first damaged line into an error and returns nothing else, so a journal holding
//     four problems reports one;
//   - Load takes the shared lock, which creates the lock file beside the journal. An audit of a store
//     the operator does not trust must not leave files behind that they then have to explain;
//   - a damaged line is data, not a reason to stop: every line is read, classified and reported.

// Finding kinds. The names are stable, because they are printed and parsed; the messages may be
// reworded freely. Each one names the part of a record that is wrong, so a reader can group by it.
const (
	// FsckLine is a line that is not one JSON object, or a file whose last record is cut off.
	FsckLine = "line"
	// FsckRecord is the envelope itself: a missing v/seq/ts/type, or a field wp never writes.
	FsckRecord = "record"
	// FsckVersion is a v this build cannot read.
	FsckVersion = "version"
	// FsckType is a type name outside the registry.
	FsckType = "type"
	// FsckSeq is a sequence number that is not strictly monotonic: a gap, a duplicate or a reset.
	FsckSeq = "seq"
	// FsckTS is a ts that is not RFC3339.
	FsckTS = "ts"
	// FsckNode is a node id that is malformed, or absent on a kind that must name a node.
	FsckNode = "node"
	// FsckPayload is a data section that does not match its kind.
	FsckPayload = "payload"
	// FsckJournal is about the file rather than a record in it.
	FsckJournal = "journal"
)

// Finding is one problem with a journal: the line it was found on (0 when the problem is about the
// file as a whole), the kind of the problem, and what exactly is wrong.
type Finding struct {
	Line    int    `json:"line,omitempty"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// FsckResult is the audit of one journal file. Events holds the records that were readable enough to
// project, so a caller can build the graph of a damaged journal without a second read - and without
// the lock a second read would take.
type FsckResult struct {
	Path string
	// Lines counts every line read, including the blank ones.
	Lines int
	// Records is the number of events handed back, the same as len(Events).
	Records int
	Events  []Event
	// Truncated is true when the file does not end with a newline: the last write was interrupted.
	Truncated bool

	Findings []Finding

	// prevSeq is the sequence number of the last record that carried one, and prevSet says that
	// there was one: monotonicity is judged against the previous record of the file, not against the
	// previous record that survived the audit, so a damaged line still shows up as a gap.
	prevSeq int64
	prevSet bool
}

// Clean reports an audit with nothing to say.
func (r *FsckResult) Clean() bool { return r != nil && len(r.Findings) == 0 }

// add records one finding.
func (r *FsckResult) add(line int, kind, format string, args ...any) {
	r.Findings = append(r.Findings, Finding{
		Line: line, Kind: kind, Message: fmt.Sprintf(format, args...),
	})
}

// Has reports whether the audit carries a finding of any of the given kinds, for a caller that has
// to decide what it may not touch.
func (r *FsckResult) Has(kinds ...string) bool {
	for _, f := range r.Findings {
		for _, want := range kinds {
			if f.Kind == want {
				return true
			}
		}
	}
	return false
}

// streamKinds are the record types that legitimately name no node.
// streamKinds are the records that belong to the stream as a whole and so name no node. The list
// is checked against the registry by a test: a kind left out of it reads as "a node record without
// a node", which is a finding against a journal that wrote nothing wrong.
var streamKinds = map[Kind]bool{
	KindStreamCreated:  true,
	KindStreamBound:    true,
	KindStreamUnbound:  true,
	KindStreamArchived: true,
	KindGraphMerged:    true,
	KindMergeStarted:   true,
}

// recordFields are the envelope keys wp writes. Anything else in a record is a hand edit whose
// information goes nowhere.
// recordFields is derived from the envelope the store actually writes, rather than kept beside it.
// A hand-written whitelist is a second source of truth: the day the writer adds an optional key, the
// audit reports records wp just wrote as damage, and 'wp fsck' accuses wp of corrupting its own
// journals.
var recordFields = envelopeFields()

func envelopeFields() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeOf(envelope{})
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			out[name] = true
		}
	}
	return out
}

// Fsck audits one journal file. The error it returns is about reading the file at all - a permission
// problem, an I/O failure; damage inside the file is a finding and never an error, because the whole
// point of the audit is to speak about damaged journals.
func Fsck(path string) (*FsckResult, error) {
	out := &FsckResult{Path: path}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			out.add(0, FsckJournal, "%s does not exist", filepath.Base(path))
			return out, nil
		}
		return nil, err
	}
	defer f.Close()
	if info, serr := f.Stat(); serr == nil {
		out.Truncated = endsWithoutNewline(f, info.Size())
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	for scanner.Scan() {
		out.Lines++
		text := trimSpaceCR(scanner.Text())
		// A blank line carries no record, and Load skips blank lines: an audit that called them
		// damage would contradict the reader that has to accept them.
		if text == "" {
			continue
		}
		out.auditLine(out.Lines, text)
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			out.add(out.Lines+1, FsckLine,
				"a record is longer than %d bytes; the rest of the file was not read", maxLineBytes)
		} else {
			return nil, err
		}
	}
	out.Records = len(out.Events)
	if out.Truncated {
		out.add(max(1, out.Lines), FsckLine,
			"the last record is not terminated by a newline: the write was interrupted")
	}
	return out, nil
}

// endsWithoutNewline looks at the final byte of the journal. The scanner strips the newline it split
// on, so a cut-off write is not visible in the text of a line; it is visible in the file.
func endsWithoutNewline(f *os.File, size int64) bool {
	if size == 0 {
		return false
	}
	buf := make([]byte, 1)
	if _, err := f.ReadAt(buf, size-1); err != nil {
		return false
	}
	return buf[0] != '\n'
}

// auditLine reads one line of the journal: it records what is wrong with it, and appends the event it
// can still hand back for projection.
func (r *FsckResult) auditLine(line int, text string) {
	// The two-step decode is the difference between "this is not JSON" - a cut-off write - and "this
	// is JSON but not an object" - a hand edit. They are read differently.
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		r.add(line, FsckLine, "not a JSON object: %s", jsonReason(err))
		return
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		r.add(line, FsckLine, "is a JSON %s, not one object", jsonShape(value))
		return
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		r.add(line, FsckLine, "not a JSON object: %s", jsonReason(err))
		return
	}

	var extra []string
	for name := range raw {
		if !recordFields[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		r.add(line, FsckRecord, "unknown record field %q: wp writes %s", name, recordFieldList())
	}

	// The required envelope fields are reported together: a record with no type cannot be classified
	// at all, so the checks below are guarded by it rather than ordered after it.
	var missing []string
	for _, name := range []string{"v", "seq", "ts", "type"} {
		if _, ok := raw[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		r.add(line, FsckRecord, "the record has no %s", strings.Join(quoteAll(missing), " or "))
	}

	version, versionOK := numberField(raw, "v")
	if _, present := raw["v"]; present && !versionOK {
		r.add(line, FsckRecord, "%q is not a number", "v")
	} else if versionOK && version != Version {
		r.add(line, FsckVersion, "journal version %d, this build writes %d", version, Version)
	}

	seq, seqOK := numberField(raw, "seq")
	switch {
	case seqOK:
		r.checkSeq(line, seq)
	case isNumber(raw, "seq"):
		r.add(line, FsckSeq, "%q is not an integer", "seq")
	}

	ts, tsOK := timeField(raw, "ts")
	if _, present := raw["ts"]; present && !tsOK {
		r.checkTS(line, raw["ts"])
	}

	// The author is read here because the audit hands back the events it trusts, and a record whose
	// author was dropped at this line would arrive as unattributed history.
	writer, _ := stringField(raw, "wp")

	kind, kindOK := stringField(raw, "type")
	if _, present := raw["type"]; present && !kindOK {
		r.add(line, FsckType, "%q is not a name", "type")
	}
	if kind != "" {
		if _, known := registry[Kind(kind)]; !known {
			r.add(line, FsckType, "unknown record type %q", kind)
			kind = ""
		}
	}

	// A record the projection cannot trust is not handed back: a malformed node id would be read as
	// the stream level records, and a payload that did not decode would be projected as its zero
	// value - a check that passed with no command, an approval with no commit.
	if kind == "" {
		return
	}
	node, nodeOK := nodeField(raw)
	if _, present := raw["node"]; present && !nodeOK {
		r.add(line, FsckNode, "the node id %s is not a UUID", describe(object["node"]))
		return
	}
	if !streamKinds[Kind(kind)] && !namedNode(raw) {
		r.add(line, FsckNode, "%s names no node", kind)
		return
	}
	payload, payloadOK := r.checkPayload(line, Kind(kind), raw)
	if !payloadOK {
		return
	}
	r.Events = append(r.Events, Event{
		Seq: seq, TS: ts, Kind: Kind(kind), Node: node, Data: payload, Writer: writer,
	})
}

// checkSeq pins one record's number to the last numbered record of the file. Journal numbers are
// minted from the one before them, so a gap is a lost record, a duplicate is a record written twice,
// and a step backwards is a truncation or a hand edit.
func (r *FsckResult) checkSeq(line int, seq int64) {
	switch {
	case !r.prevSet:
		if seq != 1 {
			r.add(line, FsckSeq, "the first record has seq %d, records are numbered from 1", seq)
		}
	case seq == r.prevSeq:
		r.add(line, FsckSeq, "seq %d repeats the seq of the record before it", seq)
	case seq < r.prevSeq:
		r.add(line, FsckSeq, "seq %d follows %d: the numbering went backwards", seq, r.prevSeq)
	case seq > r.prevSeq+1:
		r.add(line, FsckSeq, "seq %d follows %d: %d record(s) are missing",
			seq, r.prevSeq, seq-r.prevSeq-1)
	}
	r.prevSeq, r.prevSet = seq, true
}

// checkTS reports a timestamp this build cannot read. The envelope writes time.Time, whose JSON form
// is RFC3339 and nothing else.
func (r *FsckResult) checkTS(line int, raw json.RawMessage) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		r.add(line, FsckTS, "%q is not a timestamp", "ts")
		return
	}
	if _, err := time.Parse(time.RFC3339, text); err != nil {
		r.add(line, FsckTS, "ts %q is not RFC3339", text)
	}
}

// checkPayload validates the data section against the registry: a payload must exist, must be an
// object, must fit the Go type of its kind, and must carry no field that type does not have. The last
// check is what catches a hand edit: an unknown key is dropped in silence, so the record would read
// back as a fact nobody wrote.
func (r *FsckResult) checkPayload(line int, kind Kind, raw map[string]json.RawMessage) (any, bool) {
	data, present := raw["data"]
	if !present || string(data) == "null" {
		r.add(line, FsckPayload, "%s carries no payload", kind)
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		r.add(line, FsckPayload, "the %s payload is not an object: %s", kind, jsonReason(err))
		return nil, false
	}
	makePayload, known := registry[kind]
	if !known {
		return nil, false
	}
	payload := makePayload()
	if err := json.Unmarshal(data, payload); err != nil {
		r.add(line, FsckPayload, "the %s payload does not fit: %s", kind, jsonReason(err))
		return nil, false
	}
	want := payloadFields(reflect.TypeOf(payload))
	var extra []string
	for name := range fields {
		if !want[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		r.add(line, FsckPayload, "the %s payload has no field %q", kind, name)
	}
	return payload, true
}

// payloadFields lists the JSON names a payload type accepts, read from the same tags the encoder
// used, so the audit cannot drift from the wire format.
func payloadFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return out
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		switch name {
		case "":
			name = field.Name
		case "-":
			continue
		}
		out[name] = true
	}
	return out
}

// numberField reads an integer field, reporting whether it was there and well formed.
func numberField(raw map[string]json.RawMessage, name string) (int64, bool) {
	text, ok := raw[name]
	if !ok {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(text, &n); err != nil {
		return 0, false
	}
	return n, true
}

// isNumber reports whether a field is present and holds a JSON number, which tells a non-integer
// number apart from a field that is missing or of another type entirely.
func isNumber(raw map[string]json.RawMessage, name string) bool {
	text, ok := raw[name]
	if !ok {
		return false
	}
	var f float64
	return json.Unmarshal(text, &f) == nil
}

// stringField reads a string field, reporting whether it was there and well formed.
func stringField(raw map[string]json.RawMessage, name string) (string, bool) {
	text, ok := raw[name]
	if !ok {
		return "", false
	}
	var s string
	if err := json.Unmarshal(text, &s); err != nil {
		return "", false
	}
	return s, true
}

// timeField reads the timestamp of a record.
func timeField(raw map[string]json.RawMessage, name string) (time.Time, bool) {
	text, ok := raw[name]
	if !ok {
		return time.Time{}, false
	}
	var s string
	if err := json.Unmarshal(text, &s); err != nil {
		return time.Time{}, false
	}
	stamp, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return stamp.UTC(), true
}

// nodeField reads the node id of a record. An absent id is uuid.Nil, which is what a stream level
// record carries; a malformed one is reported rather than read as Nil, because a Nil node collides
// with the stream level records of the projection.
func nodeField(raw map[string]json.RawMessage) (uuid.UUID, bool) {
	text, ok := raw["node"]
	if !ok {
		return uuid.Nil(), true
	}
	var s string
	if err := json.Unmarshal(text, &s); err != nil {
		return uuid.Nil(), false
	}
	if s == "" {
		return uuid.Nil(), true
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil(), false
	}
	return id, true
}

// namedNode reports whether a record points at a node with an id.
func namedNode(raw map[string]json.RawMessage) bool {
	text, ok := raw["node"]
	return ok && string(text) != "null" && string(text) != `""`
}

// jsonReason trims the Go decoder's preamble, so a finding reads as a sentence about the record.
func jsonReason(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "json: ")
	if msg == "" {
		return "undecodable"
	}
	return msg
}

// jsonShape names the JSON kind of a decoded value, for the finding that says a line is not an object.
func jsonShape(value any) string {
	switch value.(type) {
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	}
	return "value"
}

// describe quotes a JSON value for a message.
func describe(value any) string {
	if text, ok := value.(string); ok {
		return fmt.Sprintf("%q", text)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "?"
	}
	return string(raw)
}

func quoteAll(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, fmt.Sprintf("%q", n))
	}
	return out
}

// recordFieldList is the field list a finding quotes, so the reader learns the envelope instead of
// only the complaint.
func recordFieldList() string {
	names := make([]string, 0, len(recordFields))
	for name := range recordFields {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
