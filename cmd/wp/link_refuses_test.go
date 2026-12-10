package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wp link refuses the shapes a plan cannot run: a node cannot depend on itself or on anything
// below it, an unknown handle is not invented as an edge, and a merged stream is history. The same
// shapes inside a journal are what wp fsck audits: an edge to a node the stream does not have, and
// a cycle the projection could not build.

// TestScenarioLinkRefusesCycleAndMerged pins the refusals of the command itself.
func TestScenarioLinkRefusesCycleAndMerged(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	a := addNode(t, c, "the parser", "test -f a.txt")
	b := addNode(t, c, "the writer", "test -f b.txt", a)
	child := addNode(t, c, "the reader", "test -f c.txt", b)
	aH, bH := handleOf(t, c, a), handleOf(t, c, b)

	// A node cannot depend on itself.
	code, _, stderr := c.run("link", aH, "--after", aH)
	if code != exitUser || !strings.Contains(stderr, "cannot depend on itself") {
		t.Errorf("self parent: code %d\n%s", code, stderr)
	}

	// A node cannot depend on anything below it: b already sits above child, so linking a onto b
	// would close a cycle through the existing edges.
	code, _, stderr = c.run("link", aH, "--after", bH)
	if code != exitUser || !strings.Contains(stderr, "cycle") {
		t.Errorf("descendant parent: code %d\n%s", code, stderr)
	}

	// An unknown handle is not invented as an edge.
	code, _, stderr = c.run("link", aH, "--after", "deadbeef")
	if code != exitUser || !strings.Contains(stderr, "no node matches") {
		t.Errorf("unknown parent: code %d\n%s", code, stderr)
	}
	code, _, stderr = c.run("link", "nosuch", "--after", aH)
	if code != exitUser || !strings.Contains(stderr, "no node matches") {
		t.Errorf("unknown node: code %d\n%s", code, stderr)
	}

	// A drop that names no existing edge is refused, not applied silently.
	code, _, stderr = c.run("link", aH, "--drop", bH)
	if code != exitUser || !strings.Contains(stderr, "not a parent") {
		t.Errorf("drop of a non-parent: code %d\n%s", code, stderr)
	}

	// The graph is unchanged by every refusal.
	if got := len(pairStrings(t, nodeFor(t, c, a)["parents"])); got != 0 {
		t.Errorf("the refusals left an edge behind: %d parent(s)", got)
	}

	// A merged stream is history: wp never rewrites a merged stream, and a rewire is a rewrite.
	buildNode(t, c, a, "a.txt", "one\n")
	buildNode(t, c, b, "b.txt", "two\n")
	buildNode(t, c, child, "c.txt", "three\n")
	c.ok("merge", "--json")
	code, _, stderr = c.run("link", aH, "--after", bH)
	if code != exitUser || !strings.Contains(stderr, "already merged") {
		t.Errorf("merged stream: code %d\n%s", code, stderr)
	}
}

// TestFsckDetectsGhostParent pins the audit of the same two shapes once they live in a journal:
// an edge to a node the stream does not have, and a cycle the projection could not build.
func TestFsckDetectsGhostParent(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// A journal whose second node depends on a node that was never recorded.
	ghost := filepath.Join(c.dir, dirName, "streams", "ghost-plan.jsonl")
	writeJournal(t, ghost,
		`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","data":{"feature":"ghost-plan"}}`,
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"`+
			`01a23e00-0000-7000-8000-0000000000c1","data":{"intent":"the writer","invariant":"true"}}`,
		`{"v":1,"seq":3,"ts":"2026-01-01T00:00:02Z","type":"NODE_RELINKED","node":"`+
			`01a23e00-0000-7000-8000-0000000000c1","data":{"parents":["`+
			`01a23e00-0000-7000-8000-0000000000ff"]}}`)

	code, stdout, _ := c.run("fsck", "ghost-plan")
	if code != exitUser {
		t.Fatalf("a ghost parent must exit %d, got %d\n%s", exitUser, code, stdout)
	}
	for _, want := range []string{"ghost-plan", "does not have"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the audit must name %q:\n%s", want, stdout)
		}
	}

	// A journal whose edges close a loop: the projection refuses to build it, and the audit says so.
	loop := filepath.Join(c.dir, dirName, "streams", "loop-plan.jsonl")
	writeJournal(t, loop,
		`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","data":{"feature":"loop-plan"}}`,
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"`+
			`01a23e00-0000-7000-8000-0000000000d1","data":{"intent":"the first","invariant":"true"}}`,
		`{"v":1,"seq":3,"ts":"2026-01-01T00:00:02Z","type":"NODE_ADDED","node":"`+
			`01a23e00-0000-7000-8000-0000000000d2","data":{"intent":"the second","invariant":"true",`+
			`"parents":["01a23e00-0000-7000-8000-0000000000d1"]}}`,
		`{"v":1,"seq":4,"ts":"2026-01-01T00:00:03Z","type":"NODE_RELINKED","node":"`+
			`01a23e00-0000-7000-8000-0000000000d1","data":{"parents":["`+
			`01a23e00-0000-7000-8000-0000000000d2"]}}`)

	code, stdout, _ = c.run("fsck", "loop-plan")
	if code != exitUser {
		t.Fatalf("a cycle must exit %d, got %d\n%s", exitUser, code, stdout)
	}
	if !strings.Contains(stdout, "cycle") {
		t.Errorf("the audit must say cycle:\n%s", stdout)
	}
}

// writeJournal writes a hand-made journal file: the damage fsck audits is written by something
// other than wp, and the audit has to read it as it is.
func writeJournal(t *testing.T, path string, lines ...string) {
	t.Helper()
	body := ""
	for _, line := range lines {
		body += line + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write journal: %v", err)
	}
}
