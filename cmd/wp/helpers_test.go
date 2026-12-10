package main

// Shared test helpers: one copy of each lookup, runner and writer the two harnesses need. The
// mirrored families they replace grew one copy per file before this file existed; a single home
// is how the next helper joins one family instead of starting another.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waypoint/internal/ledger"
)

// gitTestEnv is the environment every git invocation in the tests runs under: a fixed author and
// neither global nor system configuration, so a test repository depends on nothing outside itself.
func gitTestEnv() []string {
	return []string{
		"GIT_AUTHOR_NAME=wp test", "GIT_AUTHOR_EMAIL=wp@example.invalid",
		"GIT_COMMITTER_NAME=wp test", "GIT_COMMITTER_EMAIL=wp@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	}
}

// decode parses a command's JSON output, failing the test with the payload when it is not JSON.
func decode(t *testing.T, out string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	return doc
}

// nodeFor finds a node in the status output by anything it is printed under: its alias, its
// short handle or its full uuid. It reads output, it does not resolve ids.
func nodeFor(t *testing.T, c *harness, name string) map[string]any {
	t.Helper()
	for _, item := range c.json("status", "--json")["nodes"].([]any) {
		n := item.(map[string]any)
		if n["short"] == name || n["alias"] == name || n["id"] == name {
			return n
		}
	}
	t.Fatalf("node %s is not in the status output", name)
	return nil
}

// gitOut runs a git command in the test repository and returns its stdout.
func gitOut(t *testing.T, c *harness, args ...string) string {
	t.Helper()
	out, err := runIn(c.dir, nil, "git", args...).combined(t)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// gitIn runs git inside a directory of a test repository.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runIn(dir, nil, "git", args...).combined(t)
	if err != nil {
		t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
	}
	return out
}

// write puts a file into a test tree, creating the directories on the way, and returns the path.
func write(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

// writeFile puts a file at an exact path; the caller has already built the directories it needs.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// journalKinds counts the records of a stream by kind.
func journalKinds(t *testing.T, c *harness, feature string) map[ledger.Kind]int {
	t.Helper()
	records, err := c.journal(feature).ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	out := map[ledger.Kind]int{}
	for _, rec := range records {
		out[rec.Kind]++
	}
	return out
}

// archivedKinds counts the records of an archived stream by kind. A completed merge moves the
// journal out of streams/, so this is journalKinds read where the journal lives now.
func archivedKinds(t *testing.T, c *harness, feature string) map[ledger.Kind]int {
	t.Helper()
	path := filepath.Join(c.dir, dirName, "archive", feature+".jsonl")
	records, err := ledger.New(feature, path, ledger.NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("replay the archived journal: %v", err)
	}
	out := map[ledger.Kind]int{}
	for _, rec := range records {
		out[rec.Kind]++
	}
	return out
}

// stagedFilesIn lists the paths git holds staged in a working tree, empty when nothing is staged.
func stagedFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	out := strings.TrimSpace(gitIn(t, dir, "diff", "--cached", "--name-only"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// worktreeEntriesIn counts the worktrees git knows about in a working tree, the checkout itself
// included.
func worktreeEntriesIn(t *testing.T, dir string) int {
	t.Helper()
	list := strings.TrimSpace(gitIn(t, dir, "worktree", "list", "--porcelain"))
	if list == "" {
		return 0
	}
	return strings.Count(list, "worktree ")
}
