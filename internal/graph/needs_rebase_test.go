package graph

import (
	"testing"
	"uuid"
)

// needs_rebase is the second axis of the lifecycle: a node can be proven and still be sitting on
// a base that no longer exists in the graph. These tests hold the two axes apart, because the
// release the operator needs must not be the release that says "nothing to replay".

// chain is a parent and a child, both verified, the child built on the parent's first snapshot.
func chain(t *testing.T) *builder {
	t.Helper()
	b := newBuilder(t)
	b.addNode(aID, "step log", "go test ./log")
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-one"})
	b.add(Event{Kind: EventCheckPassed, Node: aID})

	b.addNode(bID, "mock workflow", "go test ./mock", aID)
	b.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b", BaseCommit: "base-of-p-one"})
	b.add(Event{Kind: EventNodeCommitted, Node: bID, Commit: "c-one"})
	b.add(Event{Kind: EventCheckPassed, Node: bID})

	if got := projected(t, b, bID); got != StatusVerified {
		t.Fatalf("child status = %s, want VERIFIED", got)
	}
	if g := b.build(); g.NeedsRebase(mustNode(t, g, bID)) {
		t.Fatal("precondition: a child built on its parent's snapshot has no drift")
	}
	return b
}

// projected replays the journal and reads one node's effective status.
func projected(t *testing.T, b *builder, id uuid.UUID) Status {
	t.Helper()
	g := b.build()
	return g.Status(mustNode(t, g, id))
}

func TestNeedsRebaseDerivedFromParentCommits(t *testing.T) {
	b := chain(t)

	// The parent is verified again and its snapshot moves: this is the exact case the operator
	// could not see, because the child stayed VERIFIED and nothing said its base had gone away.
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-two", Amended: true})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	g := b.build()

	child := mustNode(t, g, bID)
	if got := g.Status(child); got != StatusVerified {
		t.Errorf("status = %s, want VERIFIED: a moved parent does not unprove the child", got)
	}
	if !g.NeedsRebase(child) {
		t.Error("the child must report needs_rebase once its parent snapshot moved")
	}
	drifted := g.DriftedParents(child)
	if len(drifted) != 1 || drifted[0] != aID {
		t.Errorf("drifted parents = %v, want the one parent the child waits on", drifted)
	}
	if got := len(g.Drifted()); got != 1 {
		t.Errorf("Drifted() = %d nodes, want 1", got)
	}

	// A parent that keeps its snapshot never moves the child's base: the marker must not become
	// noise on every re-verification of anything upstream.
	clean := newBuilder(t)
	clean.addNode(aID, "step log", "go test ./log")
	clean.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-one"})
	clean.add(Event{Kind: EventCheckPassed, Node: aID})
	clean.addNode(bID, "mock workflow", "go test ./mock", aID)
	clean.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b", BaseCommit: "base-of-p-one"})
	clean.add(Event{Kind: EventNodeCommitted, Node: bID, Commit: "c-one"})
	clean.add(Event{Kind: EventCheckPassed, Node: bID})
	clean.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-one"})
	clean.add(Event{Kind: EventCheckPassed, Node: aID})
	if g := clean.build(); g.NeedsRebase(mustNode(t, g, bID)) {
		t.Error("a parent that re-verified the same snapshot must not drift the child")
	}
}

func TestNeedsRebaseClearsOnReverify(t *testing.T) {
	b := chain(t)
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-two", Amended: true})
	b.add(Event{Kind: EventCheckPassed, Node: aID})

	// Proving the change again is not moving it: the snapshot still stands on the old
	// combination of parents, so the drift survives a plain re-verify and the operator is not
	// talked out of the replay they still owe.
	b.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b", BaseCommit: "base-of-p-one"})
	b.add(Event{Kind: EventNodeCommitted, Node: bID, Commit: "c-two", Amended: true})
	b.add(Event{Kind: EventCheckPassed, Node: bID})
	g := b.build()
	if !g.NeedsRebase(mustNode(t, g, bID)) {
		t.Fatal("a re-verify onto the same base must keep the drift visible")
	}

	// A replay is the operation that moves the sandbox onto the parents as they are now, and it
	// discharges the marker.
	b.add(Event{Kind: EventNodeReplayed, Node: bID, Commit: "c-three", BaseCommit: "base-of-p-two"})
	g = b.build()
	child := mustNode(t, g, bID)
	if g.NeedsRebase(child) {
		t.Errorf("after the replay the child still reports drift, base is %q", child.BaseCommit)
	}
	if child.BaseCommit != "base-of-p-two" {
		t.Errorf("base = %q, want the one the replay carried it onto", child.BaseCommit)
	}

	// A start that cut a genuinely new sandbox is the other way to discharge it.
	fresh := chain2(t)
	fresh.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b", BaseCommit: "base-of-p-two"})
	if g := fresh.build(); g.NeedsRebase(mustNode(t, g, bID)) {
		t.Error("a sandbox built on the moved parent has no drift to report")
	}
}

// chain2 is a parent whose snapshot moved after its child fixed its base.
func chain2(t *testing.T) *builder {
	t.Helper()
	b := chain(t)
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-two", Amended: true})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	return b
}

// A replay states the healing budget the moved snapshot keeps, so the projection never has to
// guess whether the move was a repair. Invalidated work is a new version and a record without a
// count resets it; proven work that only changed base carries the attempts it already spent.
func TestReplayKeepsTheBudgetOfProvenWork(t *testing.T) {
	b := chain2(t)
	b.add(Event{Kind: EventCheckFailed, Node: bID, Attempt: 1, Log: "flaky"})
	b.add(Event{Kind: EventCheckPassed, Node: bID})
	g := b.build()
	if got := mustNode(t, g, bID).Attempts; got != 1 {
		t.Fatalf("fixture: attempts = %d, want the one the node spent", got)
	}

	b.add(Event{Kind: EventNodeReplayed, Node: bID, Commit: "c-two", BaseCommit: "base-of-p-two", Attempt: 1})
	moved := b.build()
	kept := mustNode(t, moved, bID)
	if kept.Attempts != 1 {
		t.Errorf("a replay that carries a budget must keep it, got attempts %d", kept.Attempts)
	}
	if kept.Commit != "c-two" || kept.BaseCommit != "base-of-p-two" {
		t.Errorf("the replay did not move the snapshot: commit %q base %q", kept.Commit, kept.BaseCommit)
	}
	if moved.NeedsRebase(kept) {
		t.Error("the replay must discharge the drift it was run for")
	}

	// Invalidated work still starts over: no count in the record, no budget carried.
	b.add(Event{Kind: EventNodeStale, Node: bID, Cause: aID, Note: "edited"})
	b.add(Event{Kind: EventNodeReplayed, Node: bID, Commit: "c-three", BaseCommit: "base-of-p-two"})
	if got := mustNode(t, b.build(), bID).Attempts; got != 0 {
		t.Errorf("a replay of invalidated work = attempts %d, want the fresh budget 0", got)
	}
}

func TestVerifiedNeverReportsStale(t *testing.T) {
	b := chain(t)
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "p-two", Amended: true})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	g := b.build()

	child := mustNode(t, g, bID)
	if g.Status(child) == StatusStale {
		t.Fatal("a moved parent must not make the child STALE: the two axes are separate")
	}
	if child.StaleCause != uuid.Nil() {
		t.Errorf("StaleCause = %s, want nothing set by drift", Short(child.StaleCause))
	}

	// And the reverse: an invalidated node reports the invalidation, not a drift of the same
	// facts. STALE already names the command that fixes it.
	b.add(Event{Kind: EventNodeStale, Node: bID, Cause: aID, Note: "edited"})
	g = b.build()
	invalidated := mustNode(t, g, bID)
	if got := g.Status(invalidated); got != StatusStale {
		t.Fatalf("status = %s, want STALE", got)
	}
	if g.NeedsRebase(invalidated) {
		t.Error("a STALE node must not also report needs_rebase")
	}

	// Nothing to rebase for work that has no snapshot yet.
	open := newBuilder(t)
	open.addNode(aID, "step log", "go test ./log")
	open.addNode(bID, "mock workflow", "go test ./mock", aID)
	if g := open.build(); g.NeedsRebase(mustNode(t, g, bID)) {
		t.Error("a node without a snapshot cannot have a drifted one")
	}
}
