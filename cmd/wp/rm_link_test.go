package main

import (
	"strings"
	"testing"
)

// The cascade is the last resort, not the first. Before 0.4.0 the only way to fix a wrong edge was
// to destroy the work under it: wp rm --force took the children with the parent, and recreating
// them cost the snapshots, the journal history and the attempt budget. The preview has to offer the
// rewire while the removal is still a question.

// TestScenarioRmPreviewOffersLink pins that a preview of a parent with children names wp link as
// the alternative, and that a leaf - where removal really is the only option - says nothing.
func TestScenarioRmPreviewOffersLink(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the parser", "test -f a.txt")
	child := addNode(t, c, "the writer", "test -f b.txt", root)
	grandchild := addNode(t, c, "the reader", "test -f c.txt", child)
	rootH, childH := handleOf(t, c, root), handleOf(t, c, child)

	text := c.ok("rm", "--dry-run", rootH)
	if !strings.Contains(text, "alternative:") {
		t.Fatalf("the preview of a parent with children must offer the rewire:\n%s", text)
	}
	if !strings.Contains(text, "wp link "+childH) {
		t.Errorf("the alternative must name the child by the handle a reader types:\n%s", text)
	}
	if !strings.Contains(text, "--drop "+rootH) {
		t.Errorf("the alternative must name the edge it takes away:\n%s", text)
	}
	// The descendant is part of the cascade too: the preview still lists it, the alternative only
	// names the first edge that has to be rewritten.
	if !strings.Contains(text, handleOf(t, c, grandchild)) {
		t.Errorf("the preview must list the whole cascade:\n%s", text)
	}

	// The document carries the same fact, so an agent reads it without parsing prose.
	doc := c.json("rm", "--dry-run", "--json", rootH)
	alt, _ := doc["alternative"].(string)
	if alt == "" || !strings.Contains(alt, "wp link "+childH) {
		t.Errorf("alternative = %v, want the rewire command", doc["alternative"])
	}

	// A leaf has nothing to rewire: removal is the only option, and the preview must not invent an
	// alternative. The grandchild is the leaf here; the middle node is a parent of it.
	leafText := c.ok("rm", "--dry-run", handleOf(t, c, grandchild))
	if strings.Contains(leafText, "alternative:") {
		t.Errorf("a parent with a child must offer the rewire, a leaf must not:\n%s", leafText)
	}
	if doc := c.json("rm", "--dry-run", "--json", handleOf(t, c, grandchild)); doc["alternative"] != "" {
		t.Errorf("alternative = %v, want none for a leaf", doc["alternative"])
	}
}
