package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// A session that lives only in a scratch file is a session that can be lost. The journal already
// states the plan of an assembly - which nodes, from which base, how many steps, and what the index
// looked like before - so the file is demoted to a cache of the conflict, and losing it must not
// strand staged work or make 'wp merge --abort' the only exit.

func TestScenarioMergeResumeReadsTheJournalPlan(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// Two siblings rewriting the same lines: the assembly dies on the second one.
	root := addNode(t, c, "the shared config", "test -f config.txt")
	buildNode(t, c, root, "config.txt", "shared\n")
	left := addNode(t, c, "rewrite from the left", "test -f config.txt", root)
	sbl := strings.TrimSpace(c.ok("start", left))
	if err := os.WriteFile(filepath.Join(sbl, "config.txt"), []byte("from the left\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", left)
	right := addNode(t, c, "rewrite from the right", "test -f config.txt", root)
	sbr := strings.TrimSpace(c.ok("start", right))
	if err := os.WriteFile(filepath.Join(sbr, "config.txt"), []byte("from the right\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", right)

	if code, _, stderr := c.run("merge"); code == exitOK {
		t.Fatalf("the assembly must conflict: %s", stderr)
	}
	file := sessionFilePath(t, c, "main")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("a conflict must leave a session file: %v", err)
	}
	if !refExists(t, c.dir, "refs/wp/merge/main") {
		t.Fatal("a conflict must leave the session ref")
	}

	// The cache is destroyed. The decision it recorded is still in the journal, and git still knows
	// which paths are unmerged.
	if err := os.Remove(file); err != nil {
		t.Fatalf("remove the session file: %v", err)
	}

	// Resolving by hand, then continuing, works exactly as it did with the file present.
	resolved := filepath.Join(c.dir, "config.txt")
	if err := os.WriteFile(resolved, []byte("from the left, then the right\n"), 0o644); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	gitOut(t, c, "add", "config.txt")

	c.ok("merge", "--continue")
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); !strings.Contains(staged, "config.txt") {
		t.Errorf("the resumed assembly staged %q, want config.txt", staged)
	}
	if got := gitOut(t, c, "show", ":config.txt"); !strings.Contains(got, "from the left, then the right") {
		t.Errorf("the resolution was lost by the resume:\n%s", got)
	}
	// A completed merge archives its journal, so the records are read where they live now.
	body := archivedJournal(t, c, "main")
	if n := archivedKinds(t, c, "main")[ledger.KindMergeStarted]; n != 1 {
		t.Errorf("the archive holds %d MERGE_STARTED, want the session opened once:\n%s", n, body)
	}
	if n := archivedKinds(t, c, "main")[ledger.KindGraphMerged]; n != 1 {
		t.Errorf("the archive holds %d GRAPH_MERGED, want the resumed assembly recorded:\n%s", n, body)
	}
}

func TestScenarioMergeAbortSurvivesTheLostFile(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "the shared config", "test -f config.txt")
	buildNode(t, c, root, "config.txt", "shared\n")
	left := addNode(t, c, "rewrite from the left", "test -f config.txt", root)
	sbl := strings.TrimSpace(c.ok("start", left))
	if err := os.WriteFile(filepath.Join(sbl, "config.txt"), []byte("from the left\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", left)
	right := addNode(t, c, "rewrite from the right", "test -f config.txt", root)
	sbr := strings.TrimSpace(c.ok("start", right))
	if err := os.WriteFile(filepath.Join(sbr, "config.txt"), []byte("from the right\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", right)

	indexBefore := strings.TrimSpace(gitOut(t, c, "write-tree"))
	if code, _, _ := c.run("merge"); code == exitOK {
		t.Fatal("the assembly must conflict")
	}
	if err := os.Remove(sessionFilePath(t, c, "main")); err != nil {
		t.Fatalf("remove the session file: %v", err)
	}

	// The way out still exists: the index goes back to what it was, the ref is dropped, and the
	// journal says the session was taken back rather than leaving it open forever.
	out := c.json("--json", "merge", "--abort")
	if out["aborted"] != true {
		t.Fatalf("abort without the cache file = %v", out)
	}
	if got := strings.TrimSpace(gitOut(t, c, "write-tree")); got != indexBefore {
		t.Errorf("the index = %.12s, want the pre-merge %.12s", got, indexBefore)
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the session ref outlived the abort")
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindMergeAborted] != 1 {
		t.Errorf("journal kinds = %v, want the abort recorded", kinds)
	}
	if kinds[ledger.KindGraphMerged] != 0 {
		t.Errorf("journal kinds = %v, an abort must not record an assembly", kinds)
	}

	// And after the abort there is genuinely nothing left to continue.
	if code, _, stderr := c.run("--json", "merge", "--continue"); code == exitOK ||
		!strings.Contains(stderr, "no merge session") {
		t.Fatalf("a closed session must refuse to continue: %d\n%s", code, stderr)
	}
}

// sessionFilePath is the cache file of a stream's merge session.
func sessionFilePath(t *testing.T, c *harness, feature string) string {
	t.Helper()
	dir := filepath.Join(c.dir, dirName, "merge")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), feature) {
			return filepath.Join(dir, e.Name())
		}
	}
	t.Fatalf("no session file for %q in %s", feature, dir)
	return ""
}
