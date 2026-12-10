package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A report is read by something that then types. When the row says `two` and the sentence under it
// says `wp start f1b0b481`, the reader has to prove the two names the same node - and an agent that
// guesses wrong gets an unknown-node error for its trouble. Where a node has an alias, that alias is
// what every command in the report must use.

// jsonMarshalString renders a document fragment for substring checks.
func jsonMarshalString(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}

func TestScenarioReportsTypeWhatTheyPrint(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	aliased := c.json("add", "--json", "the proved step", "--invariant", "test -f a.txt",
		"--as", "proved")["node"].(map[string]any)["id"].(string)
	other := c.json("add", "--json", "the next step", "--invariant", "test -f b.txt",
		"--after", "proved", "--as", "next")["node"].(map[string]any)["id"].(string)

	// The queue offers work by the name the canvas printed.
	sandbox := strings.TrimSpace(c.ok("start", aliased))
	if err := os.WriteFile(filepath.Join(sandbox, "a.txt"), []byte("done\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	verified := c.ok("verify", aliased)
	if !strings.Contains(verified, "wp next") && !strings.Contains(verified, "wp start next") {
		t.Logf("the verify report: %s", verified)
	}
	text := c.ok("status")
	if !strings.Contains(text, "wp start next") {
		t.Errorf("the next command must name the node by the handle the rows print:\n%s", text)
	}
	hexTail := func(id string) string { return id[len(id)-8:] }
	if strings.Contains(text, "wp start "+hexTail(aliased)) ||
		strings.Contains(text, "wp start "+hexTail(other)) {
		t.Errorf("an aliased node was addressed by its hex tail in wp status:\n%s", text)
	}

	// The same holds where a refusal points at work: hint and next_command carry the alias.
	next := c.json("--json", "next")
	if cmd, _ := next["next_command"].(string); strings.Contains(cmd, hexTail(other)) {
		t.Errorf("wp next --json says %q, want the alias 'next'", cmd)
	}
	blocked := c.json("--json", "status")["blocked"]
	if body, err := jsonMarshalString(blocked); err == nil && strings.Contains(body, hexTail(other)) {
		t.Errorf("a blocked reason commands a hex tail instead of the alias: %s", body)
	}

	// A node without an alias is still addressed by the handle the report prints, so the rule is
	// 'type what you showed', not 'prefer long names'.
	plain := c.json("add", "--json", "no alias here", "--invariant", "true")["node"].(map[string]any)["id"].(string)
	row := c.ok("status")
	if !strings.Contains(row, hexTail(plain)) {
		t.Errorf("the unaliased node must still be shown by its handle:\n%s", row)
	}
}
