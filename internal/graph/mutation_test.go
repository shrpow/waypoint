package graph

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"uuid"
)

// The lifecycle operations that end a node's work without a check: releasing a running claim,
// removing a node that turned out to be unnecessary, and handing the healing budget back to an
// exhausted one. Each is a projection of a record the CLI writes.

// boolFlag renders the tri-state review field of a record: nil means the record says nothing
// about the gate, a pointer states it.
func boolFlag(v bool) *bool { return &v }

// family is a chain with a side branch, so a cascade has an order to prove:
//
//	a ──► b ──► c
//	 └────────► d
func family(t *testing.T) (*builder, *Graph) {
	t.Helper()
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")
	b.addNode(bID, "validate expiry", "go test ./auth -run TestExpiry", aID)
	b.addNode(cID, "sign tokens", "go test ./auth -run TestSign", bID)
	b.addNode(dID, "wire handlers", "go test ./api -run TestWiring", aID)
	return b, b.build()
}

func live(t *testing.T, g *Graph, id uuid.UUID) bool {
	t.Helper()
	_, ok := g.Get(id)
	return ok
}

func TestAliasesResolveBeforeIds(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header",
		Invariant: "go test ./auth", Alias: "parse"})
	b.add(Event{Kind: EventNodeAdded, Node: bID, Intent: "validate expiry",
		Invariant: "go test ./auth", Alias: "expiry-check", Parents: []uuid.UUID{aID}})
	g := b.build()

	for _, input := range []string{"parse", "PARSE", "  parse  "} {
		id, err := g.ResolveID(input)
		if err != nil || id != aID {
			t.Errorf("ResolveID(%q) = %s, %v; want the aliased node %s", input, Short(id), err, Short(aID))
		}
	}
	if n, ok := g.ByAlias("expiry-check"); !ok || n.ID != bID {
		t.Error("ByAlias must find the node by its alias")
	}
	if n, ok := g.ByAlias("nope"); ok || n != nil {
		t.Error("ByAlias must not invent a node")
	}
	// An alias does not replace the id: both keep resolving to the same node.
	if id, err := g.ResolveID(bID.String()); err != nil || id != bID {
		t.Errorf("the full uuid must still resolve: %v", err)
	}
	if got := mustNode(t, g, aID).Alias; got != "parse" {
		t.Errorf("Alias = %q, want the name the record carried", got)
	}

	// Two nodes cannot answer to one name, and the projection catches it if the CLI ever
	// lets a duplicate through.
	dup := newBuilder(t)
	dup.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "one", Invariant: "go test ./a", Alias: "same"})
	dup.add(Event{Kind: EventNodeAdded, Node: bID, Intent: "two", Invariant: "go test ./b", Alias: "SAME"})
	if _, err := Build("feat-test", dup.events); err == nil || !strings.Contains(err.Error(), "alias") {
		t.Errorf("a duplicated alias must break the projection, got %v", err)
	}
}

func TestCheckAliasGuardsTheNamespace(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header",
		Invariant: "go test ./auth", Alias: "parse"})
	b.addNode(bID, "validate expiry", "go test ./auth", aID)
	g := b.build()

	tests := []struct {
		name  string
		alias string
		want  error
	}{
		{"free name", "sign-tokens", nil},
		{"taken", "parse", ErrAliasTaken},
		{"taken in another case", "PARSE", ErrAliasTaken},
		{"empty", "", ErrAliasShape},
		{"too long", strings.Repeat("x", 33), ErrAliasShape},
		{"space is not typeable", "two words", ErrAliasShape},
		{"path separator escapes", "../evil", ErrAliasShape},
		{"shadows the id prefix", "01a23e00", ErrAliasShadows},
		{"shadows the display handle", Short(bID), ErrAliasShadows},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := g.CheckAlias(tc.alias)
			if tc.want == nil {
				if err != nil {
					t.Errorf("CheckAlias(%q) = %v, want it accepted", tc.alias, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("CheckAlias(%q) = %v, want %v", tc.alias, err, tc.want)
			}
		})
	}
}

func TestRemoveNodeRefusesDescendantsWithoutCascade(t *testing.T) {
	_, g := family(t)

	removed, err := g.RemoveNode(aID, false)
	var want *DescendantsError
	if !errors.As(err, &want) {
		t.Fatalf("removing a parent without cascade = %v, want a DescendantsError", err)
	}
	if removed != nil {
		t.Error("a refused removal must not touch the projection")
	}
	if g.Len() != 4 || !live(t, g, aID) {
		t.Error("the graph must be unchanged after a refusal")
	}
	if !slices.Equal(want.Children, []uuid.UUID{bID, dID}) {
		t.Errorf("the error must name the direct children: %v", want.Children)
	}
	// The word matters: cID is a descendant of aID too and is not listed here, because the
	// caller's next step (--force) is described by a different count.
	if msg := want.Error(); !strings.Contains(msg, "2 child(ren)") || strings.Contains(msg, "descendant") {
		t.Errorf("Error() = %q, want the direct children counted as children", msg)
	}
	if strings.Contains(want.Error(), Short(cID)) {
		t.Errorf("a grandchild must not appear in the refusal: %q", want.Error())
	}

	ghost := uuid.MustParse("01a23e00-9999-7a2b-9c01-000000999999")
	if _, err := g.RemoveNode(ghost, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing an unknown node = %v, want ErrNotFound", err)
	}

	// A leaf has nothing depending on it, so it leaves without a cascade.
	removed, err = g.RemoveNode(cID, false)
	if err != nil || len(removed) != 1 || removed[0].ID != cID {
		t.Fatalf("removing a leaf = %v, %v", removed, err)
	}
	if g.Len() != 3 || live(t, g, cID) {
		t.Errorf("the leaf is still in the projection: %d nodes", g.Len())
	}
	if kids := idsOf(g.Children(mustNode(t, g, bID))); len(kids) != 0 {
		t.Errorf("b still points at the removed node: %v", kids)
	}
}

func TestRemoveNodeCascadeLeavesFirst(t *testing.T) {
	_, g := family(t)

	removed, err := g.RemoveNode(aID, true)
	if err != nil {
		t.Fatalf("cascade removal: %v", err)
	}
	// Leaves before their ancestors, so every NODE_REMOVED record addresses a node whose
	// descendants have already left. Creation order is a topological order, so its reverse is a
	// valid removal order: d, c, b, a.
	if got := idsOf(removed); !slices.Equal(got, []uuid.UUID{dID, cID, bID, aID}) {
		t.Errorf("removal order = %v, want d, c, b, a", got)
	}
	if g.Len() != 0 || len(g.Nodes()) != 0 {
		t.Errorf("the graph is not empty after the cascade: %d", g.Len())
	}
	for _, id := range []uuid.UUID{aID, bID, cID, dID} {
		if live(t, g, id) {
			t.Errorf("node %s survived the cascade", Short(id))
		}
	}
	// An empty graph is still a valid projection: no cycle, no order to break.
	if _, err := g.TopoSort(); err != nil {
		t.Errorf("TopoSort after removing everything: %v", err)
	}
	if g.HasCycle() {
		t.Error("an empty graph cannot contain a cycle")
	}
}

func TestRemovedNodeFreesItsAlias(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header",
		Invariant: "go test ./auth", Alias: "parse"})
	b.add(Event{Kind: EventNodeAdded, Node: bID, Intent: "sign tokens",
		Invariant: "go test ./auth", Alias: "sign"})
	// Removal is a fact in the journal, and a projection rebuilt from it holds no claim on the
	// name: a removed node is history, and history names it by uuid.
	b.add(Event{Kind: EventNodeRemoved, Node: aID})
	g := b.build()

	if err := g.CheckAlias("parse"); err != nil {
		t.Errorf("the alias of a removed node must be free, got %v", err)
	}
	if err := g.CheckAlias("sign"); !errors.Is(err, ErrAliasTaken) {
		t.Errorf("a live alias must stay taken, got %v", err)
	}
	if _, err := g.ResolveID("parse"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed node must not resolve, got %v", err)
	}

	// A new atom may take the name, and it is the one that answers to it afterwards.
	eID := uuid.MustParse("01a23e00-5555-7e6f-9a0b-000000e55550")
	b.add(Event{Kind: EventNodeAdded, Node: eID, Intent: "parse the JWT header",
		Invariant: "go test ./auth", Alias: "parse"})
	again := b.build()
	id, err := again.ResolveID("parse")
	if err != nil || id != eID {
		t.Errorf("the reused alias resolves to %s, %v; want the new node", Short(id), err)
	}
	if got := mustNode(t, again, eID).Alias; got != "parse" {
		t.Errorf("Alias = %q", got)
	}
	// Both nodes still exist in the journal as separate records; the projection holds one.
	if again.Len() != 2 {
		t.Errorf("graph length = %d, want the survivor and the reusing node", again.Len())
	}
}

func TestNodeRemovedProjectionDropsLeavesFirst(t *testing.T) {
	b, _ := family(t)
	for _, id := range []uuid.UUID{cID, bID, dID, aID} {
		b.add(Event{Kind: EventNodeRemoved, Node: id, Note: "obsolete"})
	}
	g := b.build()
	if g.Len() != 0 {
		t.Fatalf("the journal removed every node, %d remain", g.Len())
	}

	// A record that leaves a node with descendants behind is a broken journal, not a licence
	// to orphan work.
	bad := newBuilder(t)
	bad.addNode(aID, "parse header", "go test ./auth")
	bad.addNode(bID, "sign tokens", "go test ./auth", aID)
	bad.add(Event{Kind: EventNodeRemoved, Node: aID})
	if _, err := Build("feat-test", bad.events); err == nil || !strings.Contains(err.Error(), "descendant") {
		t.Errorf("removing a parent before its child must be refused, got %v", err)
	}

	// Removing the same node twice is idempotent: a retried command must not corrupt a stream.
	twice := newBuilder(t)
	twice.addNode(aID, "parse header", "go test ./auth")
	twice.add(Event{Kind: EventNodeRemoved, Node: aID})
	twice.add(Event{Kind: EventNodeRemoved, Node: aID})
	if g, err := Build("feat-test", twice.events); err != nil || g.Len() != 0 {
		t.Errorf("a repeated removal = %v, want an empty graph", err)
	}
}

func TestAbortNodeReleasesTheRunningClaim(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth")
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a", Branch: "wp/feat/aa"})
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "snap1"})
	g := b.build()

	if status := g.Status(mustNode(t, g, aID)); status != StatusRunning {
		t.Fatalf("precondition: %s", status)
	}
	if mustNode(t, g, aID).StartedAt.IsZero() {
		t.Error("NODE_STARTED must record when the attempt began")
	}

	// A node that never failed goes back to workable, and keeps the snapshot it made.
	got, err := g.AbortNode(aID, false)
	if err != nil || got != StatusReady {
		t.Fatalf("abort = %s, %v; want READY", got, err)
	}
	aborted := mustNode(t, g, aID)
	if g.Status(aborted) != StatusReady || aborted.Attempts != 0 {
		t.Errorf("after abort: %s attempts %d, want READY", g.Status(aborted), aborted.Attempts)
	}
	if aborted.Commit != "snap1" || aborted.Worktree != "wt/a" {
		t.Error("aborting an attempt must not discard the sandbox or its snapshot")
	}
	if !aborted.StartedAt.IsZero() {
		t.Error("the released node no longer has a running attempt to time")
	}
	if _, err := g.AbortNode(aID, false); !errors.Is(err, ErrNotRunning) {
		t.Errorf("aborting a node that is not running = %v, want ErrNotRunning", err)
	}

	// A node that already spent attempts comes back into healing with its budget intact: only
	// ATTEMPTS_RESET returns attempts.
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
	b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: 2, Log: "broken"})
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
	g = b.build()
	if status := g.Status(mustNode(t, g, aID)); status != StatusRunning {
		t.Fatalf("precondition: %s", status)
	}
	if got, err := g.AbortNode(aID, false); err != nil || got != StatusHealing {
		t.Fatalf("abort of a healed node = %s, %v", got, err)
	}
	if node := mustNode(t, g, aID); node.Attempts != 2 || node.Log == "" {
		t.Errorf("the failure context must survive the abort: attempts %d log %q", node.Attempts, node.Log)
	}

	// The same holds through the projection: the record is the fact, the status is derived.
	c := newBuilder(t)
	c.addNode(bID, "sign tokens", "go test ./auth")
	c.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b"})
	c.add(Event{Kind: EventCheckFailed, Node: bID, Attempt: 1, Log: "broken"})
	c.add(Event{Kind: EventNodeAborted, Node: bID, Note: "the worker never came back"})
	projected := c.build()
	if got := projected.Status(mustNode(t, projected, bID)); got != StatusHealing {
		t.Errorf("projected abort = %s, want HEALING", got)
	}
	if got := mustNode(t, projected, bID).Attempts; got != 1 {
		t.Errorf("projected attempts = %d, want the spent attempt kept", got)
	}
}

func TestResetAttemptsUnblocksAnExhaustedNode(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth")
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: attempt, Log: "still broken"})
	}
	g := b.build()
	if got := g.Status(mustNode(t, g, aID)); got != StatusBlocked {
		t.Fatalf("precondition: %s", got)
	}

	from, err := g.ResetAttempts(aID)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if from != MaxAttempts {
		t.Errorf("reset reported %d attempts, want %d", from, MaxAttempts)
	}
	node := mustNode(t, g, aID)
	if g.Status(node) != StatusHealing || node.Attempts != 0 || node.Log != "" {
		t.Errorf("after reset: %s attempts %d log %q", g.Status(node), node.Attempts, node.Log)
	}
	if node.Worktree != "wt/a" {
		t.Error("the sandbox stays where it is: a reset is a budget decision, not a cleanup")
	}
	if _, err := g.ResetAttempts(aID); !errors.Is(err, ErrNotBlocked) {
		t.Errorf("a second reset = %v, want ErrNotBlocked", err)
	}
	if _, err := g.ResetAttempts(dID); !errors.Is(err, ErrNotFound) {
		t.Errorf("reset of an unknown node = %v, want ErrNotFound", err)
	}

	// Through the projection, the record carries the count it forgot.
	c := newBuilder(t)
	c.addNode(bID, "sign tokens", "go test ./auth")
	c.add(Event{Kind: EventCheckFailed, Node: bID, Attempt: MaxAttempts, Log: "broken"})
	c.add(Event{Kind: EventAttemptsReset, Node: bID, Attempt: MaxAttempts, Note: "budget handed back"})
	projected := c.build()
	if got := mustNode(t, projected, bID); got.Attempts != 0 || projected.Status(got) != StatusHealing {
		t.Errorf("projected reset = %s attempts %d", projected.Status(got), got.Attempts)
	}
}

func TestWorktreeRemovalKeepsTheAttemptBudget(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth")
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
	b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: 2, Log: "broken"})
	b.add(Event{Kind: EventWorktreeRemoved, Node: aID})
	g := b.build()

	node := mustNode(t, g, aID)
	if node.Attempts != 2 {
		t.Errorf("attempts = %d after the sandbox was deleted, want 2: losing a directory is not a failed check",
			node.Attempts)
	}
	if !Workable(g.Status(node)) {
		t.Errorf("status = %s, want a workable node with its budget", g.Status(node))
	}
	if !node.StartedAt.IsZero() {
		t.Error("a node without a sandbox is not running, so it has no elapsed time to report")
	}
}

func TestEditSetsAndClearsTheReviewGate(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header", Invariant: "go test ./auth"})
	g := b.build()
	if mustNode(t, g, aID).Review {
		t.Fatal("a plain node has no review gate")
	}
	// A record without the field says nothing, which keeps journals written before the
	// tri-state gate readable.
	implicit := newBuilder(t)
	implicit.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header", Invariant: "go test ./auth"})
	implicit.add(Event{Kind: EventNodeEdited, Node: aID, Intent: "parse the JWT header"})
	if mustNode(t, implicit.build(), aID).Review {
		t.Error("an edit record without a review field must not open a gate")
	}

	b.add(Event{Kind: EventNodeEdited, Node: aID, Review: boolFlag(true)})
	if !mustNode(t, b.build(), aID).Review {
		t.Error("--review must open the gate")
	}
	b.add(Event{Kind: EventNodeEdited, Node: aID, Review: boolFlag(false)})
	if mustNode(t, b.build(), aID).Review {
		t.Error("--no-review must close the gate")
	}
	// A record that says nothing about the gate leaves it as it is.
	b.add(Event{Kind: EventNodeEdited, Node: aID, Intent: "parse the JWT header"})
	quiet := mustNode(t, b.build(), aID)
	if quiet.Review {
		t.Error("an edit without a review flag must not close the gate")
	}
	if quiet.Intent != "parse the JWT header" {
		t.Errorf("intent = %q, want the edit applied", quiet.Intent)
	}

	// The gate decides what a passing check means: an open one stops at REVIEW, and closing it
	// lets the next passing check verify the node for good.
	b.add(Event{Kind: EventNodeEdited, Node: aID, Review: boolFlag(true)})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	if got := b.build().Status(mustNode(t, b.build(), aID)); got != StatusReview {
		t.Errorf("a gated node that passed = %s, want REVIEW", got)
	}
	b.add(Event{Kind: EventNodeEdited, Node: aID, Review: boolFlag(false)})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	if got := b.build().Status(mustNode(t, b.build(), aID)); got != StatusVerified {
		t.Errorf("a node whose gate was closed = %s, want VERIFIED", got)
	}
}

func TestAliasAndStartedAtSurviveReprojection(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header",
		Invariant: "go test ./auth", Alias: "parse"})
	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
	first, err := Build("feat-test", b.events)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	second, err := Build("feat-test", slices.Clone(b.events))
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if first.Summary() != second.Summary() {
		t.Errorf("two projections of one journal differ: %q / %q", first.Summary(), second.Summary())
	}
	if id, err := second.ResolveID("parse"); err != nil || id != aID {
		t.Errorf("the alias must resolve after a rebuild: %v", err)
	}
	if mustNode(t, first, aID).StartedAt != mustNode(t, second, aID).StartedAt {
		t.Error("the start time of an attempt must not depend on the projection")
	}
}
