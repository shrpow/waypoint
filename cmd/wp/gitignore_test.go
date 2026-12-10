package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScenarioInitIgnoresLockFiles keeps wp's own bookkeeping out of the developer's
// 'git status': sandboxes plus the advisory lock files beside journals, active and archived.
func TestScenarioInitIgnoresLockFiles(t *testing.T) {
	c := newInProcHarness(t)
	out := c.ok("init")
	if !strings.Contains(out, ".gitignore created") && !strings.Contains(out, ".gitignore added") {
		t.Fatalf("init should report writing the ignore block:\n%s", out)
	}

	raw, err := os.ReadFile(filepath.Join(c.dir, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	// One rule over the contents, then the negations that keep the durable parts tracked. The old
	// four-name list is gone: a rule per known artefact meant a new artefact each release.
	for _, want := range []string{".waypoint/*", "!.waypoint/AGENTS.md", "!.waypoint/archive/", ".waypoint/archive/*.lock"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf(".gitignore is missing %q:\n%s", want, raw)
		}
	}
	for _, gone := range []string{".waypoint/worktrees/", ".waypoint/streams/*.lock", ".waypoint/active"} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("the legacy rule %q must not be written anymore:\n%s", gone, raw)
		}
	}

	// A second init adds nothing, and a lock file that appears later stays ignored.
	again := c.ok("init")
	if !strings.Contains(again, "Already initialized") {
		t.Errorf("re-running init must say the layout is already there:\n%s", again)
	}
	if out := gitIgnoreCheck(t, c.dir, ".waypoint/streams/.feat-x.jsonl.lock"); out == "" {
		t.Error("an active journal lock is not ignored")
	}
	if out := gitIgnoreCheck(t, c.dir, ".waypoint/archive/.feat-x.jsonl.lock"); out == "" {
		t.Error("an archived journal lock is not ignored")
	}
	// The point of the negations: the contract and the archived history are still tracked, and the
	// live journals, sandboxes and selection are not.
	for _, tracked := range []string{".waypoint/AGENTS.md", ".waypoint/archive/feat-x.jsonl"} {
		if out := gitIgnoreCheck(t, c.dir, tracked); out != "" && !strings.Contains(out, "!") {
			t.Errorf("%s must stay trackable, matched by %q", tracked, out)
		}
	}
	for _, junk := range []string{".waypoint/streams/feat-x.jsonl", ".waypoint/active", ".waypoint/worktrees/feat-x/abcd1234/main.go"} {
		if out := gitIgnoreCheck(t, c.dir, junk); out == "" {
			t.Errorf("%s must be ignored", junk)
		}
	}
}

// gitIgnoreCheck asks git itself which ignore rule matched a path. It returns an empty
// string when git says the path is not ignored (exit code 1).
func gitIgnoreCheck(t *testing.T, dir, path string) string {
	t.Helper()
	out := runIn(dir, nil, "git", "check-ignore", "-v", path).exec(t)
	if out.code != 0 {
		return ""
	}
	return out.stdout
}

// TestScenarioSnapshotLeavesIgnoredFilesOut drives a node whose sandbox holds three kinds of
// files: the change the node made, artefacts the project's .gitignore hides, and wp's own state
// left there by a stray run inside the sandbox. The snapshot - and with it the diff every later
// command reports and everything wp merge assembles - must be the change alone.
func TestScenarioSnapshotLeavesIgnoredFilesOut(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	// The project ignores build noise; wp's block covers its own state.
	appendToFile(t, filepath.Join(c.dir, ".gitignore"), "*.log\nbuild/\n")
	c.ok("add", "warm the stream", "--invariant", "true")
	gitOut(t, c, "add", "-A")
	gitOut(t, c, "commit", "-qm", "wp layout, contract and journal become tracked content")
	// A stream based on that commit, so every sandbox of it checks wp's state out.
	c.ok("stream", "new", "feat-journal")
	node := addNode(t, c, "add the endpoint", "test -f endpoint.go")
	sandbox := strings.TrimSpace(c.ok("start", node))
	base := nodeFor(t, c, node)["base_commit"].(string)
	// The layout commit carries the durable parts of wp's state — the contract and an archived
	// journal — and nothing else: the live journals fall under the ignore block from this release,
	// which is the FIRST of the two layers this test checks. The pathspec exclusion in Snapshot is
	// the second, and the one that holds even in a repository that never ran 'wp init'.
	journal := filepath.Join(sandbox, ".waypoint", "AGENTS.md")
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("the sandbox should hold the tracked archive: %v", err)
	}

	// The node's work, then everything that is not work.
	writeIn(t, sandbox, "endpoint.go", "package main\n")
	writeIn(t, sandbox, "coverage.log", "noise\n")
	writeIn(t, sandbox, filepath.Join("build", "out.bin"), "noise\n")
	// Layer one: a stray 'wp' run inside the sandbox leaves a live journal beside the real one. The
	// ignore block covers it, so 'git add -A' would not have taken it even without a pathspec.
	writeIn(t, sandbox, filepath.Join(".waypoint", "streams", "stray.jsonl"), "{\"kind\":\"node_added\"}\n")
	if out := gitIgnoreCheck(t, sandbox, filepath.Join(".waypoint", "streams", "stray.jsonl")); out == "" {
		t.Fatal("the premise of this check is that the block ignores live journals")
	}
	// Layer two is the one that holds when no rule does: the contract IS tracked (the block opens it
	// back up), so editing it in a sandbox would be staged by 'git add -A'. The pathspec exclusion is
	// what keeps wp's own directory out of a node snapshot regardless.
	appendToFile(t, journal, "\n// touched inside the sandbox\n")

	doc := verifyJSON(t, c, node)
	if doc["passed"] != true {
		t.Fatalf("the node did not verify: %v", doc)
	}

	// The snapshot is the change and nothing else.
	if patch := strings.Fields(gitIn(t, sandbox, "diff", "--name-only", base+"..HEAD")); len(patch) != 1 ||
		patch[0] != "endpoint.go" {
		t.Errorf("the snapshot changes %v, want endpoint.go alone", patch)
	}
	tree := strings.Split(strings.TrimSpace(gitIn(t, sandbox, "ls-tree", "-r", "--name-only", "HEAD")), "\n")
	for _, unwanted := range []string{"coverage.log", "build/out.bin",
		"touched inside the sandbox"} {
		if hasPath(tree, unwanted) {
			t.Errorf("the snapshot tree holds %q: %v", unwanted, tree)
		}
	}
	// Excluding wp's state is not rewriting it: the journal the base commit tracked is still in the
	// tree, with the records the base commit had, not the one the sandbox grew.
	if !hasPath(tree, filepath.Join(".waypoint", "AGENTS.md")) {
		t.Errorf("the tracked contract vanished from the snapshot: %v", tree)
	}
	if moved := strings.TrimSpace(gitIn(t, sandbox, "diff", "--name-only", base+"..HEAD", "--", ".waypoint")); moved != "" {
		t.Errorf("the snapshot changed wp state: %s", moved)
	}
	// Leaving them out is not deleting them: the sandbox still holds every artefact.
	for _, kept := range []string{"coverage.log", filepath.Join("build", "out.bin"),
		filepath.Join(".waypoint", "streams", "stray.jsonl")} {
		if _, err := os.Stat(filepath.Join(sandbox, kept)); err != nil {
			t.Errorf("%s was taken out of the sandbox instead of out of the snapshot: %v", kept, err)
		}
	}
	// The diff an agent reads agrees with the commit it came from.
	if diff := c.json("inspect", node, "--diff", "--json")["node"].(map[string]any)["diff"].(string); !strings.Contains(diff, "endpoint.go") ||
		strings.Contains(diff, ".waypoint") || strings.Contains(diff, "coverage.log") || strings.Contains(diff, "build/out.bin") {
		t.Errorf("the node diff is not the node's change:\n%s", diff)
	}

	// And state that no snapshot can record makes no node look dirty: re-verifying a node whose
	// sandbox only gathered more of it keeps the commit it already has, and says so.
	head := strings.TrimSpace(gitIn(t, sandbox, "rev-parse", "HEAD"))
	writeIn(t, sandbox, filepath.Join(".waypoint", "streams", "second.jsonl"), "{}\n")
	writeIn(t, sandbox, "notes.log", "more noise\n")
	code, stdout, stderr := c.run("--json", "verify", node)
	if code != exitOK {
		t.Fatalf("wp verify on stray state exited %d\n%s\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "no new changes in the sandbox") {
		t.Errorf("wp took the stray state for work:\n%s", stderr)
	}
	if got := strings.TrimSpace(gitIn(t, sandbox, "rev-parse", "HEAD")); got != head {
		t.Errorf("a stray-state change re-snapshotted the node: %s -> %s", head, got)
	}
	if count := strings.TrimSpace(gitIn(t, sandbox, "rev-list", "--count", base+"..HEAD")); count != "1" {
		t.Errorf("the branch is %s commits ahead of the base, want 1", count)
	}
}

// writeIn puts a file, and any directory still missing above it, into a working tree.
func writeIn(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// appendToFile adds to an existing file, which is what a journal writer does.
func appendToFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
}

func hasPath(paths []string, needle string) bool {
	for _, path := range paths {
		if path == filepath.ToSlash(needle) {
			return true
		}
	}
	return false
}
