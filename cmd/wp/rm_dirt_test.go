package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The sandbox is somebody's directory. A node that was verified, then edited again, holds work that
// exists nowhere else: not in the snapshot, not in the branch, not in the journal. Removing the
// node used to take that directory with it and say nothing - a thousand lines lost to a --force
// typed in a hurry. The removal now reads the dirt first, counts it, and only --discard-work may
// take it.

// TestScenarioRmSeesUncommittedWork pins the check: the preview counts the dirt, the removal
// refuses without the flag, and --force does not make a dirty sandbox safe.
func TestScenarioRmSeesUncommittedWork(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	node := addNode(t, c, "the writer", "test -f b.txt")
	sandbox := buildNode(t, c, node, "b.txt", "two\n")
	// Work after the snapshot: the kind that exists nowhere else.
	if err := os.WriteFile(filepath.Join(sandbox, "b-next.txt"), []byte("three\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h := handleOf(t, c, node)

	// The preview counts it, in the flat grammar, before anything is typed with force.
	text := c.ok("rm", "--dry-run", h)
	if !strings.Contains(text, "uncommitted: 1 file(s)") {
		t.Errorf("the preview must count the dirt:\n%s", text)
	}
	if !strings.Contains(text, "b-next.txt") {
		t.Errorf("the preview must name the file:\n%s", text)
	}
	doc := c.json("rm", "--dry-run", "--json", h)
	if doc["uncommitted_count"] != float64(1) {
		t.Errorf("uncommitted_count = %v, want 1", doc["uncommitted_count"])
	}

	// The removal refuses, and so does --force: the flag for the cascade is not the flag for the
	// loss of work.
	code, _, stderr := c.run("rm", h)
	if code != exitUser || !strings.Contains(stderr, "uncommitted work") {
		t.Errorf("rm of a dirty sandbox: code %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "--discard-work") {
		t.Errorf("the refusal must name the flag that takes the work:\n%s", stderr)
	}
	code, _, stderr = c.run("rm", "--force", h)
	if code != exitUser || !strings.Contains(stderr, "uncommitted work") {
		t.Errorf("rm --force of a dirty sandbox: code %d\n%s", code, stderr)
	}
	// The node is still there: a refusal writes nothing.
	if nodeFor(t, c, node)["status"] == nil {
		t.Fatal("the refusal removed the node")
	}
}

// TestScenarioRmDiscardWork pins the flag: typed, the removal takes the sandbox and its work; the
// document says what went.
func TestScenarioRmDiscardWork(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// An unverified node whose sandbox holds work: the VERIFIED refusal is a different fact, and
	// this test is about the dirt.
	node := addNode(t, c, "the writer", "test -f b.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sandbox, "b-next.txt"), []byte("three\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h := handleOf(t, c, node)

	doc := c.json("rm", "--discard-work", "--json", h)
	if doc["removed_count"] != float64(1) {
		t.Fatalf("removed_count = %v, want 1: %v", doc["removed_count"], doc)
	}
	// The sandbox directory is gone with the work in it.
	if _, err := os.Stat(sandbox); !os.IsNotExist(err) {
		t.Errorf("the sandbox must be removed with the work: %v", err)
	}
	// The graph no longer knows the node.
	for _, item := range statusNodes(t, c.json("status", "--json")) {
		if item["handle"] == h {
			t.Errorf("the node is still in the graph: %v", item)
		}
	}
}
