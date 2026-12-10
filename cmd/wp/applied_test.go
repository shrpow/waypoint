package main

import (
	"strings"
	"testing"
)

// The applied set is what tells an agent that a node's work is already in the branch or the index.
// Without it "wp rm" can describe a staged file as unapplied, and the next merge can take it away.

// appliedOf reads the one applied object every document now carries.
func appliedOf(doc map[string]any) map[string]any {
	m, _ := doc["applied"].(map[string]any)
	return m
}

func TestScenarioStatusReportsAppliedNodes(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "add the data file", "test -f a.txt")
	second := addNode(t, c, "add the other file", "test -f c.txt")
	buildNode(t, c, first, "a.txt", "hello\n")

	// One node verified, one still open: the merge is partial, and its content lands in the index.
	merged := c.json("--json", "merge", "--partial")
	if merged["staged"] != true || merged["partial"] != true {
		t.Fatalf("merge = %v, want an applied partial merge", merged)
	}
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); staged != "a.txt" {
		t.Fatalf("the index holds %q, want a.txt", staged)
	}

	status := c.json("--json", "status")
	if appliedOf(status)["state"] != "staged" {
		t.Errorf("applied.state = %v after the partial assembly, want staged",
			appliedOf(status)["state"])
	}
	nodes, _ := appliedOf(status)["nodes"].([]any)
	if len(nodes) != 1 || nodes[0] != handleOf(t, c, first) {
		t.Errorf("applied_nodes = %v, want the one merged node by its handle", appliedOf(status)["nodes"])
	}
	if appliedOf(status)["count"] != float64(1) {
		t.Errorf("applied_count = %v", appliedOf(status)["count"])
	}
	if tree, _ := appliedOf(status)["tree"].(string); len(tree) < 8 {
		t.Errorf("merged_tree = %q, want the staged assembly", tree)
	}

	// The node view carries the same fact, and omits it when it is false: an agent reads the field
	// as "this node's change is already out of my hands".
	view := nodeFor(t, c, first)
	if view["applied"] != true {
		t.Errorf("the merged node must report applied: %v", view)
	}
	if open := nodeFor(t, c, second); open["applied"] != nil {
		t.Errorf("an unmerged node must not carry the field: %v", open["applied"])
	}
	if inspected := c.json("--json", "inspect", first)["node"].(map[string]any); inspected["applied"] != true {
		t.Error("wp inspect must report the applied state too")
	}

	// The human header says it plainly, because a partially merged stream is the dangerous one.
	human := c.ok("status")
	if !strings.Contains(human, "1 node(s) applied to main, staged uncommitted") {
		t.Errorf("status header:\n%s", human)
	}

	// The honest next step after a partial merge: the human commits what wp staged. The applied set
	// must survive that, because it describes the stream, not the index.
	gitOut(t, c, "commit", "-qm", "apply the first node")
	buildNode(t, c, second, "c.txt", "there\n")
	c.ok("--json", "merge")
	after := c.json("--json", "status")
	if appliedOf(after)["count"] != float64(2) {
		t.Errorf("applied_count = %v, want both merges counted", appliedOf(after)["count"])
	}
	if after["merged"] != true || appliedOf(after)["state"] != "staged" {
		t.Errorf("merged = %v, applied.state = %v", after["merged"], appliedOf(after)["state"])
	}
}
