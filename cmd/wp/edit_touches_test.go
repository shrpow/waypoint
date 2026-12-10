package main

import (
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// The scope of a node is the promise about which files it may change. Until 'wp edit --touches' it
// could only be set at 'wp add', so widening a mask that turned out too narrow meant editing the
// journal by hand - which the tool itself forbids, and which happened four times in one release.

func TestScenarioEditTouches(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := c.json("add", "--json", "parse the header", "--invariant", "test -f auth/parse.go",
		"--touches", "auth/*")["node"].(map[string]any)["id"].(string)
	buildNode(t, c, node, "auth/parse.go", "package auth\n")
	// The mask is restated, not appended to: one flag, one list, one meaning.
	doc := c.json("--json", "edit", node, "--touches", "auth/*", "--touches", "internal/*")
	if !strings.Contains(strings.Join(jsonStrings(doc["changed"]), ","), "touches") {
		t.Errorf("the document must say the scope changed: %v", doc)
	}
	view := nodeFor(t, c, node)
	touches, _ := view["touches"].([]any)
	got := make([]string, 0, len(touches))
	for _, item := range touches {
		got = append(got, item.(string))
	}
	if strings.Join(got, " ") != "auth/* internal/*" {
		t.Errorf("touches = %v, want the new list to replace the old", got)
	}
	if !strings.Contains(c.ok("status"), "touches auth/* internal/*") {
		t.Errorf("the row must show the scope the node now declares:\n%s", c.ok("status"))
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeEdited] != 1 {
		t.Errorf("journal kinds = %v, want the edit recorded once", kinds)
	}
	if kinds[ledger.KindNodeStale] != 0 {
		t.Errorf("widening a scope proves nothing false: %v", kinds)
	}
	if view["status"] != "VERIFIED" {
		t.Errorf("status = %v after a widened scope, want VERIFIED", view["status"])
	}

	// --no-touches is the other decision: the node declares no bound at all.
	cleared := c.json("--json", "edit", node, "--no-touches")
	if after := nodeFor(t, c, cleared["node"].(map[string]any)["id"].(string)); after["touches"] != nil {
		t.Errorf("touches = %v after --no-touches, want the field gone", after["touches"])
	}

	// The two forms are mutually exclusive, and an empty pattern is refused rather than trusted to
	// mean "everything" or "nothing".
	if code, _, stderr := c.run("--json", "edit", node, "--touches", "x/*", "--no-touches"); code != exitUser ||
		!strings.Contains(stderr, "two answers to one question") {
		t.Errorf("contradictory scope flags must be refused: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "edit", node, "--touches", " "); code != exitUser ||
		!strings.Contains(stderr, "empty --touches pattern") {
		t.Errorf("an empty pattern must be refused: %d\n%s", code, stderr)
	}
	// An edit that changes nothing still says so, including when only scope flags are empty-handed.
	code, _, stderr := c.run("--json", "edit", node)
	if code != exitUser || !strings.Contains(stderr, "nothing to change") {
		t.Errorf("wp edit with no argument to change must refuse: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "--touches") {
		t.Errorf("the refusal must name the new option: %s", stderr)
	}
}
