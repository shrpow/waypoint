package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A GRAPH_MERGED record proves that an assembly happened. It says nothing about where that work is
// now - the developer may have committed it, dropped it, or built on top of it - and reading the
// record as the fact is how 'wp status' warned for hours about "staged uncommitted" work that had
// long been committed. These tests pin the replacement: one object, computed from the repository.

func TestScenarioAppliedObjectShape(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	landed := addNode(t, c, "add the data file", "test -f a.txt")
	addNode(t, c, "add the other file", "test -f b.txt")
	buildNode(t, c, landed, "a.txt", "hello\n")

	c.ok("merge", "--partial", "--yes")
	status := c.json("--json", "status")
	applied := appliedOf(status)
	if applied == nil {
		t.Fatalf("status has no applied object: %v", status)
	}
	if applied["state"] != "staged" {
		t.Errorf("state = %v, want staged: the assembly is in the index and not in HEAD", applied["state"])
	}
	if applied["count"] != float64(1) || applied["branch"] != "main" {
		t.Errorf("applied = %v, want one node landed on main", applied)
	}
	if nodes, _ := applied["nodes"].([]any); len(nodes) != 1 || nodes[0] != handleOf(t, c, landed) {
		t.Errorf("nodes = %v, want the landed node by handle", applied["nodes"])
	}
	if tree, _ := applied["tree"].(string); len(tree) < 8 {
		t.Errorf("tree = %q, want the assembled tree", tree)
	}
	if stat, ok := applied["stat"].(map[string]any); !ok || stat["files"] == nil {
		t.Errorf("stat = %v, want the measurement of what landed", applied["stat"])
	}

	// The collapse is the point: five top-level keys rendered from three call sites were free to
	// disagree, so none of them may survive next to the object.
	for _, gone := range []string{"applied_nodes", "applied_count", "merged_tree", "merged_stat", "partial"} {
		if _, present := status[gone]; present {
			t.Errorf("wp status --json still carries %q: two sources of one fact", gone)
		}
	}
	for _, doc := range []map[string]any{c.json("--json", "next"), c.json("--json", "graph")} {
		if appliedOf(doc) == nil {
			t.Error("every document that reports the stream must carry the same applied object")
		}
		for _, gone := range []string{"applied_nodes", "applied_count", "merged_tree", "merged_stat"} {
			if _, present := doc[gone]; present {
				t.Errorf("the retired key %q is still emitted", gone)
			}
		}
	}
}

func TestScenarioCommittedAssemblyIsNotWarnedAbout(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "add the data file", "test -f a.txt")
	open := addNode(t, c, "a step nobody took", "test -f b.txt")
	_ = open // the graph is unfinished: this is what makes the assembly partial
	buildNode(t, c, node, "a.txt", "hello\n")
	c.ok("merge", "--partial", "--yes")
	if got := appliedOf(c.json("--json", "status"))["state"]; got != "staged" {
		t.Fatalf("before the commit: state = %v, want staged", got)
	}

	// The developer does the thing wp always asked for: commit the staged change. From this moment
	// there is no loss to warn about, and a report that keeps warning teaches the reader that the
	// warnings are decoration.
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "land the applied work")

	status := c.json("--json", "status")
	if got := appliedOf(status)["state"]; got != "committed" {
		t.Errorf("state = %v after the commit, want committed", got)
	}
	human := c.ok("status")
	if strings.Contains(human, "staged uncommitted") || strings.Contains(human, "uncommitted") {
		t.Errorf("a committed assembly must not be reported as a risk:\n%s", human)
	}
	if !strings.Contains(human, "committed") {
		t.Errorf("the header must say where the work is:\n%s", human)
	}
	// The node is still known to have landed: the applied set is not a warning, it is a fact about
	// the graph that wp rm needs.
	if appliedOf(status)["count"] != float64(1) {
		t.Errorf("count = %v, want the landed node still accounted for", appliedOf(status)["count"])
	}
}

func TestScenarioSupersededPointsToDiff(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "add the data file", "test -f a.txt")
	open := addNode(t, c, "a step nobody took", "test -f b.txt")
	_ = open // the graph is unfinished: this is what makes the assembly partial
	buildNode(t, c, node, "a.txt", "hello\n")
	c.ok("merge", "--partial", "--yes")
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "land the applied work")

	// A commit that only adds files of its own does not undo the landed work, and the state must not
	// claim otherwise: the check is bounded to the paths the assembly wrote, not to whole trees.
	if err := os.WriteFile(filepath.Join(c.dir, "later.txt"), []byte("someone else's work\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitOut(t, c, "add", "later.txt")
	gitOut(t, c, "commit", "-qm", "work the stream never made")
	if got := appliedOf(c.json("--json", "status"))["state"]; got != "committed" {
		t.Fatalf("unrelated work on top of a landed change = %v, want committed", got)
	}

	// Now the work itself is taken back. This is the case the word exists for: the files the
	// assembly landed no longer match the branch, so the plan is neither staged nor kept.
	if err := os.Remove(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Fatalf("remove the landed file: %v", err)
	}
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "revert the landed file")

	status := c.json("--json", "status")
	if got := appliedOf(status)["state"]; got != "superseded" {
		t.Errorf("state = %v, want superseded", got)
	}
	human := c.ok("status")
	if !strings.Contains(human, "the branch has moved on") {
		t.Errorf("the header must say the branch moved:\n%s", human)
	}
	// It must also say where to look, and count nothing itself: wp status stays a cheap read.
	if !strings.Contains(human, "wp diff --applied") {
		t.Errorf("the report must name the command that does the heavy comparison:\n%s", human)
	}
	if strings.Contains(human, "staged uncommitted") {
		t.Errorf("a moved branch is not a staged assembly:\n%s", human)
	}
}

// TestScenarioAppliedStateWords pins the consequences of the state outside the header: the facts
// that decide whether a branch is free, and the words a refusal is allowed to use, must come from
// the repository as it is now.
func TestScenarioAppliedStateWords(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	landed := addNode(t, c, "add the data file", "test -f a.txt")
	addNode(t, c, "a step nobody took", "test -f b.txt")
	buildNode(t, c, landed, "a.txt", "hello\n")
	c.ok("merge", "--partial", "--yes")

	// While the assembly sits in the index, the branch carries half-landed work and a new stream
	// would take the branch away from it.
	if code, _, stderr := c.run("--json", "stream", "new", "next-plan"); code != exitUser ||
		!strings.Contains(stderr, "staged") {
		t.Fatalf("a staged assembly must block a new stream and say why: %d\n%s", code, stderr)
	}

	// The developer commits what wp landed. The branch now holds finished history, not pending loss,
	// so planning the next stream here is legitimate - and the old code refused it forever.
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "land the applied work")
	c.ok("stream", "new", "next-plan")

	// The report is read on the stream that landed the work, not on the new one that took the branch.
	human := c.ok("status", "-s", "main")
	if got := appliedOf(c.json("--json", "status", "-s", "main"))["state"]; got != "committed" {
		t.Errorf("after the commit: state = %v, want committed", got)
	}
	if strings.Contains(human, "uncommitted") {
		t.Errorf("a committed assembly must not be described as pending work:\n%s", human)
	}
	if !strings.Contains(human, "committed") {
		t.Errorf("the report must name the state it computed:\n%s", human)
	}
}
