package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The merge report is read before a change is committed, so it has to describe the change that is
// actually landing on the branch - not the difference between the stream's base and its own graph,
// which silently charges a node for whatever the developer committed in the meantime.

func TestScenarioMergeReportMeasuresTheLandingChange(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "note the protocol", "test -f b.txt")
	buildNode(t, c, node, "b.txt", "one line\n")

	// Two commits of the developer's own, made while the node was open: the second one deletes a
	// line the stream has never seen. Neither belongs to the node.
	readme := filepath.Join(c.dir, "README.md")
	writeFile(t, readme, "first\nsecond\n")
	gitOut(t, c, "add", "README.md")
	gitOut(t, c, "commit", "-qm", "docs: both lines")
	writeFile(t, readme, "first\n")
	gitOut(t, c, "add", "README.md")
	gitOut(t, c, "commit", "-qm", "docs: drop the second line")

	dry := c.json("--json", "merge", "--dry-run")
	summary, _ := dry["summary"].(string)
	if !strings.Contains(summary, "1 file changed, 1 insertion") || strings.Contains(summary, "deletion") {
		t.Errorf("the preview charged the node for a foreign commit: %q", summary)
	}
	size := dry["size"].(map[string]any)
	if size["measured"] != true || size["files"] != float64(1) ||
		size["additions"] != float64(1) || size["deletions"] != float64(0) {
		t.Errorf("size = %v, want exactly the node's own line", size)
	}
	changes := dry["changes"].([]any)
	if len(changes) != 1 || changes[0].(map[string]any)["path"] != "b.txt" {
		t.Errorf("changes = %v, want only b.txt", changes)
	}

	// The strongest form of the claim: what the report promised is what git then stages.
	applied := c.json("--json", "merge")
	if applied["staged"] != true {
		t.Fatalf("merge did not apply: %v", applied)
	}
	staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--numstat"))
	if staged != "1\t0\tb.txt" {
		t.Errorf("git staged %q, want the single line the report counted", staged)
	}
	if out := gitOut(t, c, "show", "--format=", "--stat", "HEAD~1"); !strings.Contains(out, "README.md") {
		t.Error("the developer's commit must stay on the branch untouched")
	}
}

// The same lie, on a file the stream also touches: the developer edits a line the node never
// looked at. Measured against the stream base the node appears to restore the old line, and the
// report says the merge will undo a change it does not touch.
func TestScenarioMergeReportCountsOnlyTheNodesOwnDelta(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	writeFile(t, filepath.Join(c.dir, "shared.md"), "alpha\nbeta\ngamma\n")
	gitOut(t, c, "add", "shared.md")
	gitOut(t, c, "commit", "-qm", "docs: shared notes")

	node := addNode(t, c, "record the decision", "test -f shared.md")
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, filepath.Join(sandbox, "shared.md"), "alpha\nbeta\ngamma\ndelta\n")
	if doc := c.json("--json", "verify", node); doc["status"] != "VERIFIED" {
		t.Fatalf("verify: %v", doc["status"])
	}

	// Foreign work, on another line of the same file, so the merge itself stays clean.
	writeFile(t, filepath.Join(c.dir, "shared.md"), "ALPHA\nbeta\ngamma\n")
	gitOut(t, c, "add", "shared.md")
	gitOut(t, c, "commit", "-qm", "docs: capitalise the heading")

	dry := c.json("--json", "merge", "--dry-run")
	size := dry["size"].(map[string]any)
	if size["additions"] != float64(1) || size["deletions"] != float64(0) {
		t.Errorf("size = %v, want the node's one added line and no deletion", size)
	}
	if !strings.Contains(dry["summary"].(string), "1 file changed, 1 insertion(+)") {
		t.Errorf("summary = %q, want one insertion and no deletion", dry["summary"])
	}

	applied := c.json("--json", "merge")
	if applied["staged"] != true {
		t.Fatalf("merge did not apply: %v", applied)
	}
	// Both changes are on the branch, and the index holds only the node's line.
	if body := readFile(t, filepath.Join(c.dir, "shared.md")); !strings.Contains(body, "ALPHA") ||
		!strings.Contains(body, "delta") {
		t.Errorf("the merge lost a side of the change:\n%s", body)
	}
	staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--numstat"))
	if staged != "1\t0\tshared.md" {
		t.Errorf("git staged %q, want one line added to shared.md", staged)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}
