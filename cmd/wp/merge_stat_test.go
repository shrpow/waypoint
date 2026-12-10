package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readJournalText returns the raw journal of a stream.
func readJournalText(t *testing.T, c *harness, feature string) string {
	t.Helper()
	for _, dir := range []string{"archive", "streams"} {
		if raw, err := os.ReadFile(filepath.Join(c.dir, ".waypoint", dir, feature+".jsonl")); err == nil {
			return string(raw)
		}
	}
	t.Fatal("the journal is in neither streams/ nor archive/ after a merge")
	return ""
}

// tailLines keeps the last n lines of a text, so a failure message stays readable.
func tailLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// TestScenarioMergeRecordsAppliedStat pins the promise the archived journal is supposed to keep:
// after a stream is merged and its sandboxes are gone, the record itself says how big the change was
// - the same numbers 'wp merge --stat' printed, not a tree hash the reader has to go and interrogate.
func TestScenarioMergeRecordsAppliedStat(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "write the helper", "test -f helper.txt")
	second := addNode(t, c, "write the notes", "test -f notes.md", first)

	s1 := strings.TrimSpace(c.ok("start", first))
	writeFile(t, s1+"/helper.txt", "package helper\n\n// Do is the entry point.\nfunc Do() {}\n")
	c.ok("verify", first)
	s2 := strings.TrimSpace(c.ok("start", second))
	writeFile(t, s2+"/notes.md", "# notes\n\nline one\nline two\n")
	c.ok("verify", second)

	// The preview measures the same thing the apply will record: same guard object, same numbers.
	preview := c.json("--json", "merge", "--dry-run", "--stat")
	before, _ := preview["size"].(map[string]any)
	if before == nil || before["measured"] != true {
		t.Fatalf("the dry run carries no measured size: %v", keysOf(preview))
	}

	doc := c.json("merge", "--json")
	applied, _ := doc["size"].(map[string]any)
	if applied == nil || applied["measured"] != true {
		t.Fatalf("the merge reported no measured size: %v", doc["size"])
	}
	files := applied["files"].(float64)
	added := applied["additions"].(float64)
	if files < 2 || added < 5 {
		t.Fatalf("the merge measured %v files / %v additions, want the two nodes' change", files, added)
	}

	// The journal now carries the same numbers, in the record that says the change landed.
	after := c.json("--json", "status")
	merged, ok := appliedOf(after)["stat"].(map[string]any)
	if !ok || merged == nil {
		t.Fatalf("status reports no merged_stat after a merge: %v", appliedOf(after)["stat"])
	}
	for _, field := range []string{"files", "additions", "deletions", "lines"} {
		if merged[field] == nil {
			t.Errorf("merged_stat is missing %q: %v", field, merged)
		}
	}
	if before["files"] != files || before["additions"] != added {
		t.Errorf("the journal recorded %v/%v, want what the dry run previewed (%v/%v)",
			files, added, before["files"], before["additions"])
	}
	if merged["files"] != files || merged["additions"] != added {

		t.Errorf("merged_stat = %v, want the numbers the merge applied (%v/%v)",
			merged, files, added)
	}
	if merged["lines"] != added+merged["deletions"].(float64) {
		t.Errorf("lines = %v, want additions+deletions", merged["lines"])
	}

	// The raw record says it too, so the archived journal is readable without wp at all.
	raw := readJournalText(t, c, "main")
	if !strings.Contains(raw, `"type":"GRAPH_MERGED"`) ||
		!strings.Contains(raw, `"files":`) || !strings.Contains(raw, `"additions":`) {
		t.Errorf("the GRAPH_MERGED record carries no size:\n%s", tailLines(raw, 2))
	}

	// A stream that was never merged reports nothing rather than a zero change.
	quiet := newGoProject(t)
	quiet.ok("init")
	addNode(t, quiet, "unmerged", "true")
	if got := quiet.json("--json", "status")["merged_stat"]; got != nil {
		t.Errorf("an unmerged stream reports merged_stat %v, want nothing", got)
	}
}
