package ledger

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"
)

// ids are fixed so a broken marshal shows up as a diff, not as flakiness.
var (
	idA = uuid.MustParse("01a23e00-0000-7000-8000-0000000000a1")
	idB = uuid.MustParse("01a23e00-0000-7000-8000-0000000000b2")
	idC = uuid.MustParse("01a23e00-0000-7000-8000-0000000000c3")
)

func TestEventRoundTrip(t *testing.T) {
	intent := "parse the token header"
	invariant := "go test ./internal/auth -run TestTokenParse"
	edited := "parse the JWT header"
	yes, no := true, false

	tests := []struct {
		kind Kind
		node uuid.UUID
		data any
	}{
		{KindStreamCreated, uuid.Nil(), StreamCreated{Feature: "feat-auth", BaseCommit: "abc123"}},
		{KindNodeAdded, idA, NodeAdded{Intent: intent, Invariant: invariant, Parents: []uuid.UUID{idB}, Review: true}},
		{KindNodeAdded, idA, NodeAdded{Intent: intent, Invariant: invariant, Alias: "parse-jwt"}},
		{KindNodeForked, idB, NodeForked{From: &idA, Intent: intent, Invariant: invariant, Parents: []uuid.UUID{idC}}},
		{KindNodeEdited, idA, NodeEdited{Intent: &edited}},
		{KindNodeEdited, idA, NodeEdited{}},
		{KindNodeEdited, idA, NodeEdited{Review: &no}},
		{KindNodeEdited, idA, NodeEdited{Review: &yes}},
		{KindNodeStale, idC, NodeStale{Cause: &idA, Note: "ancestor edited"}},
		{KindNodeStarted, idA, NodeStarted{Worktree: ".waypoint/worktrees/feat/ab12", BaseCommit: "def456", Branch: "wp/feat/ab12"}},
		{KindNodeCommitted, idA, NodeCommitted{Commit: "deadbeef", Amended: true, Message: "wp: snapshot"}},
		{KindNodeAborted, idA, NodeAborted{Reason: "the worker never came back", Commit: "deadbeef", BaseCommit: "abc123"}},
		{KindNodeRemoved, idA, NodeRemoved{Reason: "superseded", Descendants: []uuid.UUID{idB, idC}}},
		{KindAttemptsReset, idA, AttemptsReset{From: 3, Reason: "budget handed back"}},
		{KindCheckPassed, idA, CheckPassed{Cmd: invariant, DurationMS: 1234}},
		{KindCheckFailed, idA, CheckFailed{Cmd: invariant, Attempt: 2, DurationMS: 900, TimedOut: true, Log: "--- FAIL"}},
		{KindNodeApproved, idA, NodeApproved{Commit: "deadbeef"}},
		{KindNodeReplayed, idA, NodeReplayed{Commit: "cafe1234", Conflict: true, Attempt: 1, Log: "CONFLICT"}},
		{KindWorktreeRemoved, idA, WorktreeRemoved{Worktree: ".waypoint/worktrees/feat/ab12"}},
		{KindGraphMerged, uuid.Nil(), GraphMerged{Branch: "feat/auth", Tree: "1234ab", Nodes: []uuid.UUID{idA, idB}}},
	}

	for _, tc := range tests {
		t.Run(string(tc.kind), func(t *testing.T) {
			raw, err := json.Marshal(Event{Seq: 7, TS: time.UnixMilli(1700000000123).UTC(), Kind: tc.kind, Node: tc.node, Data: tc.data})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if !strings.HasPrefix(string(raw), `{"v":1,"seq":7,`) {
				t.Errorf("unexpected envelope: %s", raw)
			}
			var back Event
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
			if back.Kind != tc.kind || back.Seq != 7 || back.Node != tc.node {
				t.Errorf("envelope differs: %+v", back)
			}
			if !back.TS.Equal(time.UnixMilli(1700000000123).UTC()) {
				t.Errorf("timestamp = %v, want the same instant", back.TS)
			}
			again, err := json.Marshal(back)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}
			if string(again) != string(raw) {
				t.Errorf("round trip changed the record:\n got %s\nwant %s", again, raw)
			}
		})
	}
}

func TestRegistryCoversEveryKind(t *testing.T) {
	kinds := Kinds()
	if len(kinds) == 0 {
		t.Fatal("the registry is empty")
	}
	for _, kind := range kinds {
		makePayload, ok := registry[kind]
		if !ok {
			t.Fatalf("kind %s has no payload constructor", kind)
		}
		payload := makePayload()
		if payloadTypes[kind] != payloadTypeOf(payload) {
			t.Errorf("kind %s: registry type and payloadTypes disagree", kind)
		}
		// A record of every kind must survive the wire.
		raw, err := json.Marshal(Event{Seq: 1, TS: now(), Kind: kind, Node: idA, Data: payload})
		if err != nil {
			t.Errorf("kind %s: marshal: %v", kind, err)
			continue
		}
		var back Event
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Errorf("kind %s: unmarshal: %v", kind, err)
			continue
		}
		if payloadTypeOf(back.Data) != payloadTypeOf(payload) {
			t.Errorf("kind %s: decoded payload %T, want %T", kind, back.Data, payload)
		}
	}
}

func TestMarshalRejectsMismatchedPayload(t *testing.T) {
	if _, err := json.Marshal(Event{Kind: KindNodeAdded, Node: idA, Data: CheckPassed{}}); err == nil {
		t.Fatal("expected an error when the payload does not match the kind")
	}
	if _, err := json.Marshal(Event{Kind: KindNodeAdded, Node: idA}); err == nil {
		t.Fatal("expected an error for a record without a payload")
	}
	if _, err := json.Marshal(Event{Kind: Kind("MADE_UP"), Node: idA, Data: NodeAdded{}}); err == nil {
		t.Fatal("expected an error for an unknown kind")
	}
}

func TestUnmarshalRejectsBadRecords(t *testing.T) {
	tests := []struct{ name, raw string }{
		{"wrong version", `{"v":99,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"NODE_ADDED","data":{}}`},
		{"unknown kind", `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"NOPE","data":{}}`},
		{"bad node id", `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"NODE_ADDED","node":"not-a-uuid","data":{}}`},
		{"bad payload", `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"NODE_ADDED","data":{"parents":["nope"]}}`},
		{"not an object", `["v"]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var e Event
			if err := json.Unmarshal([]byte(tc.raw), &e); err == nil {
				t.Fatalf("expected an error, got %+v", e)
			}
		})
	}
}

func TestCapLogKeepsTail(t *testing.T) {
	long := strings.Repeat("a", MaxLogBytes+5000)
	got := CapLog(long)
	if len(got) >= len(long) {
		t.Fatalf("CapLog did not shrink the output: %d bytes", len(got))
	}
	if !strings.HasPrefix(got, "[output truncated:") {
		t.Errorf("missing truncation marker: %.60s", got)
	}
	if !strings.HasSuffix(got, "a") {
		t.Error("the tail of the output must be preserved")
	}
	if !strings.Contains(got, "5000 of") {
		t.Errorf("the marker should state how much was dropped: %.80s", got)
	}
	if short := CapLog("fits"); short != "fits" {
		t.Errorf("CapLog of a small string = %q, want it unchanged", short)
	}
}

func TestCapLogDoesNotSplitUTF8(t *testing.T) {
	long := strings.Repeat("x", MaxLogBytes) + "го тест идёт дальше: OK\n"
	got := CapLog(long)
	if !strings.HasSuffix(got, "OK\n") {
		t.Fatalf("tail lost: %q", got[len(got)-40:])
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Error("truncation produced an invalid UTF-8 sequence")
	}
}

func TestShortHandleIsTheRandomTail(t *testing.T) {
	// UUIDv7 begins with a millisecond timestamp: the head cannot identify a node
	// created in the same run, the tail can.
	const burst = 200
	seen := map[string]uuid.UUID{}
	headSeen := map[string]int{}
	for range burst {
		id := uuid.NewV7()
		short := Short(id)
		if len(short) != 8 {
			t.Fatalf("Short(%s) = %q, want 8 characters", id, short)
		}
		if other, dup := seen[short]; dup {
			t.Fatalf("handle %q names both %s and %s", short, other, id)
		}
		seen[short] = id
		headSeen[strings.ReplaceAll(id.String(), "-", "")[:8]]++
	}
	if len(headSeen) > burst/4 {
		t.Logf("heads did not collide as expected: %d distinct of %d", len(headSeen), burst)
	}
}

func TestShortOfNilAndHasNode(t *testing.T) {
	e := Event{Kind: KindStreamCreated, Data: StreamCreated{Feature: "f"}}
	if e.HasNode() {
		t.Error("a stream record must not carry a node id")
	}
	if got := Short(uuid.Nil()); got != "00000000" {
		t.Errorf("Short(nil) = %q", got)
	}
}

// payloadTypeOf names a payload type for the registry consistency checks.
func payloadTypeOf(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	if t.Kind() != reflect.Pointer {
		t = reflect.PointerTo(t)
	}
	return t
}
