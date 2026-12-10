package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/graph"
)

// M4 (part one): reactivity. Editing an atom invalidates what depended on it, forking
// explores an alternative, and replay moves finished work onto new parents.

// buildNode starts a node, writes a file into its sandbox and verifies it through the real
// verify command.
func buildNode(t *testing.T, c *harness, handle, file, content string) string {
	t.Helper()
	sandbox := strings.TrimSpace(c.ok("start", handle))
	if file != "" {
		if err := os.WriteFile(filepath.Join(sandbox, file), []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	doc := c.json("verify", "--json", handle)
	if doc["status"] != "VERIFIED" {
		t.Fatalf("node %s did not verify: %v\nlog: %v", handle, doc["status"],
			doc["check"].(map[string]any)["log"])
	}
	return sandbox
}

func handleOf(t *testing.T, c *harness, id string) string {
	t.Helper()
	for _, item := range c.json("status", "--json")["nodes"].([]any) {
		n := item.(map[string]any)
		if n["id"] == id || n["short"] == id || n["alias"] == id {
			if alias, ok := n["alias"].(string); ok && alias != "" {
				return alias
			}
			return n["short"].(string)
		}
	}
	t.Fatalf("no node %s", id)
	return ""
}

func statuses(t *testing.T, c *harness) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, item := range c.json("status", "--json")["nodes"].([]any) {
		n := item.(map[string]any)
		out[n["short"].(string)] = n["status"].(string)
		out[n["id"].(string)] = n["status"].(string)
	}
	return out
}

func TestScenarioEditCascadesInvalidation(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	a := addNode(t, c, "parse the header", "test -f shared.txt")
	b := addNode(t, c, "validate expiry", "test -f shared.txt", a)
	cc := addNode(t, c, "wire it", "test -f shared.txt", b)
	d := addNode(t, c, "unrelated docs", "test -f docs.md") // independent branch

	// Give every node a snapshot so invalidation costs real work.
	for _, h := range []string{a, b, cc} {
		buildNode(t, c, h, "shared.txt", "content of "+h+"\n")
	}
	buildNode(t, c, d, "docs.md", "documentation\n")
	before := statuses(t, c)
	for _, h := range []string{a, b, cc} {
		if before[h] != "VERIFIED" {
			t.Fatalf("fixture: %s = %s, want VERIFIED", h, before[h])
		}
	}

	out := c.ok("edit", a, "parse the header and the signature")
	for _, want := range []string{"STALE", "invalidated 3 node(s)", "needs replay", "parse the header and the signature"} {
		if !strings.Contains(out, want) {
			t.Errorf("wp edit output is missing %q:\n%s", want, out)
		}
	}

	after := statuses(t, c)
	if after[a] != "STALE" || after[b] != "STALE" || after[cc] != "STALE" {
		t.Errorf("statuses after the edit = %v, want the whole chain STALE", after)
	}
	if after[d] != "VERIFIED" {
		t.Errorf("an independent node must not be invalidated, got %s", after[d])
	}

	doc := c.json("status", "--json")
	for _, item := range doc["nodes"].([]any) {
		n := item.(map[string]any)
		if n["short"] == cc {
			if n["stale_cause"] == "" {
				t.Errorf("the cascade must record what invalidated a node: %v", n)
			}
			if n["attempts"] != float64(0) {
				t.Errorf("invalidated work gets a fresh attempt budget, got %v", n["attempts"])
			}
		}
	}

	// wp next offers the chain for replay rather than pretending it is finished.
	next := c.json("next", "--json")["nodes"].([]any)
	if len(next) != 3 {
		t.Fatalf("wp next after the edit = %d nodes, want the three invalidated ones", len(next))
	}
	if d := nodeFor(t, c, d); d["status"] != "VERIFIED" {
		t.Errorf("the independent node = %v, want VERIFIED", d["status"])
	}
	for _, item := range next {
		n := item.(map[string]any)
		if n["status"] != "STALE" {
			t.Errorf("next node = %v", n["status"])
		}
		want := "start"
		if n["worktree"] != "" {
			want = "replay"
		}
		if n["action"] != want {
			t.Errorf("node %v action = %v, want %v", n["short"], n["action"], want)
		}
	}

	// The journal holds one edit plus one invalidation per affected node, appended to the
	// records of the verified chain.
	if lines := c.journalLineCount("main"); lines < 3+3+3+1+3 {
		t.Errorf("the journal has %d records, want the setup plus the edit and its cascade", lines)
	}
}

func TestScenarioEditGuards(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f a.txt")

	if code, _, stderr := c.run("--json", "edit", node); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("an edit with no changes must be refused: %d %s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "edit", node, "  "); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("an empty intent must be refused: %d %s", code, stderr)
	}
	if _, _, stderr := c.run("--json", "edit", node, "new intent", "--invariant", "  "); !strings.Contains(stderr, string(CodeInvariant)) {
		t.Errorf("an empty invariant must be refused: %s", stderr)
	}
	if code, _, stderr := c.run("--json", "edit", "deadbeef", "x"); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("unknown id: %d %s", code, stderr)
	}

	// Changing only the invariant is a legitimate edit.
	out := c.json("edit", "--json", node, "--invariant", "test -f b.txt")
	if !hasChange(out, "invariant") || hasChange(out, "intent") {
		t.Errorf("changed = %v, want only the invariant", out["changed"])
	}
	if nodeFor(t, c, node)["invariant"] != "test -f b.txt" {
		t.Errorf("the invariant was not updated: %v", nodeFor(t, c, node)["invariant"])
	}
	// The status canvas no longer repeats invariants. wp next states them for a node it is offering
	// to start, and wp inspect always shows the live one.
	if !strings.Contains(c.ok("next"), handleOf(t, c, node)) {
		t.Error("wp next must still offer the edited node")
	}
	if !strings.Contains(c.ok("inspect", handleOf(t, c, node)), "test -f b.txt") {
		t.Error("wp inspect must show the new invariant")
	}
}

// hasChange reports whether a mutating command listed the field among what it changed.
func hasChange(doc map[string]any, field string) bool {
	list, _ := doc["changed"].([]any)
	for _, item := range list {
		if name, _ := item.(string); name == field {
			return true
		}
	}
	return false
}

func TestScenarioForkExploresAnAlternative(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	source := addNode(t, c, "parse with a regexp", "test -f shared.txt")
	child := addNode(t, c, "use the parser", "test -f shared.txt", source)
	buildNode(t, c, source, "shared.txt", "regexp version\n")

	out := c.ok("fork", source, "parse by hand, no regexp")
	fork := strings.Fields(strings.SplitN(out, "\n", 2)[0])[0] // the handle the fork is printed by
	forkID := graphIDs(t, c)[fork]                             // and the uuid it is addressed by
	if !strings.Contains(out, "fork of   "+handleOf(t, c, source)) {
		t.Errorf("fork output:\n%s", out)
	}

	doc := nodeFor(t, c, fork)
	if doc["forked_from"] == "" {
		t.Error("the fork must record what it forks")
	}
	if doc["invariant"] != "test -f shared.txt" {
		t.Errorf("a fork should inherit the invariant, got %v", doc["invariant"])
	}
	if len(doc["parents"].([]any)) != 0 {
		t.Errorf("the source has no parents, so neither should the fork: %v", doc["parents"])
	}
	// The fork is a sibling: it does not become a child of the source, so the child of the
	// source is untouched by the experiment.
	if len(nodeFor(t, c, child)["parents"].([]any)) != 1 {
		t.Error("the dependency of the source must not gain a parent from the fork")
	}
	if got := statuses(t, c)[child]; got != "READY" {
		t.Errorf("child status = %v, want READY: the fork is a sibling and must not block the source's child", got)
	}
	if got := statuses(t, c)[source]; got != "VERIFIED" {
		t.Errorf("the fork must not change its source, got %v", got)
	}

	// Both variants are workable at once, which is the point of a fork.
	c.ok("edit", source, "--invariant", "test -f shared.txt") // recheck the source too
	next := c.json("next", "--json")["nodes"].([]any)
	handles := map[string]bool{}
	for _, item := range next {
		handles[item.(map[string]any)["short"].(string)] = true
	}
	if !handles[fork] {
		t.Errorf("the fork must be offered as work: %v", handles)
	}
	forked := c.json("fork", "--json", forkID, "cache the parse result", "--invariant", "test -f cache.txt")
	second := forked["node"].(map[string]any)["short"].(string)
	if forked["fork_of"] != fork {
		t.Errorf("fork_of = %v, want %s", forked["fork_of"], fork)
	}
	if nodeFor(t, c, second)["invariant"] != "test -f cache.txt" {
		t.Error("--invariant must override the inherited one")
	}

	// Guards.
	if code, _, stderr := c.run("--json", "fork", "deadbeef", "x"); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("fork of an unknown node: %d %s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "fork", source); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("fork without an intent: %d %s", code, stderr)
	}
}

// TestScenarioForkIsUncappedButElected replaces the numeric cap 'wp fork --limit' used to impose.
// A cap at creation time measured the wrong thing: a hundred hypotheses are harmless while nobody
// pretends two of them are the answer, and one flag that silently refuses an experiment is a gate
// nobody can reason about. The refusal now happens where the contradiction is: at the merge.
func TestScenarioForkIsUncappedButElected(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	source := addNode(t, c, "parse with a regexp", "test -f shared.txt")

	first := c.json("fork", "--json", source, "parse by hand")
	sibling, _ := first["node"].(map[string]any)["id"].(string)
	if sibling == "" {
		t.Fatalf("the first fork was refused: %v", first)
	}
	if len(first["variants"].([]any)) != 2 {
		t.Errorf("variants = %v, want the source and its fork", first["variants"])
	}
	// A fork of a fork competes for the same step, so the family counts as one group.
	second := c.json("fork", "--json", sibling, "parse with a state machine")
	if len(second["variants"].([]any)) != 3 {
		t.Errorf("the family must grow together: %v", second["variants"])
	}
	// No number is asked for, and none is needed: the experiment is as wide as the question.
	third := c.json("fork", "--json", sibling, "parse with a hand-written scanner")
	if len(third["variants"].([]any)) != 4 {
		t.Errorf("variants = %v, want a fourth hypothesis", third["variants"])
	}

	// The retired flag is refused by name, and the answer says what the command really takes.
	if code, _, stderr := c.run("--json", "fork", source, "x", "--limit", "3"); code != exitUser ||
		!strings.Contains(stderr, "flag provided but not defined: -limit") {
		t.Errorf("--limit must be gone by name: %d\n%s", code, stderr)
	}

	// The gate moved to where the contradiction is: verified siblings of one family block the
	// assembly until 'wp pick' names the answer. Every hypothesis is proved, so the only thing the
	// merge can object to is the contradiction itself.
	variants, _ := third["variants"].([]any)
	if len(variants) != 4 {
		t.Fatalf("variants = %v, want four proved hypotheses", third["variants"])
	}
	for _, v := range variants {
		id, _ := v.(string)
		if id == "" {
			t.Fatalf("the variant list holds %v", v)
		}
		buildNode(t, c, id, "shared.txt", "worked\n")
	}
	if code, _, stderr := c.run("--json", "merge"); code != exitUser ||
		!strings.Contains(stderr, "wp pick") {
		t.Fatalf("two proved hypotheses of one step must block the merge: %d\n%s", code, stderr)
	}
}

func TestScenarioReplayMovesFinishedWorkOntoNewParents(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "write the shared helper", "test -f shared.txt")
	b := addNode(t, c, "use the helper", "test -f shared.txt && test -f use.txt", a)

	sandboxA := buildNode(t, c, a, "shared.txt", "helper v1\n")
	sandboxB := buildNode(t, c, b, "use.txt", "uses the helper\n")
	fixCode, fixOut, fixErr := c.run("verify", b)
	if fixCode != exitOK {
		t.Fatalf("re-verifying B must stay green: %d\n%s\n%s", fixCode, fixOut, fixErr)
	}
	oldB := nodeFor(t, c, b)["commit"].(string)

	// The requirement changes upstream: A is re-described and rebuilt with a new helper.
	c.ok("edit", a, "write the shared helper with a cache")
	if statuses(t, c)[b] != "STALE" {
		t.Fatalf("B must be STALE after its parent was edited, got %s", statuses(t, c)[b])
	}
	if err := os.WriteFile(filepath.Join(sandboxA, "shared.txt"), []byte("helper v2 with cache\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	replayCodeA, replayOutA, replayErrA := c.run("verify", a)
	if replayCodeA != exitOK {
		t.Fatalf("A must verify again: %d\n%s\n%s", replayCodeA, replayOutA, replayErrA)
	}
	newA := nodeFor(t, c, a)["base_commit"].(string)
	if newA == "" {
		t.Fatal("A lost its snapshot")
	}

	doc := c.json("replay", "--json", b, "--timeout", "60s")
	if doc["conflict"] != false {
		t.Fatalf("the replay conflicted: %v\n%v", doc["conflict"], doc["detail"])
	}
	if doc["status"] != "VERIFIED" {
		t.Fatalf("after a clean replay the node must be re-checked: %v\nlog: %v",
			doc["status"], doc["check"].(map[string]any)["log"])
	}
	if doc["carried"].(float64) != 1 {
		t.Errorf("carried = %v, want the single commit of the node", doc["carried"])
	}

	content, err := os.ReadFile(filepath.Join(sandboxB, "shared.txt"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// The sandbox now holds the new parent content, and the node's own commit on top of it.
	if !strings.Contains(string(content), "helper v2 with cache") {
		t.Errorf("the replayed sandbox still has the old parent content:\n%s", content)
	}
	if use, uerr := os.ReadFile(filepath.Join(sandboxB, "use.txt")); uerr != nil ||
		!strings.Contains(string(use), "uses the helper") {
		t.Errorf("the replay lost the node's own work: %v\n%s", uerr, use)
	}
	replayed := nodeFor(t, c, b)
	if replayed["commit"] == oldB {
		t.Error("the replayed node must point at a new commit")
	}
	if replayed["base_commit"] == "" || replayed["base_commit"] == nodeFor(t, c, b)["commit"] {
		t.Error("the replay must record the new base and the new snapshot")
	}
	if !strings.Contains(c.ok("status"), "VERIFIED") {
		t.Error("status should show the replayed node as verified")
	}
	// The pre-replay snapshot stays readable from the journal.
	history := c.json("inspect", b, "--json")["node"].(map[string]any)["history"].([]any)
	kinds := map[string]bool{}
	for _, h := range history {
		kinds[h.(map[string]any)["type"].(string)] = true
	}
	for _, want := range []string{"NODE_STALE", "NODE_REPLAYED", "CHECK_PASSED"} {
		if !kinds[want] {
			t.Errorf("the journal of the node is missing %s: %v", want, kinds)
		}
	}
	// The edit itself belongs to the parent's history, where its cause is recorded.
	aHistory := c.json("inspect", a, "--json")["node"].(map[string]any)["history"].([]any)
	foundEdit := false
	for _, h := range aHistory {
		if h.(map[string]any)["type"] == "NODE_EDITED" {
			foundEdit = true
		}
	}
	if !foundEdit {
		t.Error("the parent history must contain NODE_EDITED")
	}
}

func TestScenarioReplayConflictHealsInsteadOfCorrupting(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "own the shared file", "test -f shared.txt")
	b := addNode(t, c, "extend the shared file", "test -f shared.txt", a)

	sandboxA := buildNode(t, c, a, "shared.txt", "line one\nline two\n")
	sandboxB := strings.TrimSpace(c.ok("start", b))
	// B rewrites the same lines as its parent did.
	if err := os.WriteFile(filepath.Join(sandboxB, "shared.txt"), []byte("line one\nB rewrote line two\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if vCode, _, _ := c.run("verify", b); vCode != exitOK {
		t.Fatal("B should verify on the original parent content")
	}

	// The parent rewrites those lines differently, then B must be moved.
	c.ok("edit", a, "own the shared file, rewritten")
	if err := os.WriteFile(filepath.Join(sandboxA, "shared.txt"), []byte("line one\nA rewrote line two\nline three\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if vCode2, _, _ := c.run("verify", a); vCode2 != exitOK {
		t.Fatal("A must verify its new content")
	}

	code, stdout, stderr := c.run("--json", "replay", b)
	if code != exitUser {
		t.Fatalf("a conflicted replay should exit %d, got %d\n%s", exitUser, code, stderr)
	}
	doc := decode(t, stdout)
	if doc["conflict"] != true {
		t.Fatalf("the document must report the conflict: %v", doc)
	}
	if !strings.Contains(stderr, string(CodeConflict)) {
		t.Errorf("stderr should carry the conflict code:\n%s", stderr)
	}
	if !strings.Contains(strings.Join(anyStrings(doc["conflict_files"]), ","), "shared.txt") {
		t.Errorf("the conflicted file must be named: %v", doc["conflict_files"])
	}
	after := nodeFor(t, c, b)
	if after["status"] != "HEALING" {
		t.Errorf("a conflicted replay leaves the node %v, want HEALING", after["status"])
	}
	if !strings.Contains(after["log"].(string), "conflict") &&
		!strings.Contains(strings.ToLower(after["log"].(string)), "conflict") {
		t.Errorf("the stored log must explain the conflict:\n%v", after["log"])
	}
	// The sandbox is left in a usable state: no half-applied cherry-pick.
	if status := strings.TrimSpace(gitIn(t, sandboxB, "status", "--porcelain")); status != "" {
		t.Errorf("a conflicted replay must leave a clean sandbox: %q", status)
	}
	if _, err := os.Stat(filepath.Join(sandboxB, ".git", "CHERRY_PICK_HEAD")); err == nil {
		if _, err := os.Stat(filepath.Join(mustGitDir(sandboxB), "CHERRY_PICK_HEAD")); err == nil {
			t.Error("the cherry-pick was not aborted")
		}
	}
	// The node is workable again: heal it and verify.
	if !strings.Contains(c.ok("next"), handleOf(t, c, b)) {
		t.Error("a conflicted node must be offered again")
	}
	if err := os.WriteFile(filepath.Join(sandboxB, "shared.txt"),
		[]byte("line one\nA rewrote line two\nB rewrote line two\nline three\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if vCode, _, _ := c.run("verify", b); vCode != exitOK {
		t.Error("after resolving the conflict by hand, verify must go green")
	}
}

func mustGitDir(dir string) string {
	out, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return dir
	}
	field := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "gitdir:"))
	return field
}

func anyStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestScenarioReplayGuards(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "root node", "test -f a.txt")
	b := addNode(t, c, "child node", "test -f a.txt", a)
	blocked := addNode(t, c, "a step that never passes", "exit 1")

	for _, tc := range []struct {
		name string
		args []string
		code Code
		want string
	}{
		{"nothing to replay on a ready node", []string{"replay", a}, CodeState, "is READY, nothing to replay"},
		{"unknown id", []string{"replay", "deadbeef"}, CodeUnknownNode, ""},
		{"missing id", []string{"replay"}, CodeBadArgs, ""},
		{"child before its parent", []string{"replay", b}, CodeState, "is PENDING, nothing to replay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, stderr := c.run(append([]string{"--json"}, tc.args...)...)
			if code != exitUser || !strings.Contains(stderr, string(tc.code)) {
				t.Errorf("exit %d, stderr %s, want %s", code, stderr, tc.code)
			}
			if tc.want != "" && !strings.Contains(stderr, tc.want) {
				t.Errorf("the refusal must state the status and the reason %q:\n%s", tc.want, stderr)
			}
		})
	}

	// A BLOCKED node is a human's, not a replay's: it has a snapshot and no permission to move it.
	c.ok("start", blocked)
	for i := 0; i < graph.MaxAttempts; i++ {
		_, _, _ = c.run("verify", blocked)
	}
	if statuses(t, c)[blocked] != graph.StatusBlocked.String() {
		t.Fatalf("fixture: %s = %s, want BLOCKED", blocked, statuses(t, c)[blocked])
	}
	if code, _, stderr := c.run("--json", "replay", blocked); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) ||
		!strings.Contains(stderr, "is BLOCKED, nothing to replay") {
		t.Errorf("replaying a blocked node must be refused with its status: %d\n%s", code, stderr)
	}

	// VERIFIED without drift is still refused, and by name: the node has a patch, and the parents
	// simply did not move, so a replay would rewrite a snapshot for nothing. The old refusal said
	// "nothing to replay", which reads like the command cannot move verified work at all - the
	// sentence that sent operators to 'wp edit' to describe a requirement that had not changed.
	sandboxA := buildNode(t, c, a, "a.txt", "content\n")
	if statuses(t, c)[a] != graph.StatusVerified.String() {
		t.Error("fixture: A should be VERIFIED")
	}
	// A root node has no parents, so there is nothing it could be drifted from. The report of the
	// drift is the sibling node's job (drift-visible); this node owns the acceptance rule.
	if code, _, stderr := c.run("--json", "replay", a); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) ||
		!strings.Contains(stderr, "is VERIFIED") || !strings.Contains(stderr, "no drift") {
		t.Errorf("replaying an undrifted verified node must name the missing drift: %d\n%s", code, stderr)
	}

	// The same for a node waiting behind a review gate that nobody has moved yet.
	gated := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f a.txt && test -f api.go", "--review",
		"--after", a), "\n", 2)[0])[0]
	sandboxG := strings.TrimSpace(c.ok("start", gated))
	writeFile(t, filepath.Join(sandboxG, "api.go"), "package main\n")
	if out := c.ok("verify", gated); !strings.Contains(out, "REVIEW") {
		t.Fatalf("a gated node that passed must wait in REVIEW:\n%s", out)
	}
	if code, _, stderr := c.run("--json", "replay", gated); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) ||
		!strings.Contains(stderr, "is REVIEW") || !strings.Contains(stderr, "no drift") {
		t.Errorf("replaying a gated node with unmoved parents must be refused by name: %d\n%s", code, stderr)
	}

	// A refusal is a read: it moves no branch and writes no record.
	before := c.journalLineCount("main")
	if code, _, _ := c.run("--json", "replay", gated); code == exitOK {
		t.Fatal("precondition: this replay must still be refused")
	}
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("a refused replay wrote %d record(s), want 0", after-before)
	}

	// The moment a parent actually moves, the gate is no longer a trap: the same command on the
	// same node is accepted, and brings the node back to REVIEW rather than through the gate.
	writeFile(t, filepath.Join(sandboxA, "a.txt"), "content v2\n")
	if out := c.ok("verify", a); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the parent did not re-verify:\n%s", out)
	}
	// The parent snapshot moved, which is the precondition the next call must accept: the accepted
	// replay is the proof, because an undrifted REVIEW node is refused a few lines above.
	code, stdout, stderr := c.run("--json", "replay", gated, "--timeout", "60s")
	if code != exitOK {
		t.Fatalf("a drifted REVIEW node must be replayable, exit %d\n%s\n%s", code, stdout, stderr)
	}
	if doc := decode(t, stdout); doc["status"] != "REVIEW" {
		t.Errorf("replay status = %v, want the gate still open:\n%s", doc["status"], stderr)
	}
}
