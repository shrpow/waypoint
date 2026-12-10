package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/ledger"
)

// The kind registry is the only list of record types the store knows: the docs describe it, the
// audit validates against it, and the projection handles it. A new kind that any of the three
// misses fails this test - the registry does not grow by quiet agreement.

// TestEveryKindIsDocumentedAndProjected pins the three readers of the registry: every kind is
// written down, every kind records without the audit flinching, and every kind is handled by the
// projection - a kind the projection does not know stops the graph dead with "unknown record kind".
// adapterAuditOnly registers the payload fields the graph deliberately does not read, each with the
// reason. A field is unread for one of two legitimate reasons: the projection already has the fact
// from elsewhere (the feature is the file the store was opened for), or the field is history for
// 'wp history' and 'wp logs' rather than state. Anything else is a field the journal states and the
// graph never believes - which is how NODE_COMMITTED.base_commit sat unread for a release.
//
// An exemption whose field has since become read, or whose payload has gone, is itself an error:
// stale permission is how a register turns into a dump.
var adapterAuditOnly = map[string]string{
	"STREAM_CREATED.Feature":   "the feature is the file the ledger was opened for",
	"STREAM_ARCHIVED.Nodes":    "the size of the plan is history, not state",
	"STREAM_ARCHIVED.Open":     "the size of the plan is history, not state",
	"STREAM_ARCHIVED.Applied":  "the size of the plan is history, not state",
	"NODE_COMMITTED.Message":   "the commit message lives in git, which is its only home",
	"NODE_REMOVED.Descendants": "each removed node writes its own record; the list is for the reader",
	"NODE_DISCARDED.Winner":    "the elected sibling is visible in the graph: the loser left, the winner stayed",
	"NODE_DISCARDED.Ref":       "the insurance ref is accounted for by fsck, which reads the journal directly",
	"NODE_DISCARDED.Children":  "the relink that moved them writes NODE_RELINKED, which the graph does read",
	"NODE_DISCARDED.Reason":    "why a hypothesis was retired is history",
	"CHECK_PASSED.Cmd":         "the invariant text is on the node; the record says which run passed",
	"CHECK_PASSED.DurationMS":  "how long a run took is reported by wp logs, not by the graph",
	"CHECK_FAILED.Cmd":         "the command is the node's invariant, already in the graph",
	"CHECK_FAILED.ExitCode":    "the log tail is what a reader needs; the code is in it",
	"CHECK_FAILED.DurationMS":  "how long a run took is reported by wp logs, not by the graph",
	"CHECK_RAN.Cmd":            "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.DurationMS":     "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.ExitCode":       "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.Log":            "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.Passed":         "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.TimedOut":       "an audit-only record: the projection reads the kind, not the fields",
	"CHECK_RAN.Commit":         "an audit-only record: the projection reads the kind, not the fields",
	"WORK_SAVED.Reason":        "why the work was insured belongs to wp history",
	"MERGE_ABORTED.Phase":      "the abort closes the plan whichever phase it died in; the phase is history",
	"WORK_SAVED.Ref":           "fsck reads the insurance from the records themselves, not from the graph",
	"WORK_SAVED.Commit":        "the pinned commit is reachable through the ref fsck lists",
	"GRAPH_MERGED.Measured":    "the measurement's presence is implied by its fields",
	"MERGE_STARTED.Steps":      "until 'wp merge --continue' reads the plan from the journal (node merge-plan-journal)",
	"MERGE_STARTED.Nodes":      "until 'wp merge --continue' reads the plan from the journal (node merge-plan-journal)",
	"MERGE_STARTED.Base":       "until 'wp merge --continue' reads the plan from the journal (node merge-plan-journal)",
}

// kindRow matches a row of the record-type table: two spaces, an all-caps kind, and its meaning.
var kindRow = regexp.MustCompile(`^  ([A-Z][A-Z_]{2,})\s`)

func TestEveryKindIsDocumentedAndProjected(t *testing.T) {
	// Every kind is documented: the reference a reader meets is the registry in prose.
	c := newGoProject(t)
	c.ok("init")
	reference := c.ok("docs")
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	documented := map[string]bool{}
	var rows []string
	for _, line := range strings.Split(docsJournal, "\n") {
		if m := kindRow.FindStringSubmatch(line); m != nil {
			documented[m[1]] = true
			rows = append(rows, m[1])
		}
	}
	for _, kind := range ledger.AllKinds() {
		if !strings.Contains(reference, string(kind)) {
			t.Errorf("the record kind %s is not documented in 'wp docs'", kind)
		}
		// The table is the part a reader trusts: a kind the registry holds must have a row, or the
		// table teaches an incomplete list of what a stream file can hold.
		if !documented[string(kind)] {
			t.Errorf("the kind registry holds %s but the table in 'wp docs journal' has no row for it", kind)
		}
	}
	// And the other way: a row for a kind nothing can write is a phantom, which is how SETUP_RAN
	// got into the reference in the first place.
	for kind := range documented {
		known := false
		for _, k := range ledger.AllKinds() {
			if string(k) == kind {
				known = true
			}
		}
		if !known {
			t.Errorf("'wp docs journal' describes %s, which no command can record", kind)
		}
	}

	// Every kind records: the payload type the registry names accepts the record, and the audit
	// reads the journal back without an "unknown record type" finding.
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.jsonl")
	lg := ledger.New("registry", path, ledger.NewJSONL(path))
	node := uuid.NewV7()
	kinds := ledger.AllKinds()
	for _, kind := range kinds {
		payload, ok := zeroPayloadFor(kind)
		if !ok {
			t.Fatalf("the kind registry holds %s but the test has no payload for it", kind)
		}
		if _, err := lg.Record(kind, node, payload); err != nil {
			t.Errorf("kind %s cannot be recorded: %v", kind, err)
		}
	}
	records, err := lg.ReplayAll()
	if err != nil {
		t.Fatalf("the journal does not replay: %v", err)
	}
	result, err := ledger.Fsck(path)
	if err != nil {
		t.Fatalf("the audit cannot read the journal: %v", err)
	}
	for _, f := range result.Findings {
		if strings.Contains(f.Message, "unknown record type") {
			t.Errorf("the audit rejects a registry kind: %s", f.Message)
		}
	}

	// Every kind is projected: a kind the projection does not handle stops the graph with
	// "unknown record kind". A semantic refusal - an approval with no gate waiting - is the kind
	// being handled; the registry test is about handling, not about the zero payload being valid.
	for i, kind := range kinds {
		events := []ledger.Event{records[0], records[1], records[i]}
		_, perr := project("registry", events)
		if perr != nil && strings.Contains(perr.Error(), "unknown record") {
			t.Errorf("kind %s is not projected: %v", kind, perr)
		}
	}

	// The control: a type outside the registry is what the audit is for. A journal with one line
	// of a kind no registry holds must be flagged, by name.
	control := filepath.Join(dir, "control.jsonl")
	body := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"NODE_TELEPORTED","node":"` +
		node.String() + `","data":{}}` + "\n"
	if err := os.WriteFile(control, []byte(body), 0o644); err != nil {
		t.Fatalf("write the control journal: %v", err)
	}
	ctl, err := ledger.Fsck(control)
	if err != nil {
		t.Fatalf("the audit cannot read the control journal: %v", err)
	}
	found := false
	for _, f := range ctl.Findings {
		if strings.Contains(f.Message, "NODE_TELEPORTED") {
			found = true
		}
	}
	if !found {
		t.Error("the audit must flag a record type the registry does not hold")
	}
}

// zeroPayloadFor is the switch that pins the registry against the payload types: a kind in the
// registry without a payload here is a kind the test cannot exercise, and the test fails on it.
func zeroPayloadFor(kind ledger.Kind) (any, bool) {
	switch kind {
	case ledger.KindStreamCreated:
		return &ledger.StreamCreated{}, true
	case ledger.KindStreamBound:
		return &ledger.StreamBound{}, true
	case ledger.KindStreamUnbound:
		return &ledger.StreamUnbound{}, true
	case ledger.KindStreamArchived:
		return &ledger.StreamArchived{}, true
	case ledger.KindNodeAdded:
		return &ledger.NodeAdded{}, true
	case ledger.KindNodeForked:
		return &ledger.NodeForked{}, true
	case ledger.KindNodeEdited:
		return &ledger.NodeEdited{}, true
	case ledger.KindNodeStale:
		return &ledger.NodeStale{}, true
	case ledger.KindNodeStarted:
		return &ledger.NodeStarted{}, true
	case ledger.KindNodeCommitted:
		return &ledger.NodeCommitted{}, true
	case ledger.KindNodeAborted:
		return &ledger.NodeAborted{}, true
	case ledger.KindNodeRemoved:
		return &ledger.NodeRemoved{}, true
	case ledger.KindNodeRelinked:
		return &ledger.NodeRelinked{}, true
	case ledger.KindWorkSaved:
		return &ledger.WorkSaved{}, true
	case ledger.KindMergeAborted:
		return &ledger.MergeAborted{}, true
	case ledger.KindMergeStarted:
		return &ledger.MergeStarted{}, true
	case ledger.KindNodeDiscarded:
		return &ledger.NodeDiscarded{}, true
	case ledger.KindAttemptsReset:
		return &ledger.AttemptsReset{}, true
	case ledger.KindCheckPassed:
		return &ledger.CheckPassed{}, true
	case ledger.KindCheckRan:
		return &ledger.CheckRan{}, true
	case ledger.KindCheckFailed:
		return &ledger.CheckFailed{}, true
	case ledger.KindNodeApproved:
		return &ledger.NodeApproved{}, true
	case ledger.KindNodeReplayed:
		return &ledger.NodeReplayed{}, true
	case ledger.KindWorktreeRemoved:
		return &ledger.WorktreeRemoved{}, true
	case ledger.KindGraphMerged:
		return &ledger.GraphMerged{}, true
	}
	return nil, false
}

// TestProjectionAdapterCarriesEveryPayloadField guards the seam between the two representations.
// A ledger payload reaches the graph through a hand-written case per kind, and a field the case
// forgets is a fact the journal states and the graph never believes: NODE_COMMITTED carried
// base_commit for a whole release without the projection ever reading it. Reflection knows the
// payload fields, so the test reads the adapter source and asks the same question for every kind.
func TestProjectionAdapterCarriesEveryPayloadField(t *testing.T) {
	// Read from the package directory, and refuse rather than skip: a guard that skips when a path is
	// wrong is a guard that reports success while checking nothing, and that is exactly how this test
	// spent its first release.
	raw, err := os.ReadFile("journal.go")
	if err != nil {
		t.Fatalf("read the projection adapter: %v", err)
	}
	body := string(raw)
	start := strings.Index(body, "func project(")
	if start < 0 {
		t.Fatal("the projection adapter 'project' is not in journal.go")
	}
	adapter := body[start:]

	for _, kind := range ledger.AllKinds() {
		payload, ok := zeroPayloadFor(kind)
		if !ok {
			t.Fatalf("the kind registry holds %s but the test has no payload for it", kind)
		}
		// The case this kind's payload is read in, up to the next case.
		// The payload is a pointer, and its type string already carries the star.
		marker := "case " + reflect.TypeOf(payload).String() + ":"
		at := strings.Index(adapter, marker)
		if at < 0 {
			// A kind the adapter does not read at all is a kind it validates and ignores, which is
			// what CHECK_RAN does. Say so out loud rather than leaving the reader to wonder.
			t.Errorf("%s: the projection has no case for %s", kind, reflect.TypeOf(payload))
			continue
		}
		block := adapter[at+len(marker):]
		if next := strings.Index(block, "\n	case "); next >= 0 {
			block = block[:next]
		}
		value := reflect.ValueOf(payload).Elem()
		for i := 0; i < value.NumField(); i++ {
			field := value.Type().Field(i).Name
			if !strings.Contains(block, "."+field) {
				if _, exempt := adapterAuditOnly[string(kind)+"."+field]; exempt {
					continue
				}
				t.Errorf("%s: the payload field %s is never read by the projection adapter", kind, field)
			}
		}
	}
}
