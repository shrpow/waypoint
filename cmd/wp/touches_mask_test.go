package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScenarioTouchesDoubleStarReaches runs the same grammar through the command that enforces it: a
// node that writes into a subdirectory is only allowed to, and refuses to be proved, when its mask
// said '**'.

func TestScenarioTouchesDoubleStarReaches(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	recursive := c.json("add", "--json", "a change that reaches into the tree",
		"--invariant", "test -f auth/deep/leaf.go", "--touches", "auth/**")["node"].(map[string]any)["id"].(string)
	shallow := c.json("add", "--json", "a change one level deep",
		"--invariant", "test -f auth/leaf.go", "--touches", "auth/*")["node"].(map[string]any)["id"].(string)

	// The recursive mask admits a file two levels down: verify passes and the node is proved.
	sb := strings.TrimSpace(c.ok("start", recursive))
	if err := os.MkdirAll(filepath.Join(sb, "auth", "deep"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sb, "auth", "deep", "leaf.go"), []byte("package auth\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", recursive)
	if got := nodeFor(t, c, recursive)["status"]; got != "VERIFIED" {
		t.Fatalf("status = %v: 'auth/**' must reach auth/deep/leaf.go", got)
	}

	// The one-level mask refuses the same shape: the refusal names the path, so the fix is obvious.
	sb = strings.TrimSpace(c.ok("start", shallow))
	if err := os.MkdirAll(filepath.Join(sb, "auth", "deep"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sb, "auth", "deep", "leaf.go"), []byte("package auth\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, stderr := c.run("--json", "verify", shallow)
	if code == exitOK {
		t.Fatal("'auth/*' must not admit a file two levels down")
	}
	if !strings.Contains(stderr, "auth/deep/leaf.go") {
		t.Errorf("the refusal must name the path the mask missed:\n%s", stderr)
	}
	if got := nodeFor(t, c, shallow)["status"]; got == "VERIFIED" {
		t.Error("a node proved outside its declared mask became VERIFIED")
	}

	// The reference states the grammar where a reader learns about masks.
	reference := docsText
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	if !strings.Contains(reference, "**") || !strings.Contains(reference, "crosses") {
		t.Errorf("'wp docs' must state that '**' crosses a directory separator and '*' does not:\n%s",
			excerpt(reference, "**"))
	}
}

// excerpt finds the line carrying a phrase, for a readable failure.
func excerpt(text, phrase string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, phrase) {
			return line
		}
	}
	return "(no line contains " + phrase + ")"
}
