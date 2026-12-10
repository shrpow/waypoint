package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// 'wp replay --all' is the answer to the question the graph can settle and a person cannot: after a
// rewire or a moved base, several nodes stand on snapshots that are no longer there. Choosing which
// one to replay by hand is a guessing game, so the promise has been in 'wp docs' since 0.3.0 - and
// the flag did not exist. These tests are what keep the promise and the binary the same size.

func TestScenarioReplayAllMovesTheDriftSet(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the parser", "test -f a.txt")
	buildNode(t, c, root, "a.txt", "one\n")
	mid := addNode(t, c, "the writer", "test -f b.txt", root)
	buildNode(t, c, mid, "b.txt", "two\n")
	leaf := addNode(t, c, "the reader", "test -f c.txt", mid)
	buildNode(t, c, leaf, "c.txt", "three\n")

	other := addNode(t, c, "the second parser", "test -f z.txt")
	buildNode(t, c, other, "z.txt", "zero\n")
	midH, leafH := handleOf(t, c, mid), handleOf(t, c, leaf)

	// The rewire puts a parent under a node that never had it: the node and its descendant both
	// stand on a base that is no longer the one their parents produce.
	c.ok("link", mid, "--after", other)
	beforeMid, beforeLeaf := commitOf(t, c, midH), commitOf(t, c, leafH)
	if beforeMid == "" || beforeLeaf == "" {
		t.Fatal("the drifted nodes must hold snapshots for a replay to carry")
	}

	// Nothing is asked about the order out loud, and the graph answers it: a node is carried onto
	// parents that are already settled, so the ancestor moves first.
	out := c.json("--json", "replay", "--all")
	if out["all"] != true {
		t.Fatalf("replay --all = %v, want the run to say it was the whole set", out["all"])
	}
	replayed, _ := out["replayed"].([]any)
	if len(replayed) != 2 {
		t.Fatalf("replayed = %v, want the drifted node and its descendant", out["replayed"])
	}
	if replayed[0] != midH || replayed[1] != leafH {
		t.Fatalf("replayed = %v, want %s before %s: parents first", replayed, midH, leafH)
	}
	if out["count"] != float64(2) {
		t.Errorf("count = %v, want 2", out["count"])
	}

	// The work actually moved: each node has a new snapshot, which is the only fact a report
	// cannot fake by printing a sentence.
	if afterMid := commitOf(t, c, midH); afterMid == beforeMid {
		t.Errorf("the snapshot of %s did not move: %s", midH, afterMid)
	}
	if afterLeaf := commitOf(t, c, leafH); afterLeaf == beforeLeaf {
		t.Errorf("the snapshot of %s did not move: %s", leafH, afterLeaf)
	}

	// And the drift is gone from every report that named it.
	status := c.json("--json", "status")
	if waiting, _ := status["needs_rebase"].([]any); len(waiting) != 0 {
		t.Errorf("needs_rebase = %v after the run, want nothing left to move", waiting)
	}
	for _, id := range []string{midH, leafH} {
		if view := nodeFor(t, c, id); view["needs_rebase"] != nil {
			t.Errorf("%s still reports needs_rebase after the replay: %v", id, view["needs_rebase"])
		}
	}

	// The second run has nothing to do and says so, instead of replaying a set it does not have.
	again := c.json("--json", "replay", "--all")
	if list, _ := again["replayed"].([]any); len(list) != 0 {
		t.Errorf("the second run replayed %v, want nothing", again["replayed"])
	}
	human := c.ok("replay", "--all")
	if !strings.Contains(human, "no node is waiting on a rebase") {
		t.Errorf("an empty rebase set must be said plainly:\n%s", human)
	}
}

func TestScenarioReplayAllRefusesToOneNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "add the file", "test -f a.txt")
	buildNode(t, c, a, "a.txt", "one\n")
	handle := handleOf(t, c, a)

	// '--all' and an id are two different questions. Accepting both would make the id a decoration
	// the operator believes is being honoured.
	code, _, stderr := c.run("--json", "replay", "--all", handle)
	if code != exitUser || !strings.Contains(stderr, string(CodeBadArgs)) {
		t.Fatalf("replay --all <id> must be refused: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp replay --all takes a whole graph, not one node") {
		t.Errorf("the refusal must say what it objects to:\n%s", stderr)
	}
	if !strings.Contains(stderr, "wp replay <id>") {
		t.Errorf("the refusal must name the single-node form it wants instead:\n%s", stderr)
	}

	// A stream where every node is settled has no set to move; the answer is a report, not a
	// silent zero, because a silent zero is what makes an agent retry the command.
	out := c.json("--json", "replay", "--all")
	if list, _ := out["replayed"].([]any); len(list) != 0 {
		t.Errorf("nothing drifts, yet the run replayed %v", out["replayed"])
	}
}

func TestScenarioReplayAllStopsAtTheFirstConflict(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The collision is made on purpose: the node rewrote one line of a file, and the parent it is
	// moved under rewrote the same line differently. Three-way merge has no answer, and the run
	// must say so instead of picking a side.
	root := addNode(t, c, "the shared config", "test -f config.txt")
	buildNode(t, c, root, "config.txt", "alpha\nbeta\ngamma\n")
	child := addNode(t, c, "name the middle line", "grep -q 'beta from B' config.txt", root)
	buildNode(t, c, child, "config.txt", "alpha\nbeta from B\ngamma\n")
	rival := addNode(t, c, "the other config", "test -f config.txt")
	buildNode(t, c, rival, "config.txt", "alpha\nbeta from C\ngamma\n")

	childH := handleOf(t, c, child)
	c.ok("link", child, "--after", rival, "--drop", root)

	code, _, stderr := c.run("--json", "replay", "--all")
	if code == 0 {
		t.Fatalf("a patch that collides with its new base must not replay cleanly:\n%s", stderr)
	}
	if !strings.Contains(stderr, string(CodeConflict)) {
		t.Fatalf("the run must report a conflict, got %d\n%s", code, stderr)
	}
	// The run names the node it died on and offers the same command as the way back, because the
	// set it computes is what is left, not what it already tried.
	if !strings.Contains(stderr, childH) {
		t.Errorf("the report must name the node that conflicted (%s):\n%s", childH, stderr)
	}
	if !strings.Contains(stderr, "wp replay --all") {
		t.Errorf("the refusal must offer the way back through the same command:\n%s", stderr)
	}
	// Nothing was pretended: the node still waits where it was, and the stream is intact.
	status := c.json("--json", "status")
	waiting, _ := status["needs_rebase"].([]any)
	if len(waiting) == 0 {
		t.Error("a conflicted replay must leave the node in the rebase set: the patch it owes is still owed")
	}
	named := false
	for _, w := range waiting {
		if name, _ := w.(map[string]any)["handle"]; name == childH {
			named = true
		}
		if w == childH {
			named = true
		}
	}
	if !named {
		t.Errorf("needs_rebase = %v, want %s still listed", waiting, childH)
	}
}

// commitOf reads the snapshot commit of a node by handle, or "" when it holds none.
func commitOf(t *testing.T, c *harness, handle string) string {
	t.Helper()
	view, ok := c.json("--json", "inspect", handle)["node"].(map[string]any)
	if !ok {
		return ""
	}
	commit, _ := view["commit"].(string)
	return strings.TrimSpace(commit)
}

// TestScenarioConflictedReplayIsFinishedByHand pins the second half of the promise the conflict
// hint makes: "resolve it in the sandbox, then wp verify". A conflicted replay leaves the node
// owing a rebase, and the resolution has to be what pays the debt - not a state where the graph
// keeps asking for a rebase that was already carried by hand.
func TestScenarioConflictedReplayIsFinishedByHand(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	root := addNode(t, c, "the shared config", "test -f config.txt")
	buildNode(t, c, root, "config.txt", "alpha\nbeta\ngamma\n")
	child := addNode(t, c, "name the middle line", "grep -q 'beta from B' config.txt", root)
	buildNode(t, c, child, "config.txt", "alpha\nbeta from B\ngamma\n")
	rival := addNode(t, c, "the other config", "test -f config.txt")
	buildNode(t, c, rival, "config.txt", "alpha\nbeta from C\ngamma\n")

	childH := handleOf(t, c, child)
	c.ok("link", child, "--after", rival, "--drop", root)
	if code, _, _ := c.run("--json", "replay", "--all"); code == 0 {
		t.Fatal("the setup must conflict: the two patches rewrite the same line")
	}

	// The sandbox the conflict left behind, exactly as the hint named it.
	view := nodeFor(t, c, childH)
	sandbox, _ := view["worktree"].(string)
	if sandbox == "" {
		t.Fatalf("the conflicted node must still point at its sandbox: %v", view["worktree"])
	}
	// The report prints the sandbox relative to the repository, the way every wp path does.
	if !filepath.IsAbs(sandbox) {
		sandbox = filepath.Join(c.dir, sandbox)
	}
	resolved := "alpha\nbeta from B, resolved against C\ngamma\n"
	writeFile(t, filepath.Join(sandbox, "config.txt"), resolved)

	c.ok("verify", childH)

	// The debt is paid: the node is proven, and nothing is left waiting on a rebase.
	after := nodeFor(t, c, childH)
	if after["status"] != "VERIFIED" {
		t.Errorf("status = %v after the hand resolution, want VERIFIED", after["status"])
	}
	if after["needs_rebase"] != nil {
		t.Errorf("the resolved node still reports needs_rebase = %v", after["needs_rebase"])
	}
	status := c.json("--json", "status")
	if waiting, _ := status["needs_rebase"].([]any); len(waiting) != 0 {
		t.Errorf("needs_rebase = %v after the resolution, want the set empty", waiting)
	}
	// The snapshot stands on the parent it was moved onto, which is the fact the base memory holds.
	rivalCommit, _ := nodeFor(t, c, handleOf(t, c, rival))["commit"].(string)
	if commit, _ := after["commit"].(string); commit == "" {
		t.Error("the resolved node has no snapshot")
	} else if parent := strings.TrimSpace(gitOut(t, c, "rev-parse", commit+"^")); parent != rivalCommit {
		t.Errorf("the snapshot stands on %s, want the rival snapshot %s", shortCommit(parent), shortCommit(rivalCommit))
	}
}
