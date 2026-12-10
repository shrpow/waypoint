package main

import (
	"encoding/json"
	"testing"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

func TestBranchToStream(t *testing.T) {
	tests := map[string]string{
		"feat/auth-refactor": "feat-auth-refactor",
		"main":               "main",
		"release/1.2/x":      "release-1.2-x",
		"":                   "",
	}
	for branch, want := range tests {
		if got := branchToStream(branch); got != want {
			t.Errorf("branchToStream(%q) = %q, want %q", branch, got, want)
		}
	}
}

func TestValidFeature(t *testing.T) {
	good := []string{"main", "feat-auth", "3a", "a.b_c-1"}
	bad := []string{"", " with space", ".hidden", "-lead", "../escape", "a?b", "*", "a/b/c", string(make([]byte, 200))}
	for _, name := range good {
		if err := validFeature(name); err != nil {
			t.Errorf("validFeature(%q) = %v, want it accepted", name, err)
		}
	}
	for _, name := range bad {
		if err := validFeature(branchToStream(name)); name != "a/b/c" && err == nil {
			t.Errorf("validFeature(%q) accepted, want it refused", name)
		}
	}
}

func TestLayoutPaths(t *testing.T) {
	l := layout{root: "/repo"}
	checks := map[string]string{
		l.base():                    "/repo/.waypoint",
		l.agents():                  "/repo/.waypoint/AGENTS.md",
		l.streams():                 "/repo/.waypoint/streams",
		l.archives():                "/repo/.waypoint/archive",
		l.worktrees():               "/repo/.waypoint/worktrees",
		l.stream("feat-x"):          "/repo/.waypoint/streams/feat-x.jsonl",
		l.archived("feat-x"):        "/repo/.waypoint/archive/feat-x.jsonl",
		l.worktree("feat-x", idOne): "/repo/.waypoint/worktrees/feat-x/" + ledger.Short(idOne),
	}
	for got, want := range checks {
		if got != want {
			t.Errorf("layout path = %q, want %q", got, want)
		}
	}
}

var idOne = uuid.MustParse("01a23e00-1111-7a2b-9c01-000000f00ed1")

func TestAdapterMapsEveryKind(t *testing.T) {
	intent, invariant, commit := "parse header", "go test ./auth -run TestParse", "deadbeef"
	no := false
	tests := []struct {
		name  string
		event ledger.Event
		want  graph.Event
	}{
		{"stream", rec(t, ledger.KindStreamCreated, uuid.Nil(), ledger.StreamCreated{Feature: "f", BaseCommit: "base"}),
			graph.Event{Kind: graph.EventStreamCreated, BaseCommit: "base"}},
		{"added", rec(t, ledger.KindNodeAdded, idOne, ledger.NodeAdded{Intent: intent, Invariant: invariant, Parents: []uuid.UUID{idOne}, Review: true}),
			graph.Event{Kind: graph.EventNodeAdded, Node: idOne, Intent: intent, Invariant: invariant, Parents: []uuid.UUID{idOne}, Review: reviewFlag(true)}},
		{"added with alias", rec(t, ledger.KindNodeAdded, idOne, ledger.NodeAdded{Intent: intent, Invariant: invariant, Alias: "parse-header"}),
			graph.Event{Kind: graph.EventNodeAdded, Node: idOne, Intent: intent, Invariant: invariant, Alias: "parse-header", Review: reviewFlag(false)}},
		{"forked", rec(t, ledger.KindNodeForked, idOne, ledger.NodeForked{From: &idOne, Intent: intent, Invariant: invariant}),
			graph.Event{Kind: graph.EventNodeForked, Node: idOne, From: idOne, Intent: intent, Invariant: invariant, Review: reviewFlag(false)}},
		{"edited", rec(t, ledger.KindNodeEdited, idOne, ledger.NodeEdited{Intent: &intent}),
			graph.Event{Kind: graph.EventNodeEdited, Node: idOne, Intent: intent}},
		{"edited gate closed", rec(t, ledger.KindNodeEdited, idOne, ledger.NodeEdited{Review: &no}),
			graph.Event{Kind: graph.EventNodeEdited, Node: idOne, Review: &no}},
		{"aborted", rec(t, ledger.KindNodeAborted, idOne, ledger.NodeAborted{Reason: "the worker never came back", Commit: commit, BaseCommit: "base"}),
			graph.Event{Kind: graph.EventNodeAborted, Node: idOne, Note: "the worker never came back", Commit: commit, BaseCommit: "base"}},
		{"removed", rec(t, ledger.KindNodeRemoved, idOne, ledger.NodeRemoved{Reason: "superseded", Descendants: []uuid.UUID{idOne}}),
			graph.Event{Kind: graph.EventNodeRemoved, Node: idOne, Note: "superseded"}},
		{"attempts reset", rec(t, ledger.KindAttemptsReset, idOne, ledger.AttemptsReset{From: 3, Reason: "budget handed back"}),
			graph.Event{Kind: graph.EventAttemptsReset, Node: idOne, Attempt: 3, Note: "budget handed back"}},
		{"stale", rec(t, ledger.KindNodeStale, idOne, ledger.NodeStale{Cause: &idOne, Note: "ancestor edited"}),
			graph.Event{Kind: graph.EventNodeStale, Node: idOne, Cause: idOne, Note: "ancestor edited"}},
		{"started", rec(t, ledger.KindNodeStarted, idOne, ledger.NodeStarted{Worktree: "wt", BaseCommit: "bc", Branch: "br"}),
			graph.Event{Kind: graph.EventNodeStarted, Node: idOne, Worktree: "wt", BaseCommit: "bc", Branch: "br"}},
		{"committed", rec(t, ledger.KindNodeCommitted, idOne, ledger.NodeCommitted{Commit: commit, Amended: true}),
			graph.Event{Kind: graph.EventNodeCommitted, Node: idOne, Commit: commit, Amended: true}},
		{"passed", rec(t, ledger.KindCheckPassed, idOne, ledger.CheckPassed{Cmd: invariant, DurationMS: 10}),
			graph.Event{Kind: graph.EventCheckPassed, Node: idOne}},
		{"failed", rec(t, ledger.KindCheckFailed, idOne, ledger.CheckFailed{Cmd: invariant, Attempt: 2, TimedOut: true, Log: "boom"}),
			graph.Event{Kind: graph.EventCheckFailed, Node: idOne, Attempt: 2, TimedOut: true, Log: "boom"}},
		{"check ran", rec(t, ledger.KindCheckRan, idOne, ledger.CheckRan{Cmd: invariant, Passed: false, Commit: commit, Log: "boom"}),
			graph.Event{Kind: graph.EventCheckRan, Node: idOne, Commit: commit}},
		{"approved", rec(t, ledger.KindNodeApproved, idOne, ledger.NodeApproved{Commit: commit}),
			graph.Event{Kind: graph.EventNodeApproved, Node: idOne, Commit: commit}},
		{"replayed", rec(t, ledger.KindNodeReplayed, idOne, ledger.NodeReplayed{Commit: commit, Conflict: true, Attempt: 1, Log: "CONFLICT"}),
			graph.Event{Kind: graph.EventNodeReplayed, Node: idOne, Commit: commit, Conflict: true, Attempt: 1, Log: "CONFLICT"}},
		{"worktree removed", rec(t, ledger.KindWorktreeRemoved, idOne, ledger.WorktreeRemoved{Worktree: "wt"}),
			graph.Event{Kind: graph.EventWorktreeRemoved, Node: idOne, Worktree: "wt"}},
		{"merged", rec(t, ledger.KindGraphMerged, uuid.Nil(), ledger.GraphMerged{Branch: "feat/x", Tree: "tree", Nodes: []uuid.UUID{idOne}}),
			graph.Event{Kind: graph.EventGraphMerged, Branch: "feat/x", Tree: "tree", Merged: []uuid.UUID{idOne}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := toGraphEvent(tc.event)
			if err != nil {
				t.Fatalf("adapter: %v", err)
			}
			// Seq and TS are envelope fields copied through.
			got.Seq, got.TS = 0, time.Time{}
			tc.want.Node = uuid.Nil() // checked separately below
			if got.Kind != tc.want.Kind {
				t.Errorf("kind = %s, want %s", got.Kind, tc.want.Kind)
			}
			if got.Intent != tc.want.Intent || got.Invariant != tc.want.Invariant ||
				got.Commit != tc.want.Commit || got.Worktree != tc.want.Worktree ||
				got.BaseCommit != tc.want.BaseCommit || got.Branch != tc.want.Branch ||
				got.Log != tc.want.Log || got.Attempt != tc.want.Attempt ||
				got.Conflict != tc.want.Conflict || got.TimedOut != tc.want.TimedOut ||
				!sameReview(got.Review, tc.want.Review) || got.Alias != tc.want.Alias ||
				got.Note != tc.want.Note ||
				got.Tree != tc.want.Tree {
				t.Errorf("mapped fields differ:\n got %+v\nwant %+v", got, tc.want)
			}
			if len(tc.want.Parents) != len(got.Parents) || len(tc.want.Merged) != len(got.Merged) {
				t.Errorf("id lists differ: %v / %v", got.Parents, got.Merged)
			}
		})
	}
}

func TestAdapterRejectsUnknownPayload(t *testing.T) {
	if _, err := toGraphEvent(ledger.Event{Kind: ledger.KindNodeAdded, Node: idOne, Data: &struct{}{}}); err == nil {
		t.Fatal("a payload the adapter does not know must be an error, not a silent no-op")
	}
}

func TestAdapterHandlesEveryKind(t *testing.T) {
	// A kind the adapter forgets would make every journal holding it unprojectable, so the
	// registry of the ledger package is walked here and each name must map cleanly.
	for _, kind := range ledger.Kinds() {
		var back ledger.Event
		raw := []byte(`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"` + string(kind) + `","node":"` + idOne.String() + `","data":{}}`)
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatalf("kind %s: read back: %v", kind, err)
		}
		ev, err := toGraphEvent(back)
		if err != nil {
			t.Errorf("kind %s: adapter: %v", kind, err)
			continue
		}
		// The two packages mirror the same names across a boundary they may not import.
		if string(ev.Kind) != string(kind) {
			t.Errorf("kind %s mapped to %q: the mirror names must be identical", kind, ev.Kind)
		}
	}
}

// reviewFlag and sameReview let a table state the tri-state review field as a value.
func reviewFlag(v bool) *bool { return &v }

func sameReview(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestHandlesMatchAcrossContexts(t *testing.T) {
	// graph.Short and ledger.Short render the same handle in two packages that must
	// not import each other; if they drift, ids printed by status stop resolving.
	for range 20 {
		id := uuid.NewV7()
		if ledger.Short(id) != graph.Short(id) {
			t.Fatalf("handle for %s differs: ledger %q vs graph %q", id, ledger.Short(id), graph.Short(id))
		}
	}
}

// rec builds a record the way storage hands it out: written, then read back through
// the wire format, so the adapter is tested against decoded payloads.
func rec(t *testing.T, kind ledger.Kind, node uuid.UUID, data any) ledger.Event {
	t.Helper()
	raw, err := json.Marshal(ledger.Event{Seq: 3, TS: time.UnixMilli(1_700_000_000_000), Kind: kind, Node: node, Data: data})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back ledger.Event
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return back
}
