package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"waypoint/internal/ledger"
)

// The drift axis exists so that a proven node can be moved without lying about its requirement.
// A node whose parent snapshot moved after it verified used to be refused by 'wp replay' ("node is
// VERIFIED, nothing to replay"), which left 'wp edit' as the only way to relocate finished work -
// and an edit records a re-described atom nobody re-described. These scenarios walk the case the
// projection now names: green node, drifted base, a replay that carries the patch over - including
// a gated node that must come back to the gate, a conflict that must not eat the snapshot, the
// merged base of several parents, and the report that makes the drift findable in the first place.

func TestScenarioReplayMovesVerifiedOntoNewParents(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "write the shared helper", "test -f shared.txt")
	// Three conditions, so the child spends one attempt before it goes green. The budget it earned
	// is the thing a drift replay must not hand back: moving a patch is not a repair.
	b := handleOf(t, c, addNode(t, c, "use the helper",
		"test -f shared.txt && test -f use.txt && test -f ready.txt", a))

	sandboxA := buildNode(t, c, a, "shared.txt", "helper v1\n")

	sandboxB := strings.TrimSpace(c.ok("start", b))
	writeFile(t, filepath.Join(sandboxB, "use.txt"), "uses the helper\n")
	if code, _, stderr := c.run("verify", b); code != exitCheck {
		t.Fatalf("the fixture has to fail once to spend an attempt: %d\n%s", code, stderr)
	}
	writeFile(t, filepath.Join(sandboxB, "ready.txt"), "ready\n")
	if out := c.ok("verify", b); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the child did not verify:\n%s", out)
	}

	// The parent moves with no change of intent: the same requirement, new content, re-verified.
	// This is the state the old graph called "nothing to replay" and 'wp merge' called a conflict.
	writeFile(t, filepath.Join(sandboxA, "shared.txt"), "helper v2 with cache\n")
	if out := c.ok("verify", a); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the parent did not re-verify:\n%s", out)
	}

	drifted := nodeFor(t, c, b)
	if drifted["status"] != "VERIFIED" {
		t.Fatalf("a moved parent must not unprove the child, got %v", drifted["status"])
	}
	// The drift itself is reported by 'wp status' (tested by the drift-visible node, which is a
	// sibling, not an ancestor, of this one); what this node owns is that a VERIFIED node with a
	// moved parent is replayable at all, which the replay below proves.
	oldBase := drifted["base_commit"].(string)
	oldSnapshot := drifted["commit"].(string)
	if oldBase == "" || oldSnapshot == "" {
		t.Fatalf("fixture: the child must hold a base and a snapshot: %v", drifted)
	}
	if oldBase == nodeFor(t, c, a)["commit"] {
		t.Fatal("fixture: the parent snapshot must differ from the base the child was cut on")
	}
	if drifted["attempts"] != float64(1) {
		t.Fatalf("fixture: attempts = %v, want the one the failed check spent", drifted["attempts"])
	}

	doc := c.json("replay", "--json", b, "--timeout", "60s")
	if doc["conflict"] != false {
		t.Fatalf("the replay conflicted: %v\n%v", doc["conflict"], doc["detail"])
	}
	if doc["status"] != "VERIFIED" {
		t.Fatalf("a clean replay of a verified node must come back VERIFIED: %v\nlog: %v",
			doc["status"], doc["check"].(map[string]any)["log"])
	}
	if doc["carried"].(float64) != 1 {
		t.Errorf("carried = %v, want the single snapshot commit of the node", doc["carried"])
	}

	moved := nodeFor(t, c, b)
	if moved["commit"] == oldSnapshot || moved["commit"] == "" {
		t.Errorf("the replay must take a new snapshot, got %v (was %s)",
			moved["commit"], shortCommit(oldSnapshot))
	}
	// A single parent means the base is that parent's snapshot: the patch now stands on the state
	// the graph actually has, which is the whole point of releasing the node.
	if moved["base_commit"] != nodeFor(t, c, a)["commit"] {
		t.Errorf("base_commit = %v, want the parent's new snapshot", moved["base_commit"])
	}
	if moved["base_commit"] == oldBase {
		t.Errorf("the replay kept the old base %s", shortCommit(oldBase))
	}
	// The budget is the node's own: it spent one attempt before it passed, and a drifted parent is
	// not a new version of the atom.
	if moved["attempts"] != float64(1) {
		t.Errorf("attempts = %v after replaying a VERIFIED node, want the 1 it already spent",
			moved["attempts"])
	}

	// The move carried real work, not a rebuild: new parent content with the node's own files on
	// top of it.
	if got := readSandbox(t, sandboxB, "shared.txt"); !strings.Contains(got, "helper v2 with cache") {
		t.Errorf("the replayed sandbox still holds the old parent content:\n%s", got)
	}
	if got := readSandbox(t, sandboxB, "use.txt"); !strings.Contains(got, "uses the helper") {
		t.Errorf("the replay lost the node's own work: %s", got)
	}
	if got := readSandbox(t, sandboxB, "ready.txt"); !strings.Contains(got, "ready") {
		t.Errorf("the replay lost the file the second attempt added: %s", got)
	}

	// The journal says what happened, and only what happened: a replay and a re-check, with no
	// invalidation and no edit for a requirement that never changed.
	kinds := map[string]int{}
	for _, h := range c.json("inspect", b, "--json")["node"].(map[string]any)["history"].([]any) {
		kinds[h.(map[string]any)["type"].(string)]++
	}
	for _, want := range []string{"NODE_REPLAYED", "CHECK_PASSED"} {
		if kinds[want] == 0 {
			t.Errorf("the history of a replayed node is missing %s: %v", want, kinds)
		}
	}
	for _, unwanted := range []string{"NODE_STALE", "NODE_EDITED"} {
		if kinds[unwanted] != 0 {
			t.Errorf("a drifted node was never %s; the journal must not claim it was: %v", unwanted, kinds)
		}
	}

	// The snapshot the node stood on stays readable: the branch moved, the object did not vanish.
	if !commitExists(t, c.dir, oldSnapshot) {
		t.Errorf("the snapshot %.12s the node stood on before the replay is unreadable", oldSnapshot)
	}
}

// TestScenarioReplayVerifiedConflictKeepsTheSnapshot covers the case a moved parent turns into a
// real fight: the child rewrote the lines its parent later rewrote. A replay of proven work may
// not resolve that by destroying the snapshot it was proved with - the node goes to HEALING with
// its commit still recorded and still readable, exactly like a conflicted replay of invalidated
// work, and the operator finishes it by hand.
func TestScenarioReplayVerifiedConflictKeepsTheSnapshot(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "own the shared file", "test -f shared.txt")
	b := handleOf(t, c, addNode(t, c, "extend the shared file", "test -f shared.txt", a))

	sandboxA := buildNode(t, c, a, "shared.txt", "line one\nline two\n")
	sandboxB := strings.TrimSpace(c.ok("start", b))
	writeFile(t, filepath.Join(sandboxB, "shared.txt"), "line one\nB rewrote line two\n")
	if out := c.ok("verify", b); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the child did not verify:\n%s", out)
	}
	before := nodeFor(t, c, b)
	snapshot := before["commit"].(string)
	if snapshot == "" {
		t.Fatal("fixture: the child must hold a snapshot")
	}

	// The parent rewrites the same lines, without any change of requirement.
	writeFile(t, filepath.Join(sandboxA, "shared.txt"), "line one\nA rewrote line two\nline three\n")
	if out := c.ok("verify", a); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the parent did not re-verify:\n%s", out)
	}

	code, stdout, stderr := c.run("--json", "replay", b, "--timeout", "60s")
	if code != exitUser {
		t.Fatalf("a conflicted replay should exit %d, got %d\n%s\n%s", exitUser, code, stdout, stderr)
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
		t.Errorf("a conflicted replay of a VERIFIED node leaves it %v, want HEALING", after["status"])
	}
	// The snapshot the node was proved with is still the node's snapshot: the conflict abandoned
	// the move, not the work.
	if after["commit"] != snapshot {
		t.Errorf("commit = %v, want the verified snapshot %s kept",
			after["commit"], shortCommit(snapshot))
	}
	if !commitExists(t, c.dir, snapshot) {
		t.Errorf("the verified snapshot %.12s became unreadable", snapshot)
	}
	if !strings.Contains(strings.ToLower(after["log"].(string)), "conflict") {
		t.Errorf("the stored log must explain the conflict:\n%v", after["log"])
	}
	// The sandbox is left usable: no half-applied cherry-pick, and the node is workable again.
	if status := strings.TrimSpace(gitIn(t, sandboxB, "status", "--porcelain")); status != "" {
		t.Errorf("a conflicted replay must leave a clean sandbox: %q", status)
	}
	if !strings.Contains(c.ok("next"), b) {
		t.Error("a conflicted node must be offered again")
	}

	// Resolving by hand and verifying closes the loop: the node was never unproven, only unmoved.
	writeFile(t, filepath.Join(sandboxB, "shared.txt"),
		"line one\nA rewrote line two\nB rewrote line two\nline three\n")
	if out := c.ok("verify", b); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("verify after resolving the conflict must go green:\n%s", out)
	}
}

// TestScenarioReplayFromReview holds the review gate across a move. A node that passed behind a
// gate and then drifted is replayable, and the replay sends it back to the gate instead of walking
// it through: a replay carries a patch, it does not approve one.
func TestScenarioReplayFromReview(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "write the shared helper", "test -f shared.txt")
	b := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f shared.txt && test -f api.go", "--review",
		"--after", a), "\n", 2)[0])[0]

	sandboxA := buildNode(t, c, a, "shared.txt", "api v1\n")
	sandboxB := strings.TrimSpace(c.ok("start", b))
	writeFile(t, filepath.Join(sandboxB, "api.go"), "package api\n")
	if out := c.ok("verify", b); !strings.Contains(out, "REVIEW") {
		t.Fatalf("a gated node that passed must wait in REVIEW:\n%s", out)
	}

	// The parent moves under the node that is waiting for a person.
	writeFile(t, filepath.Join(sandboxA, "shared.txt"), "api v2\n")
	if out := c.ok("verify", a); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the parent did not re-verify:\n%s", out)
	}
	held := nodeFor(t, c, b)
	if held["status"] != "REVIEW" {
		t.Fatalf("status = %v, want the gate still waiting", held["status"])
	}
	// A drifted node behind a gate is work a human owes: it cannot be approved onto a base that
	// no longer exists, so the move comes first.

	oldBase := held["base_commit"].(string)
	oldSnapshot := held["commit"].(string)
	code, stdout, stderr := c.run("--json", "replay", b, "--timeout", "60s")
	if code != exitOK {
		t.Fatalf("a drifted REVIEW node must be replayable, exit %d\n%s\n%s", code, stdout, stderr)
	}
	doc := decode(t, stdout)
	if doc["conflict"] != false {
		t.Fatalf("the replay conflicted: %v\n%v", doc["conflict"], doc["detail"])
	}
	if doc["passed"] != true {
		t.Fatalf("the invariant must have run against the new parents: %v\n%v",
			doc["passed"], doc["check"].(map[string]any)["log"])
	}
	if doc["status"] != "REVIEW" {
		t.Fatalf("a replay of a gated node came back %v: the gate is a human's answer, not this run's",
			doc["status"])
	}

	after := nodeFor(t, c, b)
	if after["status"] != "REVIEW" {
		t.Errorf("status = %v, want REVIEW", after["status"])
	}
	if after["base_commit"] == oldBase || after["base_commit"] != nodeFor(t, c, a)["commit"] {
		t.Errorf("base_commit = %v, want the parent's new snapshot (was %s)",
			after["base_commit"], shortCommit(oldBase))
	}
	if after["commit"] == oldSnapshot || after["commit"] == "" {
		t.Errorf("the replay must carry the patch to a new snapshot, got %v", after["commit"])
	}
	if after["review"] != true {
		t.Error("the gate must survive the replay")
	}
	// Nothing approved the node on its way past: 'wp merge' must still refuse the stream.
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 0 {
		t.Errorf("the replay wrote %d NODE_APPROVED record(s), want 0", got)
	}
	if code, _, _ := c.run("--json", "merge"); code == exitOK {
		t.Error("an unapproved gated node must not be mergeable after a replay")
	}
	if got := readSandbox(t, sandboxB, "shared.txt"); !strings.Contains(got, "api v2") {
		t.Errorf("the replayed sandbox does not hold the new parent content:\n%s", got)
	}
	if got := readSandbox(t, sandboxB, "api.go"); !strings.Contains(got, "package api") {
		t.Errorf("the replay lost the gated node's own work:\n%s", got)
	}

	// The gate closes the way it always did, with one record for one human decision.
	if out := c.ok("approve", b); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("approve after the replay:\n%s", out)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeApproved]; got != 1 {
		t.Errorf("NODE_APPROVED records = %d, want the single human approval", got)
	}
}

// TestScenarioReplayMovesVerifiedOntoMergedParents checks the parents of more than one: the base a
// drifted node is carried onto is the merged snapshots of its current parents, not the last parent
// that happened to move.
func TestScenarioReplayMovesVerifiedOntoMergedParents(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	left := addNode(t, c, "write l.txt", "test -f l.txt")
	right := addNode(t, c, "write r.txt", "test -f r.txt")
	child := handleOf(t, c, addNode(t, c, "join them", "test -f l.txt && test -f r.txt && test -f join.txt", left, right))

	sandboxL := buildNode(t, c, left, "l.txt", "l v1\n")
	buildNode(t, c, right, "r.txt", "r v1\n")
	sandboxC := strings.TrimSpace(c.ok("start", child))
	writeFile(t, filepath.Join(sandboxC, "join.txt"), "joined\n")
	if out := c.ok("verify", child); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the joining node did not verify:\n%s", out)
	}

	// Only one parent moves.
	writeFile(t, filepath.Join(sandboxL, "l.txt"), "l v2\n")
	c.ok("verify", left)
	before := nodeFor(t, c, child)

	if code, _, stderr := c.run("--json", "replay", child, "--timeout", "60s"); code != exitOK {
		t.Fatalf("a drifted node with two parents must be replayable: %d\n%s", code, stderr)
	}
	after := nodeFor(t, c, child)
	base := after["base_commit"].(string)
	if base == "" || base == before["base_commit"] {
		t.Fatalf("base_commit = %v, want a new merge of the parents", after["base_commit"])
	}
	// The base carries both parent snapshots: the moved one and the one that stayed put.
	for _, parent := range []string{left, right} {
		commit := nodeFor(t, c, parent)["commit"].(string)
		if !isAncestor(t, c.dir, commit, base) {
			t.Errorf("the replayed base %.12s does not contain the snapshot %.12s of parent %s",
				base, commit, parent)
		}
	}
	if !strings.Contains(readSandbox(t, sandboxC, "l.txt"), "l v2") ||
		!strings.Contains(readSandbox(t, sandboxC, "r.txt"), "r v1") {
		t.Error("the replay did not carry the node onto both current parent snapshots")
	}
	if !strings.Contains(readSandbox(t, sandboxC, "join.txt"), "joined") {
		t.Error("the replay lost the node's own change")
	}
}

// readSandbox reads a file out of a sandbox, failing the test when it is not there.
func readSandbox(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s in the sandbox: %v", name, err)
	}
	return string(raw)
}

// isAncestor reports whether git counts the first commit as reachable from the second, which is how
// a base commit is shown to hold the parent snapshots it claims to merge.
func isAncestor(t *testing.T, dir, ancestor, descendant string) bool {
	t.Helper()
	if ancestor == "" || descendant == "" {
		return false
	}
	return exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

// commitExists reports whether git still holds the object, which is what makes an abandoned
// snapshot auditable after a replay moved the branch away from it.
func commitExists(t *testing.T, dir, commit string) bool {
	t.Helper()
	if commit == "" {
		return false
	}
	return exec.Command("git", "-C", dir, "cat-file", "-e", commit+"^{commit}").Run() == nil
}
