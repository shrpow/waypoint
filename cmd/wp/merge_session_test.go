package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A conflicted merge used to be a dead end: the assembly was thrown away, the hint told a person
// to re-describe nodes that were already VERIFIED, and the only way forward was to start over and
// hope. The session makes a conflict a state: the markers stay in the working tree, the step is
// named, --continue resumes from the resolution and --abort takes everything back.

// conflictFixture builds the shape the session exists for: two siblings of one root, each
// rewriting the same file, both verified, and a merge that dies on the second one.
func conflictFixture(t *testing.T) *harness {
	t.Helper()
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "the shared config", "test -f config.txt")
	sb := strings.TrimSpace(c.ok("start", root))
	if err := os.WriteFile(filepath.Join(sb, "config.txt"), []byte("shared\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", root)
	left := addNode(t, c, "rewrite the shared config", "test -f config.txt", root)
	right := addNode(t, c, "rewrite the config too", "test -f config.txt", root)
	sbl := strings.TrimSpace(c.ok("start", left))
	if err := os.WriteFile(filepath.Join(sbl, "config.txt"), []byte("from the left node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", left)
	sbr := strings.TrimSpace(c.ok("start", right))
	if err := os.WriteFile(filepath.Join(sbr, "config.txt"), []byte("from the right node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", right)
	return c
}

// TestScenarioMergeContinueAfterConflict pins the resume: the conflict leaves markers and a
// session, the resolution is committed as the step that died, and the assembly finishes with an
// honest GRAPH_MERGED - the same guards, records and cleanup as a first attempt.
func TestScenarioMergeContinueAfterConflict(t *testing.T) {
	c := conflictFixture(t)

	code, _, stderr := c.run("merge")
	if code != exitUser {
		t.Fatalf("a conflicting merge must fail, got exit %d\n%s", code, stderr)
	}
	// The shared root folds into the first sibling: the chain is the two siblings.
	if !strings.Contains(stderr, "step 2/2") {
		t.Errorf("the conflict must name its step:\n%s", stderr)
	}
	// The session exists: the file and the ref.
	sessPath := filepath.Join(c.dir, dirName, "merge", "main.json")
	if _, err := os.Stat(sessPath); err != nil {
		t.Fatalf("the merge session file is missing: %v", err)
	}
	if !refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the merge session ref is missing")
	}
	// The markers are in the working tree: the conflict is where a person can resolve it.
	body, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil {
		t.Fatalf("config.txt: %v", err)
	}
	if !strings.Contains(string(body), "<<<<<<<") {
		t.Errorf("the working tree must carry the markers:\n%s", body)
	}

	// A --continue before the resolution is refused: the markers are still there.
	code, _, stderr = c.run("merge", "--continue")
	if code != exitUser || !strings.Contains(stderr, "conflict markers") {
		t.Errorf("--continue with markers must refuse: code %d\n%s", code, stderr)
	}

	// Resolve, stage, continue.
	if err := os.WriteFile(filepath.Join(c.dir, "config.txt"), []byte("resolved by a person\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, c.dir, "add", "config.txt")
	code, stdout, stderr := c.run("merge", "--continue")
	if code != exitOK {
		t.Fatalf("--continue must finish the assembly: code %d\n%s\n%s", code, stdout, stderr)
	}
	// The session is closed: file and ref are history, not state.
	if _, err := os.Stat(sessPath); !os.IsNotExist(err) {
		t.Errorf("the session file must be gone after the assembly finished: %v", err)
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the session ref must be gone after the assembly finished")
	}
	// The staged content is the resolution, and the journal tells the truth about it.
	staged := strings.TrimSpace(gitIn(t, c.dir, "show", ":config.txt"))
	if staged != "resolved by a person" {
		t.Errorf("staged config.txt = %q, want the resolution", staged)
	}
	archived := archivedJournal(t, c, "main")
	if n := archivedKinds(t, c, "main")[ledger.KindGraphMerged]; n != 1 {
		t.Errorf("archived journal has %d GRAPH_MERGED, want exactly one:\n%s", n, archived)
	}
}

// TestScenarioMergeAbortRestoresIndex pins the take-back: the index and the working tree go back
// to what they were, the session goes away, and the stream is as it was.
func TestScenarioMergeAbortRestoresIndex(t *testing.T) {
	c := conflictFixture(t)

	// The index before the merge: clean, at HEAD.
	before := strings.TrimSpace(gitIn(t, c.dir, "write-tree"))

	code, _, stderr := c.run("merge")
	if code != exitUser {
		t.Fatalf("a conflicting merge must fail, got exit %d\n%s", code, stderr)
	}

	code, stdout, stderr := c.run("merge", "--abort")
	if code != exitOK {
		t.Fatalf("--abort must succeed: code %d\n%s\n%s", code, stdout, stderr)
	}
	// The index is back where the session started.
	after := strings.TrimSpace(gitIn(t, c.dir, "write-tree"))
	if after != before {
		t.Errorf("index = %s, want the pre-merge %s", after, before)
	}
	// The working tree lost the markers with the conflict: config.txt is not there at all, because
	// the pre-merge index never had it.
	if _, err := os.Stat(filepath.Join(c.dir, "config.txt")); !os.IsNotExist(err) {
		t.Errorf("the conflicted file must be gone from the working tree: %v", err)
	}
	// The session is gone: file and ref.
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "merge", "main.json")); !os.IsNotExist(err) {
		t.Errorf("the session file must be gone after abort: %v", err)
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the session ref must be gone after abort")
	}
	// The journal never claimed an assembly: no GRAPH_MERGED, and the stream is still open.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindGraphMerged] != 0 {
		t.Errorf("journal = %v, an abort must not close the merge", kinds)
	}
	if !strings.Contains(stdout, "aborted") {
		t.Errorf("the report must say what happened:\n%s", stdout)
	}
}
