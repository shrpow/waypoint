package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A preview is not a change. After a partial merge the branch is deliberately dirty - that is the
// state wp merge itself produced - so wp merge --dry-run must still be able to read it.

func TestScenarioMergeDryRunReadsADirtyPartialStream(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "add the parser", "test -f parser.go")
	b := addNode(t, c, "add the keystore", "test -f keystore.go", a)
	buildNode(t, c, a, "parser.go", "package parser\n")
	sandboxB := strings.TrimSpace(c.ok("start", b))

	// A real merge is still refused while B is open, and a --force one leaves the tree staged.
	if code, _, stderr := c.run("--json", "merge"); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("an unfinished graph must refuse the apply: %d\n%s", code, stderr)
	}
	partial := c.json("--json", "merge", "--partial")
	if partial["staged"] != true || partial["partial"] != true {
		t.Fatalf("partial merge = %v", partial)
	}
	if out := gitOut(t, c, "status", "--porcelain"); strings.TrimSpace(out) == "" {
		t.Fatal("the partial merge left nothing staged; the test needs that dirty state")
	}

	// The preview works anyway: it assembles objects, never the working tree.
	indexBefore := strings.TrimSpace(gitOut(t, c, "write-tree"))
	headBefore := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD"))
	doc := c.json("merge", "--json", "--dry-run")
	if doc["dry_run"] != true || doc["staged"] != false {
		t.Fatalf("dry-run = %v", doc)
	}
	if doc["partial"] != true {
		t.Errorf("the preview of a stream with an open node must say it is partial: %v", doc["unfinished"])
	}
	if len(doc["changes"].([]any)) == 0 {
		t.Error("the preview lists no change, so it proved nothing")
	}
	if got := strings.TrimSpace(gitOut(t, c, "write-tree")); got != indexBefore {
		t.Error("--dry-run moved the index")
	}
	if got := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD")); got != headBefore {
		t.Error("--dry-run moved HEAD")
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Errorf("--dry-run archived the stream: %v", err)
	}
	if !strings.Contains(c.ok("merge", "--dry-run"), "partial preview") {
		t.Error("the human output must say the preview covers only what is verified")
	}

	// A human commits the staged result (the apply path guards it, and TestScenarioMergeRefuses-
	// ToOverwriteUncommittedWork pins that), then finishes B and merges the rest.
	gitOut(t, c, "commit", "-qm", "assemble the first node")
	if err := os.WriteFile(filepath.Join(sandboxB, "keystore.go"), []byte("package keystore\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if doc := c.json("verify", "--json", b); doc["status"] != "VERIFIED" {
		t.Fatalf("B did not verify: %v", doc["status"])
	}
	final := c.json("merge", "--json")
	if final["staged"] != true || final["partial"] != false {
		t.Fatalf("final merge = %v / %v", final["staged"], final["partial"])
	}
	if staged := strings.Join(stagedFiles(t, c), " "); !strings.Contains(staged, "keystore.go") {
		t.Errorf("the finished node was not applied: %q", staged)
	}
}
