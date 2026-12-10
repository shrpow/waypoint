package main

import (
	"strings"
	"testing"
)

// Some nodes hold no change: the atom that only proves the build, the plan step whose content arrived
// through a sibling, the check that exists to place the next real step. The report should say so
// plainly - it is a structural fact about the snapshot, not a verdict on the invariant, and it is what
// tells a reader that an empty diff was intended rather than forgotten.

func TestScenarioEmptyDeltaIsVisible(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// A node proved with nothing of its own.
	quiet := addNode(t, c, "confirm the build stands", "go test ./auth -run TestParse || true")
	c.ok("start", quiet)
	c.ok("verify", quiet)
	quietH := handleOf(t, c, quiet)

	view := nodeFor(t, c, quietH)
	if view["empty_delta"] != true {
		t.Errorf("the document must carry empty_delta for a node with no files: %v", view)
	}
	row := nodeRowText(c.ok("status"), quietH)
	if !strings.Contains(row, "no files of its own") {
		t.Errorf("the row must say it in words:\n%s", row)
	}

	// A node that owns a file is never marked.
	loud := addNode(t, c, "add the data file", "test -f data.csv", quiet)
	buildNode(t, c, loud, "data.csv", "a,b\n")
	loudH := handleOf(t, c, loud)
	if got := nodeFor(t, c, loudH)["empty_delta"]; got != nil {
		t.Errorf("a node with files must not carry the field, got %v", got)
	}
	if strings.Contains(nodeRowText(c.ok("status"), loudH), "no files of its own") {
		t.Errorf("the row claimed an empty delta for a node that wrote a file:\n%s",
			nodeRowText(c.ok("status"), loudH))
	}

	// An unstarted node has no snapshot at all: nothing is measured, nothing is asserted.
	planned := addNode(t, c, "a step nobody took", "test -f later.txt", loud)
	if got := nodeFor(t, c, handleOf(t, c, planned))["empty_delta"]; got != nil {
		t.Errorf("an unstarted node reported an empty delta: %v", got)
	}

	// The reference names the field where node documents are described.
	reference := docsText
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	if !strings.Contains(reference, "empty_delta") {
		t.Error("'wp docs' does not describe empty_delta")
	}
}

// nodeRowText returns the status row of one handle, or "".
func nodeRowText(text, handle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, handle+" ") {
			return line
		}
	}
	return ""
}
