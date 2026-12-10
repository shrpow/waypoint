package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// wp keeps a ref while an assembly session is open. If the journal no longer holds an unfinished
// session, that ref is litter of the same kind as a .lock without a journal: it claims state that no
// record supports. Cleaning it is the audit's job, not a merge verb's - 'wp merge --abort' answers
// for a live session, and refusing to guess about a dead one is why the two are different commands.

func TestFsckReportsOrphanMergeRef(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	head := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD"))
	gitOut(t, c, "update-ref", "refs/wp/merge/ghost-stream", head)

	code, report, _ := c.run("fsck")
	if code != exitUser {
		t.Fatalf("an ownerless session ref is a finding, exit %d\n%s", code, report)
	}
	if !strings.Contains(report, "refs/wp/merge/ghost-stream") ||
		!strings.Contains(report, "no journal of that stream is open") {
		t.Errorf("the finding must name the ref and why it is ownerless:\n%s", report)
	}
	if !strings.Contains(report, "run 'wp fsck --fix'") {
		t.Errorf("an ownerless ref is removable, so --fix must be offered:\n%s", report)
	}
	// A read is a read: nothing was touched.
	if !refExists(t, c.dir, "refs/wp/merge/ghost-stream") {
		t.Error("'wp fsck' removed a ref")
	}
	doc := fsckJSON(t, c)
	if count, _ := doc["fixable"].(float64); count < 1 {
		t.Errorf("fixable = %v, want the orphan offered for removal", doc["fixable"])
	}
}

func TestFsckRemovesOrphanRefs(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	head := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD"))
	gitOut(t, c, "update-ref", "refs/wp/merge/ghost-stream", head)

	fixed := fsckJSON(t, c, "--fix")
	entries, _ := fixed["fixed"].([]any)
	found := false
	for _, item := range entries {
		row, _ := item.(map[string]any)
		if strings.Contains(asString(row["message"]), "refs/wp/merge/ghost-stream") {
			found = true
		}
	}
	if !found {
		t.Errorf("the fix must report the ref it removed: %v", fixed["fixed"])
	}
	if refExists(t, c.dir, "refs/wp/merge/ghost-stream") {
		t.Error("'wp fsck --fix' left the ownerless session ref in place")
	}
	// And the audit is quiet about it afterwards.
	_, after, _ := c.run("fsck", "ghost-stream")
	if strings.Contains(after, "refs/wp/merge/ghost-stream") {
		t.Errorf("the ref is gone and must not still be reported:\n%s", after)
	}
}

func TestFsckLeavesALiveSessionAlone(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "the shared config", "test -f config.txt")
	buildNode(t, c, root, "config.txt", "shared\n")
	left := addNode(t, c, "rewrite from the left", "test -f config.txt", root)
	sbl := strings.TrimSpace(c.ok("start", left))
	if err := os.WriteFile(filepath.Join(sbl, "config.txt"), []byte("left\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", left)
	right := addNode(t, c, "rewrite from the right", "test -f config.txt", root)
	sbr := strings.TrimSpace(c.ok("start", right))
	if err := os.WriteFile(filepath.Join(sbr, "config.txt"), []byte("right\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", right)
	if code, _, _ := c.run("merge"); code == exitOK {
		t.Fatal("the assembly must conflict to leave a live session")
	}

	// The ref has a journal behind it: MERGE_STARTED with no GRAPH_MERGED or MERGE_ABORTED after it.
	_, report, _ := c.run("fsck")
	if strings.Contains(report, "refs/wp/merge/main") {
		t.Errorf("a live session ref must not be reported as litter:\n%s", report)
	}

	// Aborting closes it in the journal, and the ref goes with the decision.
	c.ok("merge", "--abort")
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindMergeAborted] != 1 {
		t.Fatalf("journal kinds = %v, want the abort recorded", kinds)
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the abort left the session ref behind")
	}
	_, after, _ := c.run("fsck")
	if strings.Contains(after, "refs/wp/merge/main") {
		t.Errorf("nothing is owed after a clean abort:\n%s", after)
	}
}

// asString reads a JSON value that is documented to be a string, empty when it is not.
func asString(v any) string {
	s, _ := v.(string)
	return s
}
