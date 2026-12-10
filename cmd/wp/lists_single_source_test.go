package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/graph"
)

// Three sections of one report described the same nodes from three traversals. Nothing forced them
// to agree, so a node could be listed as workable in one section and held in another. These tests pin
// the single classification: the renderers read the same walk, and the lists cannot contradict.

func TestListsComeFromOneWalk(t *testing.T) {
	raw, err := os.ReadFile("output.go")
	if err != nil {
		t.Fatalf("read the report renderer: %v", err)
	}
	text := string(raw)

	// The renderers must go through the classification, not through the graph themselves.
	for _, fn := range []string{"workableNodes", "workableHandles", "unfinishedNodes", "needsHuman"} {
		start := strings.Index(text, "func "+fn+"(")
		if start < 0 {
			t.Fatalf("%s is gone from the renderer", fn)
		}
		end := strings.Index(text[start:], "\n}\n")
		body := text[start : start+end]
		if !strings.Contains(body, "nodeStates(s)") {
			t.Errorf("%s does not read the single walk", fn)
		}
		for _, direct := range []string{"s.graph.Workable()", "s.graph.Pending()"} {
			if strings.Contains(body, direct) {
				t.Errorf("%s traverses the graph directly with %s", fn, direct)
			}
		}
	}
	// The classification itself is the only place that walks for these lists.
	start := strings.Index(text, "func nodeStates(")
	if start < 0 {
		t.Fatal("nodeStates is missing")
	}
	if !strings.Contains(text[start:start+2500], "s.graph.Nodes()") {
		t.Error("nodeStates does not walk the graph")
	}
}

func TestScenarioListsAgree(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// One graph holding every interesting state at once.
	ready := addNode(t, c, "ready step", "test -f a.txt")
	addNode(t, c, "step after ready", "test -f b.txt", ready)
	// The gate can only be taken after its parent is proved, so the parent is built first and the
	// ready node ends up as the one a human must clear.
	buildNode(t, c, ready, "a.txt", "a\n")
	gated := c.json("add", "--json", "gated step", "--invariant", "test -f c.txt",
		"--after", ready, "--review")["node"].(map[string]any)["id"].(string)
	proved := addNode(t, c, "proved step", "test -f d.txt")
	buildNode(t, c, proved, "d.txt", "d\n")
	running := addNode(t, c, "claimed step", "test -f e.txt", proved)
	c.ok("start", running)
	sb := strings.TrimSpace(c.ok("start", gated))
	if err := writeInto(t, sb, "c.txt", "g\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", gated)

	doc := c.json("--json", "status")
	workable := stringSet(doc["workable_handles"])
	human := handleSet(doc["needs_human"])
	unfinished := handleSet(doc["unfinished"])

	// A node is never both offered as work and waiting on a human.
	for h := range human {
		if workable[h] {
			t.Errorf("%s is both workable and needs a human", h)
		}
	}
	// needs_human is a subset of unfinished, with the same status strings.
	for h := range human {
		if !unfinished[h] {
			t.Errorf("%s needs a human but is missing from unfinished", h)
		}
	}
	statuses := statusOfNode(doc)
	for h, st := range statuses {
		if st == "REVIEW" || st == "BLOCKED" {
			if !human[h] {
				t.Errorf("%s is %s but no section asks a human for it", h, st)
			}
		}
		if graph.Workable(graph.Status(st)) && !workable[h] {
			t.Errorf("%s is %s but missing from workable_handles", h, st)
		}
	}

	// The classes in the document match the sections rather than restating them independently.
	for _, item := range asList(doc["unfinished"]) {
		row, _ := item.(map[string]any)
		class, _ := row["class"].(string)
		h, _ := row["handle"].(string)
		switch class {
		case "workable":
			if !workable[h] {
				t.Errorf("%s classed %s but not listed workable", h, class)
			}
		case "human":
			if !human[h] {
				t.Errorf("%s classed %s but not listed needs_human", h, class)
			}
		case "waiting":
			if workable[h] || human[h] {
				t.Errorf("%s classed waiting but appears in an actionable list", h)
			}
		default:
			t.Errorf("%s carries an unknown class %q", h, class)
		}
	}
}

// writeInto puts a file inside a sandbox.
func writeInto(t *testing.T, dir, name, body string) error {
	t.Helper()
	return os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
}

// stringSet reads a JSON list of strings as a set.
func stringSet(value any) map[string]bool {
	out := map[string]bool{}
	list, _ := value.([]any)
	for _, item := range list {
		if s, ok := item.(string); ok {
			out[s] = true
		}
	}
	return out
}

// handleSet reads a JSON list of objects as the set of their handles.
func handleSet(value any) map[string]bool {
	out := map[string]bool{}
	for _, item := range asList(value) {
		row, _ := item.(map[string]any)
		if h, ok := row["handle"].(string); ok {
			out[h] = true
		}
	}
	return out
}

// asList returns a JSON array or nothing.
func asList(value any) []any {
	list, _ := value.([]any)
	return list
}

// statusOfNode maps every node handle in a status document to its reported state.
func statusOfNode(doc map[string]any) map[string]string {
	out := map[string]string{}
	for _, item := range asList(doc["nodes"]) {
		row, _ := item.(map[string]any)
		h, _ := row["handle"].(string)
		st, _ := row["status"].(string)
		out[h] = st
	}
	return out
}
