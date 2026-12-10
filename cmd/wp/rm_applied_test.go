package main

import (
	"strings"
	"testing"
)

// A node whose snapshot was already assembled into the branch is a different kind of deletion than
// a node that only has a sandbox. Saying "not applied anywhere" about a file that is staged right
// now is not a hedge, it is a lie, and the merge that follows quietly takes the file away.

func TestScenarioRmAppliedNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	applied := addNode(t, c, "add the data file", "test -f a.txt")
	addNode(t, c, "add the other file", "test -f c.txt")
	buildNode(t, c, applied, "a.txt", "hello\n")

	partial := c.json("--json", "merge", "--partial")
	if partial["partial"] != true {
		t.Fatalf("merge = %v, want a partial assembly", partial)
	}
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); staged != "a.txt" {
		t.Fatalf("the index holds %q, want a.txt", staged)
	}

	// The refusal names the real risk: staged content that no remaining node produces.
	code, _, stderr := c.run("--json", "rm", applied)
	if code != exitUser || !strings.Contains(stderr, "staged but uncommitted") ||
		!strings.Contains(stderr, "a.txt") {
		t.Fatalf("removing an applied node without --force = %d\n%s", code, stderr)
	}
	if strings.Contains(stderr, "not merged anywhere") {
		t.Errorf("the change IS applied; the message must say so:\n%s", stderr)
	}
	if !strings.Contains(stderr, "the next 'wp merge' rebuilds the index from the remaining nodes") ||
		!strings.Contains(stderr, "commit them first") {
		t.Errorf("the refusal must offer the way out:\n%s", stderr)
	}
	if len(statusNodes(t, c.json("--json", "status"))) != 2 {
		t.Error("a refused removal must not touch the graph")
	}

	// --force accepts the loss, and has to say what it accepts.
	forced := c.json("--json", "rm", "--force", applied)
	joined := strings.Join(jsonStrings(forced["warnings"]), "\n")
	if !strings.Contains(joined, "still staged, not committed (a.txt)") ||
		!strings.Contains(joined, "commit to keep them") {
		t.Errorf("the warning must name the files being orphaned:\n%s", joined)
	}
	if strings.Contains(joined, "not applied anywhere") {
		t.Errorf("the old lie is still on the wire:\n%s", joined)
	}
	if staged := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); staged != "a.txt" {
		t.Errorf("wp rm must not touch the index by itself, got %q", staged)
	}
	// The stream still knows the node was applied, even though the node is gone.
	if appliedOf(c.json("--json", "status"))["count"] != float64(1) {
		t.Errorf("the applied set must survive the removal: %v", appliedOf(c.json("--json", "status"))["nodes"])
	}

	// Now the same node when its work has been committed: the branch owns it, and a removal cannot
	// take it back.
	c2 := newGoProject(t)
	c2.ok("init")
	merged := addNode(t, c2, "add the data file", "test -f a.txt")
	addNode(t, c2, "add the other file", "test -f c.txt")
	buildNode(t, c2, merged, "a.txt", "hello\n")
	c2.ok("--json", "merge", "--partial")
	gitOut(t, c2, "commit", "-qm", "apply the first node")

	code, _, stderr = c2.run("--json", "rm", merged)
	if code != exitUser || !strings.Contains(stderr, "its change is in the branch already") ||
		!strings.Contains(stderr, "git revert") {
		t.Fatalf("removing a committed node = %d\n%s", code, stderr)
	}
	doc := c2.json("--json", "rm", "--force", merged)
	warn := strings.Join(jsonStrings(doc["warnings"]), "\n")
	if !strings.Contains(warn, "stays there, removing the node does not revert it") {
		t.Errorf("committed work must be described as committed:\n%s", warn)
	}
	if body := gitOut(t, c2, "show", "--format=", "--name-only", "HEAD"); !strings.Contains(body, "a.txt") {
		t.Errorf("wp rm must leave the branch alone:\n%s", body)
	}
}

// jsonStrings reads a JSON array of strings for message assertions.
func jsonStrings(value any) []string {
	list, _ := value.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
