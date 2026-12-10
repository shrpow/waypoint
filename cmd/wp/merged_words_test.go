package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// "wp merge is next" on a stream that has already been merged is not a hint, it is a contradiction:
// the same screen says [merged into main, archived] a line above, and the next command is refused
// with already_merged.

func TestScenarioMergedStreamWords(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "the only step", "test -f a.txt")
	buildNode(t, c, node, "a.txt", "done\n")
	c.ok("--json", "merge")

	human := c.ok("next")
	if strings.Contains(human, "'wp merge' is next") {
		t.Errorf("a merged stream must not be sent back to wp merge:\n%s", human)
	}
	if !strings.Contains(human, "merged and archived; 'wp stream new <feature>' starts another") {
		t.Errorf("the closed state must name the way out:\n%s", human)
	}
	if !strings.Contains(c.ok("status"), "merged into main, archived") {
		t.Error("status and next must agree about the state")
	}
	doc := c.json("--json", "next")
	if !strings.Contains(doc["next_command"].(string), "start a new feature") {
		t.Errorf("next_command = %v, want the way out", doc["next_command"])
	}

	// A stream that is merged but not archived (the journal is still in place) says so differently:
	// the staged change is the thing waiting for a commit.
	c2 := newGoProject(t)
	c2.ok("init")
	second := addNode(t, c2, "the only step", "test -f a.txt")
	buildNode(t, c2, second, "a.txt", "done\n")
	c2.ok("--json", "merge")
	if err := os.Rename(filepath.Join(c2.dir, ".waypoint", "archive", "main.jsonl"),
		filepath.Join(c2.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Fatalf("move the journal back: %v", err)
	}
	words := c2.ok("next")
	if !strings.Contains(words, "commit what wp staged") {
		t.Errorf("un-archived merge should ask for the commit:\n%s", words)
	}

	// An empty stream keeps its own answer.
	c3 := newGoProject(t)
	c3.ok("init")
	if got := c3.ok("next"); !strings.Contains(got, "no journal yet") &&
		!strings.Contains(got, "nothing to work on") {
		t.Errorf("empty stream: %s", got)
	}
}
