package main

import (
	"regexp"
	"strings"
	"testing"
)

// A list is the cheapest report to produce and the most often pasted, so it is the one that has to
// survive leaving a terminal: no header row that separates the labels from the values, no padding
// that only exists on a monospace display, no indent that markdown reads as a code block.

var paddedRuns = regexp.MustCompile(`\S {2,}\S`)

func assertPlainList(t *testing.T, name, out string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Errorf("%s indents a row, which pastes as a code block: %q", name, line)
		}
		if paddedRuns.MatchString(line) {
			t.Errorf("%s aligns a row into columns: %q", name, line)
		}
	}
}

func TestScenarioListsAreFlat(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser", "test -f auth/parse.go")
	child := addNode(t, c, "cover the expiry", "test -f auth/clock.go", root)
	s0 := strings.TrimSpace(c.ok("start", root))
	writeFile(t, s0+"/auth/parse.go", "package auth\n")
	c.ok("verify", root)
	s1 := strings.TrimSpace(c.ok("start", child))
	writeFile(t, s1+"/auth/clock.go", "package auth\n")
	c.ok("verify", child)

	preview := c.ok("rm", "--dry-run", child)
	assertPlainList(t, "wp rm --dry-run", preview)
	if !strings.Contains(preview, handleOf(t, c, child)+" VERIFIED cover the expiry") {
		t.Errorf("a preview row is the same row the canvas prints:\n%s", preview)
	}
	// The resources released are named in words on the row, not in aligned fields.
	if !regexp.MustCompile(`sandbox \S+ branch \S+ `).MatchString(preview) {
		t.Errorf("the resource row lost its labelled fields:\n%s", preview)
	}

	// Creating a second stream selects it, so the listing is read with two streams present.
	c.ok("stream", "new", "sidecar")
	list := c.ok("stream", "list")
	assertPlainList(t, "wp stream list", list)
	// Both streams are named on their own line, with the state and the journal in words.
	if !strings.Contains(list, "main active") || !strings.Contains(list, "sidecar active (current)") {
		t.Errorf("the listing must name each stream and its state:\n%s", list)
	}
	if !strings.Contains(list, "journal .waypoint/streams/main.jsonl") {
		t.Errorf("the listing must name the journal:\n%s", list)
	}
	for _, header := range []string{"STREAM", "STATE", "SUMMARY"} {
		if strings.Contains(list, header) {
			t.Errorf("the listing still prints a table header %q:\n%s", header, list)
		}
	}

	// The docs index lists each topic as the command that reads it.
	index := c.ok("docs")
	assertPlainList(t, "wp docs", index)
	if !strings.Contains(index, "wp docs contract -") {
		t.Errorf("the index must read 'wp docs <topic> - <summary>':\n%s", index)
	}
}
