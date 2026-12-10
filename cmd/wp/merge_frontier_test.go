package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A join's snapshot already holds its parents' merged state: the base of a multi-parent node is
// the merged tree of its parents. Merging the parents again is work the graph has done - and work
// that can collide a second time on a merge the join already carries. The assembly takes the
// frontier: the maximal verified nodes, and the covered ones are folded into them, with a report
// that says so, because a merge that silently skipped a node would lie about what went in.
//
// The fold is not a cover-up: a conflict between two maximal nodes is still a conflict, and the
// session of 'wp merge --continue' is what answers it.

// frontierFixture builds the shape the frontier folds: two parallel parents over disjoint files
// and a join whose snapshot carries their merged state plus its own change.
func frontierFixture(t *testing.T) (*harness, string, string, string) {
	t.Helper()
	c := newGoProject(t)
	c.ok("init")
	p1 := addNode(t, c, "the parser file", "test -f parser.go")
	sb1 := strings.TrimSpace(c.ok("start", p1))
	if err := os.WriteFile(filepath.Join(sb1, "parser.go"), []byte("package parser\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", p1)
	p2 := addNode(t, c, "the keystore file", "test -f keystore.go")
	sb2 := strings.TrimSpace(c.ok("start", p2))
	if err := os.WriteFile(filepath.Join(sb2, "keystore.go"), []byte("package keystore\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", p2)
	// The join is cut from the merged tree of its parents: both files arrive in its sandbox, and
	// the join adds the wiring on top.
	join := addNode(t, c, "the join wires them", "test -f wire.go", p1, p2)
	sbj := strings.TrimSpace(c.ok("start", join))
	for _, f := range []string{"parser.go", "keystore.go"} {
		if _, err := os.Stat(filepath.Join(sbj, f)); err != nil {
			t.Fatalf("the join sandbox must carry the merged base (%s): %v", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(sbj, "wire.go"), []byte("package wire\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", join)
	return c, handleOf(t, c, p1), handleOf(t, c, p2), handleOf(t, c, join)
}

// TestScenarioMergeFoldsIntoJoin pins the assembly: the join carries the parents' state, the
// assembly takes the frontier, the parents are folded, and every file of the stream is staged.
func TestScenarioMergeFoldsIntoJoin(t *testing.T) {
	c, p1H, p2H, joinH := frontierFixture(t)

	code, stdout, stderr := c.run("merge")
	if code != exitOK {
		t.Fatalf("the merge of parents and their join must succeed: code %d\n%s\n%s", code, stdout, stderr)
	}
	// The fold is reported: a merge that silently skipped the parents would lie about the change.
	if !strings.Contains(stdout, "folded: "+p1H+" into "+joinH) {
		t.Errorf("the report must name the first fold:\n%s", stdout)
	}
	if !strings.Contains(stdout, "folded: "+p2H+" into "+joinH) {
		t.Errorf("the report must name the second fold:\n%s", stdout)
	}
	// Every file of the stream is staged: the fold changed the route, not the result.
	for _, f := range []string{"parser.go", "keystore.go", "wire.go"} {
		if _, err := os.Stat(filepath.Join(c.dir, f)); err != nil {
			t.Errorf("the staged change must carry %s: %v", f, err)
		}
	}
	staged := strings.TrimSpace(gitIn(t, c.dir, "diff", "--cached", "--name-only"))
	for _, f := range []string{"parser.go", "keystore.go", "wire.go"} {
		if !strings.Contains(staged, f) {
			t.Errorf("staged change lacks %s:\n%s", f, staged)
		}
	}
	// The session opened on the frontier alone: one step, the join.
	archived := archivedJournal(t, c, "main")
	if n := archivedKinds(t, c, "main")[ledger.KindMergeStarted]; n != 1 {
		t.Fatalf("archived journal has %d MERGE_STARTED, want exactly one", n)
	}
	if !strings.Contains(archived, `"steps":1`) {
		t.Errorf("the session must open on the frontier (1 step), not the whole graph:\n%s", archived)
	}
	// GRAPH_MERGED still names the whole stream: the folded nodes are in the branch.
	if !strings.Contains(archived, p1H) || !strings.Contains(archived, joinH) {
		t.Errorf("GRAPH_MERGED must name the folded nodes too:\n%s", archived)
	}
}

// TestScenarioMergeFrontierReport pins the preview: the fold is visible before the merge is
// typed, in the text and in the document.
func TestScenarioMergeFrontierReport(t *testing.T) {
	c, p1H, _, joinH := frontierFixture(t)

	text := c.ok("merge", "--dry-run")
	if !strings.Contains(text, "folded: "+p1H+" into "+joinH) {
		t.Errorf("the preview must name the fold:\n%s", text)
	}
	doc := c.json("merge", "--dry-run", "--json")
	folded, _ := doc["folded"].([]any)
	if len(folded) != 2 {
		t.Fatalf("folded = %v, want the two parents", doc["folded"])
	}
	entry := folded[0].(map[string]any)
	if entry["handle"] != p1H || entry["into"] != joinH {
		t.Errorf("folded[0] = %v, want %s into %s", entry, p1H, joinH)
	}
}
