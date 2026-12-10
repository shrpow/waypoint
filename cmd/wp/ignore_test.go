package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One block instead of four lines, and the block has to keep the two things that belong in the
// repository tracked: the contract an agent reads, and the archived journals that are the changelog.
// Everything else wp grows stays out, including artefacts this release does not know yet.

// ignoreCheck asks git which rule decides for a path, and answers "ignored" only when that rule is
// not a negation: 'check-ignore -v' exits 0 for a match, including a match on a '!' line.
func ignoreCheck(t *testing.T, dir, path string) string {
	t.Helper()
	res := runIn(dir, nil, "git", "check-ignore", "-v", path).exec(t)
	out := strings.TrimSpace(res.stdout)
	rule := out
	if i := strings.LastIndex(out, "\t"); i >= 0 {
		rule = out[:i]
	}
	if j := strings.LastIndex(rule, ":"); j >= 0 {
		rule = rule[j+1:]
	}
	if rule == "" || strings.HasPrefix(strings.TrimSpace(rule), "!") {
		return ""
	}
	return out
}

// readOrDie returns a file's bytes or ends the test.
func readOrDie(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func assertIgnored(t *testing.T, dir, path string, want bool) {
	t.Helper()
	out := ignoreCheck(t, dir, path)
	if want && out == "" {
		t.Errorf("%s must be ignored by .gitignore", path)
	}
	if !want && out != "" {
		t.Errorf("%s must NOT be ignored, matched by: %s", path, out)
	}
}

func TestScenarioInitWritesIgnoreBlock(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	raw, err := os.ReadFile(filepath.Join(c.dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	text := string(raw)
	for _, rule := range ignoreBlock {
		if !strings.Contains(text, rule+"\n") {
			t.Errorf("the block is missing %q:\n%s", rule, text)
		}
	}
	// The order is the semantics: negations only work after the directory itself stays unexcluded,
	// so ".waypoint/*" must come first and the archive re-ignore last.
	if strings.Index(text, dirName+"/*") > strings.Index(text, "!"+dirName+"/archive/") {
		t.Error("the negations must follow the rule they open")
	}
	if strings.Contains(text, dirName+"/worktrees/") {
		t.Errorf("the legacy lines must not be written by this release:\n%s", text)
	}

	// And git agrees about each path, which is the point of the whole block.
	assertIgnored(t, c.dir, filepath.Join(dirName, "streams", "live.jsonl"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "worktrees", "main", "abcd1234", "main.go"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "active"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "config.local.json"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "archive", "old.jsonl.lock"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "AGENTS.md"), false)
	assertIgnored(t, c.dir, filepath.Join(dirName, "archive", "old.jsonl"), false)
	assertIgnored(t, c.dir, filepath.Join(dirName, "config.json"), false)
}

func TestScenarioInitIsIdempotent(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	raw, err := os.ReadFile(filepath.Join(c.dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	before := string(raw)

	second := c.ok("init")
	if !strings.Contains(second, "Already initialized") {
		t.Errorf("the second init did not report the layout as settled:\n%s", second)
	}
	after, err := os.ReadFile(filepath.Join(c.dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(after) != before {
		t.Errorf("the second init rewrote .gitignore:\n%s\n---\n%s", before, after)
	}
	// A third run, with --force, still changes nothing about the ignore file.
	before2 := before
	out := c.ok("init", "--force")
	if strings.Contains(out, ".gitignore added") || strings.Contains(out, "rewrote") {
		t.Errorf("--force rewrote the block:\n%s", out)
	}
	afterForce, err := os.ReadFile(filepath.Join(c.dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(afterForce) != before2 {
		t.Errorf("--force changed .gitignore:\n%s\n---\n%s", before2, afterForce)
	}
}

func TestScenarioInitMigratesOldIgnoreBlock(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	path := filepath.Join(c.dir, ".gitignore")

	// The repository carries the 0.2.0 lines plus the developer's own rules.
	legacy := "*.test\n\n# wp: isolated node worktrees\n.waypoint/worktrees/\n.waypoint/streams/*.lock\n.waypoint/archive/*.lock\n.waypoint/active\n\n/vendor/\n"
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	out := c.ok("init")
	if !strings.Contains(out, "rewrote the wp block") {
		t.Errorf("the migration must be reported:\n%s", out)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(raw)
	for _, gone := range []string{".waypoint/worktrees/", ".waypoint/streams/*.lock", ".waypoint/active"} {
		if strings.Contains(text, gone) {
			t.Errorf("the legacy rule %q survived the migration:\n%s", gone, text)
		}
	}
	// The developer's own rules are untouched, in place and unchanged.
	for _, kept := range []string{"*.test", "/vendor/"} {
		if !strings.Contains(text, kept) {
			t.Errorf("the migration lost the developer's %q:\n%s", kept, text)
		}
	}
	for _, rule := range ignoreBlock {
		if !strings.Contains(text, rule+"\n") {
			t.Errorf("the new block is missing %q:\n%s", rule, text)
		}
	}
	// A second init after a migration touches nothing.
	before := string(readOrDie(t, path))
	c.ok("init")
	if after := string(readOrDie(t, path)); after != before {
		t.Errorf("the migrated file was rewritten again:\n%s\n---\n%s", before, after)
	}
	assertIgnored(t, c.dir, filepath.Join(dirName, "streams", "x.jsonl"), true)
	assertIgnored(t, c.dir, filepath.Join(dirName, "AGENTS.md"), false)
}
