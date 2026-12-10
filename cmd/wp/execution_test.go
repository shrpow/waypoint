package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/ledger"
)

// M2: isolation. These tests are the invariant of the milestone: a node starts in its own
// worktree, built from exactly the snapshots its parents produced.

// graphIDs reads the node uuids of a status document, keyed by every name the node is printed by.
func graphIDs(t *testing.T, c *harness) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, item := range c.json("status", "--json")["nodes"].([]any) {
		n := item.(map[string]any)
		out[n["short"].(string)] = n["id"].(string)
		out[n["id"].(string)] = n["id"].(string)
	}
	return out
}

// addNode plans a node and returns the full uuid a caller addresses it with: the printed handle is
// a label, and only an alias or a uuid is an input.
func addNode(t *testing.T, c *harness, intent, invariant string, after ...string) string {
	t.Helper()
	args := append([]string{"add", "--json", intent, "--invariant", invariant}, zipAfter(after...)...)
	return c.json(args...)["node"].(map[string]any)["id"].(string)
}

func zipAfter(ids ...string) []string {
	var out []string
	for _, id := range ids {
		out = append(out, "--after", id)
	}
	return out
}

// verifyNode records what wp verify will write in M3: a snapshot commit and a passing
// invariant. The test commits with git directly, which is exactly what the verifier does.
func verifyNode(t *testing.T, c *harness, handle string, write string, content string) string {
	t.Helper()
	node := nodeFor(t, c, handle)
	id := uuid.MustParse(node["id"].(string))
	worktree := node["worktree"].(string)
	if worktree == "" {
		t.Fatalf("node %s has no worktree to snapshot", handle)
	}
	dir := filepath.Join(c.dir, worktree)
	if write != "" {
		if err := os.WriteFile(filepath.Join(dir, write), []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "-c", "user.name=wp test", "-c", "user.email=wp@example.invalid", "commit", "-qm", "snapshot")
	commit := strings.TrimSpace(gitIn(t, dir, "rev-parse", "HEAD"))

	l := c.journal(nodeStream(t, c))
	mustRecord(t, l, ledger.KindNodeCommitted, id, ledger.NodeCommitted{Commit: commit})
	mustRecord(t, l, ledger.KindCheckPassed, id, ledger.CheckPassed{Cmd: "go test ./auth", DurationMS: 10})
	return commit
}

func nodeStream(t *testing.T, c *harness) string {
	t.Helper()
	doc := c.json("status", "--json")
	return doc["stream"].(string)
}

// byName indexes node objects by every name they are printed under: the short handle, the alias
// and the full uuid. A test holding any of them finds the node.
func byName(nodes []any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, item := range nodes {
		n := item.(map[string]any)
		out[n["short"].(string)] = n
		out[n["id"].(string)] = n
		if alias, ok := n["alias"].(string); ok && alias != "" {
			out[alias] = n
		}
	}
	return out
}

func TestScenarioNextListsWorkableNodes(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	root := addNode(t, c, "parse the token header", "go test ./auth -run TestParse")
	child := addNode(t, c, "validate expiry", "go test ./auth -run TestExpiry", root)
	gated := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "go test ./api -run TestAPI", "--review"), "\n", 2)[0])[0]
	// The three ids address the nodes; the two handles are what wp prints for them.
	rootHandle, childHandle := handleOf(t, c, root), handleOf(t, c, child)

	doc := c.json("next", "--json")
	nodes := doc["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("wp next lists %d nodes, want the two roots (a PENDING child is not workable)", len(nodes))
	}
	handles := byName(nodes)
	if _, ok := handles[rootHandle]; !ok {
		t.Errorf("the ready root must be listed: %v", handles)
	}
	if _, ok := handles[gated]; !ok {
		t.Errorf("independent nodes are listed together for parallel work: %v", handles)
	}
	if _, ok := handles[childHandle]; ok {
		t.Error("a node waiting for an unverified parent must not be offered")
	}
	if handles[rootHandle]["action"] != "start" || handles[rootHandle]["command"] != "wp start "+rootHandle {
		t.Errorf("READY must suggest wp start, got %v / %v", handles[rootHandle]["action"], handles[rootHandle]["command"])
	}
	if handles[rootHandle]["status"] != "READY" {
		t.Errorf("status = %v", handles[rootHandle]["status"])
	}
	if doc["count"].(float64) != 2 {
		t.Errorf("count = %v", doc["count"])
	}

	text := c.ok("next")
	for _, want := range []string{rootHandle, "READY", "parse the token header", "wp start " + rootHandle} {
		if !strings.Contains(text, want) {
			t.Errorf("wp next text is missing %q:\n%s", want, text)
		}
	}

	// Verifying the parent unblocks the child, and a healing node is offered as heal.
	c.ok("start", root)
	verifyNode(t, c, root, "auth.go", "package auth\n")
	childHandle = handleOf(t, c, child)
	doc = c.json("next", "--json")
	handles = byName(doc["nodes"].([]any))
	if _, ok := handles[rootHandle]; ok {
		t.Error("a VERIFIED node must leave the workable list")
	}
	if handles[childHandle]["status"] != "READY" {
		t.Errorf("the child of a verified parent = %v, want READY", handles[childHandle]["status"])
	}

	failing := uuid.MustParse(handles[childHandle]["id"].(string))
	mustRecord(t, c.journal("main"), ledger.KindCheckFailed, failing,
		ledger.CheckFailed{Cmd: "go test", Attempt: 1, Log: "FAIL: expiry not checked"})
	doc = c.json("next", "--json")
	for _, item := range doc["nodes"].([]any) {
		n := item.(map[string]any)
		if n["short"] == childHandle {
			if n["status"] != "HEALING" || n["action"] != "heal" {
				t.Errorf("a node with a failed check = %v/%v, want HEALING and the heal action", n["status"], n["action"])
			}
			if !strings.Contains(n["command"].(string), "wp inspect") {
				t.Errorf("heal action should read the log first: %v", n["command"])
			}
			return
		}
	}
	t.Error("the healing node disappeared from wp next")
}

func TestScenarioNextWithNothingWorkable(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	out := c.ok("next")
	if !strings.Contains(out, "nothing to work on") {
		t.Errorf("empty stream: %q", out)
	}
	doc := c.json("next", "--json")
	if doc["count"].(float64) != 0 || len(doc["nodes"].([]any)) != 0 {
		t.Errorf("empty stream json = %v", doc)
	}

	// A blocked node is a stop for the agent, not work.
	id := addNode(t, c, "implement the parser", "go test ./auth -run TestParse")
	blocked := uuid.MustParse(id)
	l := c.journal("main")
	for attempt := 1; attempt <= 3; attempt++ {
		mustRecord(t, l, ledger.KindCheckFailed, blocked, ledger.CheckFailed{Cmd: "go test", Attempt: attempt, Log: "broken"})
	}
	doc = c.json("next", "--json")
	if len(doc["nodes"].([]any)) != 0 {
		t.Errorf("a BLOCKED node must not be listed: %v", doc["nodes"])
	}
	human := doc["needs_human"].([]any)
	if len(human) != 1 || human[0].(map[string]any)["short"] != handleOf(t, c, id) {
		t.Errorf("needs_human = %v, want the blocked node", human)
	}
	if !strings.Contains(c.ok("next"), "nothing to work on") {
		t.Error("text output must say there is nothing to do")
	}
	if !strings.Contains(c.ok("next"), "needs a human") {
		t.Error("a blocked node must be reported as needing a human")
	}
}

func TestScenarioStartCreatesAndReusesWorktree(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	id := addNode(t, c, "parse the header", "go test ./auth -run TestParse")
	short := handleOf(t, c, id)

	out := c.ok("start", id)
	path := strings.TrimSpace(out)
	if !filepath.IsAbs(path) {
		t.Fatalf("wp start must print an absolute path, got %q", out)
	}
	if !strings.HasPrefix(path, filepath.Join(c.dir, ".waypoint", "worktrees", "main")) {
		t.Errorf("the sandbox lives under .waypoint/worktrees/<stream>/: %q", path)
	}
	if _, err := os.Stat(filepath.Join(path, "a.go")); err != nil {
		t.Errorf("the worktree does not contain the repository: %v", err)
	}

	node := nodeFor(t, c, id)
	if node["status"] != "RUNNING" {
		t.Errorf("status = %v, want RUNNING", node["status"])
	}
	wt, _ := node["worktree"].(string)
	if wt == "" || !strings.Contains(wt, short) {
		t.Errorf("worktree = %v, want the journal to record the sandbox", node["worktree"])
	}
	if !strings.HasPrefix(node["branch"].(string), "wp/main/") {
		t.Errorf("branch = %v, want a temporary wp/<stream>/<handle> branch", node["branch"])
	}
	if len(node["base_commit"].(string)) != 40 {
		t.Errorf("base_commit = %v, want the resolved commit", node["base_commit"])
	}

	// Starting again is idempotent: same path, no second record in the journal.
	before := c.journalLineCount("main")
	again := strings.TrimSpace(c.ok("start", id))
	if again != path {
		t.Errorf("second start returned %q, want the same directory %q", again, path)
	}
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("the journal grew from %d to %d lines: reusing a sandbox must not re-record it", before, after)
	}

	// wp next no longer offers a running node, wp status shows the sandbox.
	if len(c.json("next", "--json")["nodes"].([]any)) != 0 {
		t.Error("a RUNNING node must not be listed as workable")
	}
	text := c.ok("status")
	if !strings.Contains(text, "RUNNING") || !strings.Contains(text, "worktrees/main/"+short) {
		t.Errorf("status should show the running node and its sandbox:\n%s", text)
	}

	// Full uuid works as the argument too.
	c.ok("start", node["id"].(string))
}

func TestScenarioStartRefusesWhatMustNotStart(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	parent := addNode(t, c, "parse the header", "go test ./auth -run TestParse")
	child := addNode(t, c, "validate expiry", "go test ./auth -run TestExpiry", parent)

	// A PENDING node has no parents verified: no snapshot exists to build on.
	code, _, stderr := c.run("--json", "start", child)
	if code != exitUser {
		t.Fatalf("starting a pending node exited %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, string(CodeState)) {
		t.Errorf("error = %s, want %s", stderr, CodeState)
	}
	if !strings.Contains(stderr, "PENDING") {
		t.Errorf("the message should name the state:\n%s", stderr)
	}

	if code, _, stderr := c.run("start", "deadbeef"); code != exitUser || !strings.Contains(stderr, "no node matches") {
		t.Errorf("unknown id: code %d, %s", code, stderr)
	}
	if code, _, _ := c.run("start"); code != exitUser {
		t.Errorf("missing id: exit %d, want %d", code, exitUser)
	}
	if _, _, stderr := c.run("--json", "start", parent, parent); !strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("two ids must be refused: %s", stderr)
	}
}

func TestScenarioStartCombinesParentSnapshots(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	left := addNode(t, c, "add the token parser", "go test ./auth -run TestParse")
	right := addNode(t, c, "add the keystore", "go test ./auth -run TestKeystore")

	c.ok("start", left)
	c.ok("start", right)
	commitLeft := verifyNode(t, c, left, "parser.go", "package auth\n")
	commitRight := verifyNode(t, c, right, "keystore.go", "package auth\n")

	join := addNode(t, c, "wire parser to keystore", "go test ./auth -run TestWiring", left, right)
	c.ok("next")
	path := strings.TrimSpace(c.ok("start", join))

	// The node that waits for both branches must see both changes.
	for _, file := range []string{"parser.go", "keystore.go"} {
		if _, err := os.Stat(filepath.Join(path, file)); err != nil {
			t.Errorf("the combined sandbox is missing %s: %v", file, err)
		}
	}
	node := nodeFor(t, c, join)
	if node["base_commit"] == commitLeft || node["base_commit"] == commitRight {
		t.Errorf("base_commit = %v, want a merge of both snapshots", node["base_commit"])
	}
	parents := strings.Fields(gitIn(t, path, "rev-list", "--parents", "-n", "1", "HEAD"))
	if len(parents) != 3 || parents[1] != commitLeft || parents[2] != commitRight {
		t.Errorf("the base commit parents = %v, want [%s %s]", shortCommitsForTest(parents),
			commitLeft[:8], commitRight[:8])
	}
	// The sandbox is on its own branch, not on the developer branch.
	branch := strings.TrimSpace(gitIn(t, path, "symbolic-ref", "--short", "HEAD"))
	if want := "wp/main/" + handleOf(t, c, join); branch != want {
		t.Errorf("sandbox branch = %q, want %s", branch, want)
	}
	if head := strings.TrimSpace(gitIn(t, path, "rev-parse", "HEAD")); head != node["base_commit"] {
		t.Errorf("sandbox HEAD = %s, want the base commit %v", head[:12], node["base_commit"])
	}
}

func TestScenarioStartReportsConflictingParentSnapshots(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	left := addNode(t, c, "write the config one way", "go test ./cfg -run TestA")
	right := addNode(t, c, "write the config the other way", "go test ./cfg -run TestB")

	c.ok("start", left)
	c.ok("start", right)
	verifyNode(t, c, left, "config.go", "package cfg\n\nconst Name = \"first\"\n")
	verifyNode(t, c, right, "config.go", "package cfg\n\nconst Name = \"second\"\n")

	join := addNode(t, c, "use the config", "go test ./cfg -run TestUse", left, right)
	code, _, stderr := c.run("--json", "start", join)
	if code != exitUser {
		t.Fatalf("a conflicting merge of parents must fail, got exit %d", code)
	}
	if !strings.Contains(stderr, string(CodeState)) {
		t.Errorf("error code missing: %s", stderr)
	}
	if !strings.Contains(stderr, "conflict") || !strings.Contains(stderr, "config.go") {
		t.Errorf("the message must name the conflict and the file:\n%s", stderr)
	}
	// No sandbox may be left behind for a node that could not be built.
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "worktrees", "main", join)); err == nil {
		t.Error("a failed start left a worktree directory")
	}
}

func TestScenarioStartWarnsAboutUncommittedWork(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	handle := addNode(t, c, "parse the header", "go test ./auth -run TestParse")

	// Decision 5: a dirty developer tree is a warning, not a blocker.
	if err := os.WriteFile(filepath.Join(c.dir, "scratch.txt"), []byte("unfinished\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, stdout, stderr := c.run("start", handle)
	if code != exitOK {
		t.Fatalf("start with a dirty tree exited %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "uncommitted changes") {
		t.Errorf("the warning is missing:\n%s", stderr)
	}
	path := strings.TrimSpace(stdout)
	if lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n"); len(lines) != 1 {
		t.Errorf("stdout must carry only the sandbox path, got %d lines: %q", len(lines), stdout)
	}
	if _, err := os.Stat(filepath.Join(path, "scratch.txt")); err == nil {
		t.Error("uncommitted work of the developer branch must not leak into the sandbox")
	}
}

// TestScenarioStartOnUnbornRepository: a branch exists before its first commit, so the
// graph can be planned, but a worktree needs a commit to check out.
func TestScenarioStartOnUnbornRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "feat/greenfield", dir)
	c := &harness{dir: dir, t: t}

	c.ok("init")
	handle := addNode(t, c, "plan the first move", "go test ./x -run TestPlan")
	doc := c.json("status", "--json")
	if doc["base_commit"] != "" || doc["stream"] != "feat-greenfield" {
		t.Errorf("planning without commits = %v/%v", doc["base_commit"], doc["stream"])
	}
	if !strings.Contains(doc["journal"].(string), "feat-greenfield.jsonl") {
		t.Errorf("journal = %v, want the stream file of the unborn branch", doc["journal"])
	}

	code, _, stderr := c.run("--json", "start", handle)
	if code != exitUser {
		t.Fatalf("start without any commit exited %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, string(CodeState)) || !strings.Contains(stderr, "no commits") {
		t.Errorf("the error must explain that a worktree needs a commit:\n%s", stderr)
	}
	// After the first commit the same start works.
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, dir, "add", "x.go")
	gitIn(t, dir, "commit", "-qm", "first")
	path := strings.TrimSpace(c.ok("start", handle))
	if _, err := os.Stat(filepath.Join(path, "x.go")); err != nil {
		t.Errorf("after the first commit the sandbox must contain it: %v", err)
	}
}

func TestScenarioStartResetsAfterSandboxDeletion(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	handle := addNode(t, c, "parse the header", "go test ./auth -run TestParse")
	path := strings.TrimSpace(c.ok("start", handle))

	// A human removes the directory; starting again must rebuild it on the same branch.
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	again := strings.TrimSpace(c.ok("start", handle))
	if again != path {
		t.Errorf("rebuilt sandbox path = %q, want %q", again, path)
	}
	if _, err := os.Stat(filepath.Join(again, "a.go")); err != nil {
		t.Errorf("the sandbox was not rebuilt: %v", err)
	}
}
