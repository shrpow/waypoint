package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// The assembly is a session, not a moment. Before 0.4.0 a conflict in the middle of a merge of ten
// nodes said "a conflict happened" and threw the whole assembly away: the developer had to start
// over, and the node that conflicted could not be re-described because it was already VERIFIED.
// The session record and the numbered step are what make a conflict resumable.

// TestScenarioMergeRecordsSteps pins the session: the record opens it with the nodes in order, the
// ref marks it while the assembly runs, and a conflict says which step it died on.
func TestScenarioMergeRecordsSteps(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	a := addNode(t, c, "add the parser", "test -f parser.go")
	b := addNode(t, c, "add the keystore", "test -f keystore.go")
	cc := addNode(t, c, "wire parser to keystore", "test -f parser.go && test -f keystore.go && test -f wire.go", a, b)
	buildNode(t, c, a, "parser.go", "package parser\n")
	buildNode(t, c, b, "keystore.go", "package keystore\n")
	buildNode(t, c, cc, "wire.go", "package wire\n")

	c.ok("merge", "--json")

	// The journal opened the session with the nodes in the order the assembly takes them. A full
	// merge archives the journal, so the count reads the archive.
	archived := archivedJournal(t, c, "main")
	if n := archivedKinds(t, c, "main")[ledger.KindMergeStarted]; n != 1 {
		t.Fatalf("archived journal has %d MERGE_STARTED, want exactly one:\n%s", n, archived)
	}
	if n := archivedKinds(t, c, "main")[ledger.KindGraphMerged]; n != 1 {
		t.Errorf("archived journal has %d GRAPH_MERGED, want the assembly itself recorded", n)
	}
	// The session is closed when the assembly finished: the ref is history, not state.
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Errorf("a finished merge must drop the session ref")
	}

	// A conflict in the middle of the assembly says which step it died on, and leaves the session
	// open: the ref is still there, because the answer is "resume here", not "start over".
	c2 := newGoProject(t)
	c2.ok("init")
	// Two siblings of one root, each rewriting the same file: the assembly dies on the second one,
	// and the death has to carry its step number.
	root := addNode(t, c2, "the shared config", "test -f config.txt")
	sbr0 := strings.TrimSpace(c2.ok("start", root))
	if err := os.WriteFile(filepath.Join(sbr0, "config.txt"), []byte("shared\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c2.ok("verify", root)
	left := addNode(t, c2, "rewrite the shared config", "test -f config.txt", root)
	right := addNode(t, c2, "rewrite the config too", "test -f config.txt", root)
	sbl := strings.TrimSpace(c2.ok("start", left))
	if err := os.WriteFile(filepath.Join(sbl, "config.txt"), []byte("from the left node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c2.ok("verify", left)
	sbr := strings.TrimSpace(c2.ok("start", right))
	if err := os.WriteFile(filepath.Join(sbr, "config.txt"), []byte("from the right node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c2.ok("verify", right)

	code, _, stderr := c2.run("--json", "merge")
	if code != exitUser {
		t.Fatalf("a conflicting merge must fail, got exit %d\n%s", code, stderr)
	}
	// The shared root is folded into the first sibling: the chain is the two siblings, and the
	// conflict dies on the second one - step 2 of 2, which is the work the assembly actually does.
	if !strings.Contains(stderr, "step 2/2") {
		t.Errorf("the conflict must name its step (2 of 2):\n%s", stderr)
	}
	if !refExists(t, c2.dir, "refs/wp/merge/main") {
		t.Errorf("a conflicted merge must leave the session open")
	}
	kinds2 := journalKinds(t, c2, "main")
	if kinds2[ledger.KindMergeStarted] != 1 {
		t.Errorf("journal = %v, want the session opened before the conflict", kinds2)
	}
	if kinds2[ledger.KindGraphMerged] != 0 {
		t.Errorf("journal = %v, a conflict must not close the session", kinds2)
	}
}

// archivedJournal reads the archived journal of a stream: a full merge moves it out of streams/.
func archivedJournal(t *testing.T, c *harness, feature string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.dir, dirName, "archive", feature+".jsonl"))
	if err != nil {
		t.Fatalf("read the archived journal: %v", err)
	}
	return string(raw)
}

// refExists reports whether a ref is in the repository, without failing the test when it is not.
func refExists(t *testing.T, dir, ref string) bool {
	t.Helper()
	_, err := runIn(dir, nil, "git", "rev-parse", "--verify", ref).combined(t)
	return err == nil
}
