package main

import (
	"fmt"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

// wp next is the command an agent calls to decide what to do. If it has to call wp status to learn
// how the graph counts out, the two answers are two snapshots of a stream that may have moved in
// between - and the cheaper command is the one that gets skipped.

func TestScenarioNextSelfContained(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	parent := addNode(t, c, "the parser", "test -f a.txt")
	addNode(t, c, "the keystore", "test -f c.txt", parent)
	addNode(t, c, "the wiring", "test -f m.txt")
	buildNode(t, c, parent, "a.txt", "one\n")

	next := c.json("--json", "next")
	status := c.json("--json", "status")

	// The fields that decide work, present in both, equal between them. "workable" is on the list on
	// purpose: both documents must hand back the same node objects, not one as nodes and once as
	// strings, because that is where a worker loop written against the other command crashes.
	for _, key := range []string{"summary", "counts", "workable", "workable_handles", "node_count",
		"base_commit", "applied", "merged", "journal", "contract", "stream", "stream_source", "needs_human"} {
		if _, present := next[key]; !present {
			t.Errorf("wp next --json has no %q", key)
			continue
		}
		if !equalJSON(next[key], status[key]) {
			t.Errorf("%q: next = %v, status = %v", key, next[key], status[key])
		}
	}

	// next still carries its own answer: the workable nodes with the action and the command.
	list, _ := next["nodes"].([]any)
	if len(list) == 0 {
		t.Fatal("no nodes listed by wp next")
	}
	first := list[0].(map[string]any)
	if first["action"] == "" || first["command"] == "" {
		t.Errorf("the first node has no action: %v", first)
	}
	if got := len(workableEntries(t, next["workable"])); got != len(list) {
		t.Errorf("workable = %d entries, nodes = %d, want the same set", got, len(list))
	}
	// The same objects, in the same order: ".workable" is the graph's answer, ".nodes" is this
	// command's, and a reader must not have to know which key to parse.
	if !equalJSON(next["workable"], next["nodes"]) {
		t.Errorf("workable and nodes are two different renderings of the same work")
	}
	// The count the header prints and the array agree.
	if next["count"] != float64(len(list)) {
		t.Errorf("count = %v, nodes = %d", next["count"], len(list))
	}
	if next["node_count"] != float64(3) {
		t.Errorf("node_count = %v, want the whole graph, not only the open work", next["node_count"])
	}
}

// equalJSON compares decoded values, which is enough for the shapes wp emits.
func equalJSON(a, b any) bool {
	left, lok := a.([]any)
	right, rok := b.([]any)
	if lok && rok {
		if len(left) != len(right) {
			return false
		}
		for i := range left {
			if !equalJSON(left[i], right[i]) {
				return false
			}
		}
		return true
	}
	leftMap, lmok := a.(map[string]any)
	rightMap, rmok := b.(map[string]any)
	if lmok && rmok {
		if len(leftMap) != len(rightMap) {
			return false
		}
		for key, value := range leftMap {
			other, ok := rightMap[key]
			if !ok || !equalJSON(value, other) {
				return false
			}
		}
		return true
	}
	return a == b
}

// workableEntries reads a ".workable" list as the node objects it must hold. A bare string is the
// regression this file exists for - "for n in doc[\"workable\"]: n[\"alias\"]" dies on it at the
// entry point of every agent loop - so it is named instead of panicking.
func workableEntries(t *testing.T, raw any) []map[string]any {
	t.Helper()
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf(".workable = %T, want an array", raw)
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		node, ok := item.(map[string]any)
		if !ok {
			t.Fatalf(".workable holds %T (%v), want node objects like .running does", item, item)
		}
		out = append(out, node)
	}
	return out
}

// TestScenarioNextWorkableIsObjects is the contract of the loop's first call: wp next hands back
// nodes, states the budget each node may still spend, and keeps the plain name list for the scripts
// that only ever wanted names.
func TestScenarioNextWorkableIsObjects(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "parse the token header", "go test ./auth -run TestParse")
	c.ok("add", "sign the header", "--invariant", "go test ./auth -run TestSign", "--as", "signer")
	addNode(t, c, "validate expiry", "go test ./auth -run TestExpiry", root)

	// One spent attempt, so the document has a budget to state: HEALING is workable, and the node a
	// worker is allowed to retry must say how often.
	c.ok("start", root)
	rootHandle := handleOf(t, c, root)
	id := uuid.MustParse(nodeFor(t, c, root)["id"].(string))
	mustRecord(t, c.journal("main"), ledger.KindCheckFailed, id,
		ledger.CheckFailed{Cmd: "go test", Attempt: 1, Log: "FAIL: header is empty"})

	doc := c.json("next", "--json")
	list := workableEntries(t, doc["workable"])
	if len(list) != 2 {
		t.Fatalf(".workable = %d entries, want the healing root and the aliased node", len(list))
	}
	byHandle := map[string]map[string]any{}
	for _, node := range list {
		for _, key := range []string{"id", "short", "alias", "handle", "status", "attempts",
			"attempts_left", "intent", "invariant", "command", "action"} {
			if _, ok := node[key]; !ok {
				t.Errorf(".workable entry has no %q: %v", key, node)
			}
		}
		byHandle[node["handle"].(string)] = node
		byHandle[node["id"].(string)] = node // a test holding the uuid finds the same entry
	}

	healing := byHandle[root]
	if healing == nil {
		t.Fatalf("the healing node is missing from .workable: %v", byHandle)
	}
	if healing["status"] != "HEALING" || healing["action"] != "heal" {
		t.Errorf("workable entry = %v/%v, want HEALING and the heal action",
			healing["status"], healing["action"])
	}
	if healing["attempts"] != float64(1) ||
		healing["attempts_left"] != float64(graph.MaxAttempts-1) {
		t.Errorf("budget = %v spent / %v left, want 1 spent and %d left",
			healing["attempts"], healing["attempts_left"], graph.MaxAttempts-1)
	}
	if healing["intent"] != "parse the token header" ||
		!strings.Contains(healing["invariant"].(string), "TestParse") ||
		healing["command"] != "wp inspect "+rootHandle+", fix, then wp verify "+rootHandle {
		t.Errorf("the entry must carry what the worker has to do: %v", healing)
	}

	fresh := byHandle["signer"]
	if fresh == nil {
		t.Fatalf("the aliased node is missing from .workable: %v", byHandle)
	}
	if fresh["alias"] != "signer" || fresh["handle"] != "signer" {
		t.Errorf("an aliased node is offered by its alias: %v / %v", fresh["alias"], fresh["handle"])
	}
	if fresh["attempts_left"] != float64(graph.MaxAttempts) {
		t.Errorf("attempts_left = %v, want the whole budget for a node that never failed",
			fresh["attempts_left"])
	}

	// .workable_handles is the string list for a script that only needs names: handles, in the order
	// of the objects, and nothing else.
	handles, ok := doc["workable_handles"].([]any)
	if !ok {
		t.Fatalf("workable_handles = %T, want an array of strings", doc["workable_handles"])
	}
	if len(handles) != len(list) {
		t.Fatalf("workable_handles = %v, want one name per workable node", handles)
	}
	for i, name := range handles {
		if _, isString := name.(string); !isString {
			t.Fatalf("workable_handles[%d] = %T, want the handle string", i, name)
		}
		if name != list[i]["handle"] {
			t.Errorf("workable_handles[%d] = %v, want %v", i, name, list[i]["handle"])
		}
	}

	// The human-readable form stays valid and states the same budget on every workable node.
	text := c.ok("next")
	if lines := strings.Count(text, "tries "); lines != len(list) {
		t.Errorf("wp next text states the budget on %d line(s), want one per workable node:\n%s",
			lines, text)
	}
	// Padding-independent: the marker carries both the spent count and what is left of it.
	if !strings.Contains(text, fmt.Sprintf("1/%d, %d left",
		graph.MaxAttempts, graph.MaxAttempts-1)) {
		t.Errorf("a healing node must show what it spent and what is left:\n%s", text)
	}
	if !strings.Contains(text, fmt.Sprintf("0/%d, %d left", graph.MaxAttempts, graph.MaxAttempts)) {
		t.Errorf("a fresh node must show the whole budget it may still spend:\n%s", text)
	}

	// A human may re-run an exhausted node: what is left of a spent budget is 0, never a negative
	// number an agent would read as permission.
	mustRecord(t, c.journal("main"), ledger.KindCheckFailed, id,
		ledger.CheckFailed{Cmd: "go test", Attempt: 4, Log: "re-run by hand, failing again"})
	blocked := nodeFor(t, c, root)
	if blocked["status"] != "BLOCKED" || blocked["attempts"] != float64(4) {
		t.Fatalf("after an over-budget re-run = %v/%v, want BLOCKED with 4 attempts spent",
			blocked["status"], blocked["attempts"])
	}
	if blocked["attempts_left"] != float64(0) {
		t.Errorf("attempts_left = %v, want 0 for an exhausted node", blocked["attempts_left"])
	}
	if len(workableEntries(t, c.json("next", "--json")["workable"])) != 1 {
		t.Error("a BLOCKED node must not be offered as work")
	}
}
