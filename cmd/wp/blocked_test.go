package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The blocked list is a contract the same way the flag registry is: a reason a report can name must
// exist in the code, a reason the code can produce must be documented, and each one has to end in a
// keystroke. A "blocked" line without a command is a reader left standing in the dark.

var blockRow = regexp.MustCompile(`^  ([a-z_]+)\s{2,}`)

func documentedBlockCodes() map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(docsBlocked, "\n") {
		if m := blockRow.FindStringSubmatch(line); m != nil {
			out[m[1]] = true
		}
	}
	return out
}

func TestScenarioEveryBlockReasonIsNamed(t *testing.T) {
	documented := documentedBlockCodes()
	registry := blockCodesList()
	if len(documented) != len(registry) {
		t.Fatalf("wp docs blocked lists %d reasons, the code produces %d", len(documented), len(registry))
	}
	for _, code := range registry {
		if !documented[code] {
			t.Errorf("the code can produce %q but 'wp docs blocked' does not list it", code)
		}
	}
	for code := range documented {
		known := false
		for _, c := range registry {
			if c == code {
				known = true
			}
		}
		if !known {
			t.Errorf("'wp docs blocked' describes %q, which no report can produce", code)
		}
	}

	// Every reason has an explanation, and every reason except the closed stream ends in a command.
	for _, code := range registry {
		detail, command := blockDetail(blockCode(code), "abc12345")
		if detail == "" || detail == "unexplained" {
			t.Errorf("%s has no sentence", code)
		}
		if code != string(blockStreamMerged) && command == "" {
			t.Errorf("%s has no runnable command", code)
		}
	}
}

func TestScenarioBlockedReasonsAppearWhereTheyHappen(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// Each reason gets its own chain: an edit or a rewire above one node invalidates the work of
	// every node under it, and a STALE node reports staleness instead of drift by design. Sharing a
	// parent between the cases would test the cascade, not the reason.

	// deps_open: a child whose parent has not been proved yet.
	root := addNode(t, c, "parse the header", "test -f root.txt")
	child := addNode(t, c, "sign the token", "test -f child.txt", root)
	if !hasBlocked(c, handleOf(t, c, child), "deps_open") {
		t.Errorf("a child of an open parent must report deps_open: %v", blockedOf(c))
	}
	buildNode(t, c, root, "root.txt", "root\n")

	// review_gate: proved, and waiting for a human answer.
	gated := c.json("add", "--json", "the release note", "--invariant", "test -f note.txt",
		"--after", root, "--review")["node"].(map[string]any)["id"].(string)
	// The gate cannot be built with the ordinary helper: a REVIEW node stops at REVIEW, which is the
	// very state this case is about.
	sandbox := strings.TrimSpace(c.ok("start", gated))
	if err := os.WriteFile(filepath.Join(sandbox, "note.txt"), []byte("written\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", gated)
	if !hasBlocked(c, handleOf(t, c, gated), "review_gate") {
		t.Errorf("a REVIEW gate must report review_gate: %v", blockedOf(c))
	}

	// parent_drift: the parent is green, but the ground under it moved - and saying "not verified"
	// about a green parent would send the reader to the wrong command.
	driftRoot := addNode(t, c, "the parser", "test -f p.txt")
	buildNode(t, c, driftRoot, "p.txt", "p\n")
	drifted := addNode(t, c, "uses the parser", "test -f u.txt", driftRoot)
	buildNode(t, c, drifted, "u.txt", "u\n")
	rival := addNode(t, c, "the other parser", "test -f z.txt")
	buildNode(t, c, rival, "z.txt", "z\n")
	c.ok("link", driftRoot, "--after", rival)
	if !hasBlocked(c, handleOf(t, c, drifted), "parent_drift") {
		t.Errorf("a node under a drifted parent must report parent_drift: %v", blockedOf(c))
	}
	driftRow := blockedWith(c, handleOf(t, c, drifted), "parent_drift")
	if driftRow == nil || !strings.HasPrefix(driftRow.command, "wp replay "+handleOf(t, c, driftRoot)) {
		t.Errorf("the command must name the drifted parent: %v", driftRow)
	}

	// attempts_spent: the budget is gone, and only a person can hand it back.
	spent := addNode(t, c, "a step that never passes", "test -f never.txt")
	c.ok("start", spent)
	for i := 0; i < 3; i++ {
		_, _, _ = c.run("verify", spent)
	}
	if !hasBlocked(c, handleOf(t, c, spent), "attempts_spent") {
		t.Errorf("an exhausted node must report attempts_spent: %v", blockedOf(c))
	}
	if row := blockedWith(c, handleOf(t, c, spent), "attempts_spent"); row == nil ||
		!strings.Contains(row.command, "--reset-attempts") {
		t.Errorf("the reason must end in the command that lifts it: %v", row)
	}

	// family_election: two proved hypotheses of one step, nobody elected yet.
	forkRoot := addNode(t, c, "parse by regexp", "test -f shared.txt")
	h1 := forkWith(t, c, forkRoot, "parse by hand", "test -f shared.txt")
	h2 := forkWith(t, c, forkRoot, "parse with a scanner", "test -f shared.txt")
	buildNode(t, c, h1, "shared.txt", "one\n")
	buildNode(t, c, h2, "shared.txt", "two\n")
	if !hasBlocked(c, handleOf(t, c, h1), "family_election") ||
		!hasBlocked(c, handleOf(t, c, h2), "family_election") {
		t.Errorf("both proved hypotheses must report family_election: %v", blockedOf(c))
	}
	if row := blockedWith(c, handleOf(t, c, h1), "family_election"); row == nil ||
		!strings.Contains(row.command, "wp pick") {
		t.Errorf("the reason must end in the election: %v", row)
	}

	// Every entry is actionable: a handle, at least one code, a sentence, and something to type.
	for _, row := range blockedOf(c) {
		if row.handle == "" || len(row.codes) == 0 || row.reason == "" || row.reason == "<nil>" {
			t.Errorf("a blocked entry is incomplete: %v", row)
		}
		if row.command != "wp next" && !strings.HasPrefix(row.command, "wp ") {
			t.Errorf("%s: command = %q, want a keystroke or wp next", row.handle, row.command)
		}
	}
}

func TestScenarioStreamMergedBlocksEverything(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	only := addNode(t, c, "one proved step", "test -f a.txt")
	buildNode(t, c, only, "a.txt", "done\n")
	c.ok("merge", "--yes")

	// The journal moved to the archive; asking about it is legitimate, and the answer is that nothing
	// in it is work any more.
	archived := filepath.Join(c.dir, dirName, "archive", "main.jsonl")
	if _, err := os.Stat(archived); err != nil {
		t.Fatalf("the merge did not archive the journal: %v", err)
	}
	rows := blockedOfStream(c, "main")
	if len(rows) == 0 {
		t.Fatal("a merged stream must report its nodes as blocked")
	}
	for _, row := range rows {
		if !slices.Contains(row.codes, "stream_merged") {
			t.Errorf("codes = %v, want stream_merged", row.codes)
		}
	}
}

type blockedRow struct {
	handle  string
	codes   []string
	reason  string
	command string
}

func blockedRows(doc map[string]any) []blockedRow {
	raw, _ := doc["blocked"].([]any)
	out := make([]blockedRow, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		codes, _ := m["codes"].([]any)
		row := blockedRow{
			handle:  fmt.Sprint(m["handle"]),
			reason:  fmt.Sprint(m["reason"]),
			command: fmt.Sprint(m["command"]),
		}
		for _, code := range codes {
			row.codes = append(row.codes, fmt.Sprint(code))
		}
		out = append(out, row)
	}
	return out
}

func blockedOf(c *harness) []blockedRow { return blockedRows(c.json("--json", "status")) }

func blockedOfStream(c *harness, feature string) []blockedRow {
	return blockedRows(c.json("--json", "status", "-s", feature))
}

func blockedWith(c *harness, handle, code string) *blockedRow {
	for _, row := range blockedOf(c) {
		if row.handle == handle && slices.Contains(row.codes, code) {
			got := row
			return &got
		}
	}
	return nil
}

func hasBlocked(c *harness, handle, code string) bool {
	for _, row := range blockedOf(c) {
		if row.handle == handle && slices.Contains(row.codes, code) {
			return true
		}
	}
	return false
}
