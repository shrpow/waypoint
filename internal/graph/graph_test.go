package graph

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"
)

var (
	// The four ids share their timestamp head, as nodes created in one run do, and
	// differ in the random tail that Short turns into a handle.
	aID = uuid.MustParse("01a23e00-1111-7a2b-9c01-000000f00ed1")
	bID = uuid.MustParse("01a23e00-2222-7b3c-9d02-000000b315c2")
	cID = uuid.MustParse("01a23e00-3333-7c4d-9e03-000000723913")
	dID = uuid.MustParse("01a23e00-4444-7d5e-9f04-000000502224")
)

// builder assembles a journal projection without repeating the envelope fields.
type builder struct {
	events []Event
	seq    int64
	t      *testing.T
}

func newBuilder(t *testing.T) *builder {
	t.Helper()
	b := &builder{t: t}
	b.add(Event{Kind: EventStreamCreated, Seq: b.next(), TS: b.ts(), BaseCommit: "base-commit"})
	return b
}

func (b *builder) next() int64 { b.seq++; return b.seq }

func (b *builder) ts() time.Time { return time.UnixMilli(1_700_000_000_000 + b.seq) }

func (b *builder) add(ev Event) Event {
	ev.Seq = b.next()
	if ev.TS.IsZero() {
		ev.TS = b.ts()
	}
	b.events = append(b.events, ev)
	return ev
}

func (b *builder) addNode(id uuid.UUID, intent, invariant string, parents ...uuid.UUID) {
	b.add(Event{Kind: EventNodeAdded, Node: id, Intent: intent, Invariant: invariant, Parents: parents})
}

func (b *builder) build() *Graph {
	b.t.Helper()
	g, err := Build("feat-test", b.events)
	if err != nil {
		b.t.Fatalf("build: %v", err)
	}
	return g
}

func mustNode(t *testing.T, g *Graph, id uuid.UUID) *Node {
	t.Helper()
	n, ok := g.Get(id)
	if !ok {
		t.Fatalf("node %s missing", Short(id))
	}
	return n
}

// graph shape used by most queries:
//
//	a ─┬─► b ─┐
//	   └─► c ─┴─► d
func diamond(t *testing.T) (*builder, *Graph) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")
	b.addNode(bID, "validate expiry", "go test ./auth -run TestExpiry", aID)
	b.addNode(cID, "sign tokens", "go test ./auth -run TestSign", aID)
	b.addNode(dID, "wire handlers", "go test ./api -run TestWiring", bID, cID)
	return b, b.build()
}

// The applied set is the only thing that says which node content is already in the branch or the
// index. A second merge - or a partial one followed by another - must not forget the first.
func TestAppliedNodesAccumulateAcrossPartialMerges(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")
	b.addNode(bID, "validate expiry", "go test ./auth -run TestExpiry", aID)
	b.addNode(cID, "sign tokens", "go test ./auth -run TestSign", bID)
	b.add(Event{Kind: EventGraphMerged, Branch: "feat-test", Tree: "tree-one",
		Merged: []uuid.UUID{aID}, Partial: true})

	g := b.build()
	if !g.PartialMerge() {
		t.Fatal("a partial assembly leaves the stream open")
	}
	if !g.Applied(aID) {
		t.Error("the merged node must be reported as applied")
	}
	if g.Applied(bID) || g.Applied(cID) {
		t.Error("an untouched node is not applied")
	}
	if got := g.MergedTree(); got != "tree-one" {
		t.Errorf("MergedTree = %q", got)
	}

	// The rest of the graph is assembled later: the set is a union, in merge order, no duplicates.
	b.add(Event{Kind: EventGraphMerged, Branch: "feat-test", Tree: "tree-two",
		Merged: []uuid.UUID{aID, bID, cID}})
	g = b.build()
	want := []uuid.UUID{aID, bID, cID}
	if got := g.MergedNodes(); !slices.Equal(got, want) {
		t.Errorf("applied set = %v, want %v", got, want)
	}
	if !g.Merged() || g.PartialMerge() {
		t.Error("the complete merge must close the stream")
	}
	if got := g.MergedTree(); got != "tree-two" {
		t.Errorf("MergedTree = %q, want the newest assembly", got)
	}

	// A removed node stays in the applied set: it describes the branch, not the graph. This is the
	// fact 'wp rm' needs, and the one the old projection threw away.
	// Removing the nodes is what the guard has to survive: the branch still holds their work.
	b.add(Event{Kind: EventNodeRemoved, Node: cID})
	b.add(Event{Kind: EventNodeRemoved, Node: bID})
	g = b.build()
	if !g.Applied(bID) || !g.Applied(cID) {
		t.Errorf("removing a node must not unapply it: %v", g.MergedNodes())
	}
	if g.Applied(uuid.MustParse("00000000-0000-0000-0000-000000000000")) {
		t.Error("an unknown node is not applied")
	}
}

func TestBuildProjectionShape(t *testing.T) {
	_, g := diamond(t)

	if g.Feature() != "feat-test" || g.BaseCommit() != "base-commit" {
		t.Errorf("stream metadata lost: %q %q", g.Feature(), g.BaseCommit())
	}
	if g.Len() != 4 {
		t.Fatalf("Len = %d, want 4", g.Len())
	}
	if ids := g.IDs(); !slices.Equal(ids, []uuid.UUID{aID, bID, cID, dID}) {
		t.Errorf("Nodes order = %v, want creation order", ids)
	}
	a := mustNode(t, g, aID)
	if got := idsOf(g.Children(a)); !slices.Equal(got, []uuid.UUID{bID, cID}) {
		t.Errorf("children of a = %v", got)
	}
	d := mustNode(t, g, dID)
	if got := idsOf(g.Parents(d)); !slices.Equal(got, []uuid.UUID{bID, cID}) {
		t.Errorf("parents of d = %v", got)
	}
	if g.Layer(a) != 0 || g.Layer(mustNode(t, g, bID)) != 1 || g.Layer(d) != 2 {
		t.Error("layer depths do not follow the longest dependency path")
	}
	sorted, err := g.TopoSort()
	if err != nil {
		t.Fatalf("toposort: %v", err)
	}
	if got := idsOf(sorted); !slices.Equal(got, []uuid.UUID{aID, bID, cID, dID}) {
		t.Errorf("TopoSort = %v, want parents before children", got)
	}
	if g.HasCycle() {
		t.Error("HasCycle on a valid DAG")
	}
}

func TestDescendantsAndAncestors(t *testing.T) {
	_, g := diamond(t)

	a := mustNode(t, g, aID)
	if got := idsOf(g.Descendants(a)); !slices.Equal(got, []uuid.UUID{bID, cID, dID}) {
		t.Errorf("Descendants(a) = %v", got)
	}
	if got := idsOf(g.Ancestors(mustNode(t, g, dID))); !slices.Equal(got, []uuid.UUID{aID, bID, cID}) {
		t.Errorf("Ancestors(d) = %v, want the three dependencies in creation order", got)
	}
	d := mustNode(t, g, dID)
	if len(g.Descendants(d)) != 0 {
		t.Error("a leaf has no descendants")
	}
	// The join node is reachable through two paths and must still be listed once.
	if got := idsOf(g.Descendants(a)); !slices.Equal(got, []uuid.UUID{bID, cID, dID}) {
		t.Errorf("Descendants(a) = %v, want every node exactly once", got)
	}
}

func idsOf(nodes []*Node) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

func TestReadyIsDerivedFromAllParents(t *testing.T) {
	b, g := diamond(t)
	a := mustNode(t, g, aID)
	d := mustNode(t, g, dID)

	if g.Status(a) != StatusReady {
		t.Fatalf("a root node must be READY at once, got %s", g.Status(a))
	}
	if g.Status(mustNode(t, g, bID)) != StatusPending {
		t.Error("b waits for a, so it is PENDING")
	}

	// One of two parents verified is not enough for the join node.
	b.add(Event{Kind: EventCheckPassed, Node: bID})
	g = b.build()
	if got := g.Status(mustNode(t, g, cID)); got != StatusPending {
		t.Errorf("c status = %s, want PENDING: a is not verified yet", got)
	}
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	g = b.build()
	if got := g.Status(mustNode(t, g, cID)); got != StatusReady {
		t.Errorf("c status = %s, want READY once a is VERIFIED", got)
	}
	if got := g.Status(mustNode(t, g, bID)); got != StatusVerified {
		t.Errorf("b status = %s, want VERIFIED", got)
	}
	if g.Status(d) != StatusPending {
		t.Error("d still waits for c")
	}

	// Verifying both parents makes d workable and empties nothing else.
	b.add(Event{Kind: EventCheckPassed, Node: cID})
	g = b.build()
	if got := g.Status(mustNode(t, g, dID)); got != StatusReady {
		t.Errorf("d status = %s, want READY", got)
	}
	workable := idsOf(g.Workable())
	if !slices.Equal(workable, []uuid.UUID{dID}) {
		t.Errorf("Workable = %v, want only d", workable)
	}
	if verified, err := g.Verified(); err != nil || len(verified) != 3 {
		t.Errorf("Verified = %d nodes, err %v", len(verified), err)
	}
	if summary := g.Summary(); !strings.Contains(summary, "3 verified") || !strings.Contains(summary, "1 ready") {
		t.Errorf("Summary = %q", summary)
	}
}

func TestHealingBudgetEndsInBlocked(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")

	b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a", Branch: "wp/f/a"})
	g := b.build()
	if got := g.Status(mustNode(t, g, aID)); got != StatusRunning {
		t.Fatalf("after start status = %s, want RUNNING", got)
	}

	b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: 1, Log: "undefined: parseToken"})
	g = b.build()
	node := mustNode(t, g, aID)
	if g.Status(node) != StatusHealing || node.Attempts != 1 {
		t.Fatalf("first failure: status %s attempts %d, want HEALING 1", g.Status(node), node.Attempts)
	}
	if node.Log == "" {
		t.Error("the failing output must be readable from the projection")
	}

	b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: 2, Log: "still broken"})
	g = b.build()
	if g.Status(mustNode(t, g, aID)) != StatusHealing {
		t.Fatal("two failures must still allow a third attempt")
	}

	b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: MaxAttempts, Log: "giving up"})
	g = b.build()
	node = mustNode(t, g, aID)
	if g.Status(node) != StatusBlocked {
		t.Fatalf("after %d attempts status = %s, want BLOCKED", MaxAttempts, g.Status(node))
	}
	if len(g.Workable()) != 0 {
		t.Error("a BLOCKED node must not be offered to an agent")
	}

	// A green run afterwards still verifies the node.
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	if got := mustNode(t, b.build(), aID); got.Status != StatusVerified {
		t.Errorf("status after a passing check = %s, want VERIFIED", got.Status)
	}
}

func TestReviewGateBlocksDescendantsUntilApproved(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "auth core", Invariant: "go test ./auth", Review: boolFlag(true)})
	b.addNode(bID, "wire handlers", "go test ./api", aID)
	g := b.build()

	b.add(Event{Kind: EventCheckPassed, Node: aID})
	g = b.build()
	if got := g.Status(mustNode(t, g, aID)); got != StatusReview {
		t.Fatalf("status = %s, want REVIEW for a node that asks for approval", got)
	}
	if got := g.Status(mustNode(t, g, bID)); got != StatusPending {
		t.Errorf("a node in REVIEW must not unblock children, got %s", got)
	}
	if len(g.Workable()) != 0 {
		t.Error("REVIEW is a human stop, not work for the agent")
	}

	b.add(Event{Kind: EventNodeApproved, Node: aID, Commit: "cafe1234"})
	g = b.build()
	if got := mustNode(t, g, aID); got.Status != StatusVerified || got.Commit != "cafe1234" {
		t.Errorf("after approve: status %s commit %q", got.Status, got.Commit)
	}
	if g.Status(mustNode(t, g, bID)) != StatusReady {
		t.Error("approving must unblock the children")
	}
}

func TestEditInvalidatesAndReplayResetsTheBudget(t *testing.T) {
	b, g := diamond(t)
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	b.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b"})
	b.add(Event{Kind: EventCheckFailed, Node: bID, Attempt: 2, Log: "broken"})
	g = b.build()
	if got := mustNode(t, g, bID); got.Status != StatusHealing || got.Attempts != 2 {
		t.Fatalf("precondition failed: %s %d", got.Status, got.Attempts)
	}

	// Every node of the diamond holds a snapshot: STALE is a claim about work that went bad, and
	// only work can go bad. The records below are what the CLI writes for the node itself plus
	// every reachable descendant.
	for _, id := range []uuid.UUID{aID, cID, dID} {
		b.add(Event{Kind: EventNodeCommitted, Node: id, Commit: "snap" + Short(id)})
	}

	// A node that never started holds nothing to invalidate. The CLI still records the stale claim
	// for it, and the projection must refuse it: an unstarted node is built from whatever its
	// parents are now, so there is no patch to replay and no budget to reset.
	unstarted := uuid.NewV7()
	b.addNode(unstarted, "write the migration", "go test ./db", dID)

	intent := "validate expiry and clock skew"
	b.add(Event{Kind: EventNodeEdited, Node: aID, Intent: intent})
	for _, id := range []uuid.UUID{aID, bID, cID, dID, unstarted} {
		b.add(Event{Kind: EventNodeStale, Node: id, Cause: aID, Note: "ancestor edited"})
	}
	g = b.build()
	if got := g.Status(mustNode(t, g, unstarted)); got != StatusPending {
		t.Errorf("a node with no work = %s, want it left PENDING", got)
	}
	if got := mustNode(t, g, aID); got.Intent != intent {
		t.Errorf("intent was not updated: %q", got.Intent)
	}
	for _, id := range []uuid.UUID{aID, bID, cID, dID} {
		node := mustNode(t, g, id)
		if got := g.Status(node); got != StatusStale {
			t.Errorf("node %s status = %s, want STALE", Short(id), got)
		}
		// Invalidated work is a new version of the node: the healing budget restarts,
		// the earlier attempts remain readable in the journal.
		if node.Attempts != 0 {
			t.Errorf("node %s attempts = %d after invalidation, want 0", Short(id), node.Attempts)
		}
		if node.Log != "" {
			t.Errorf("node %s still carries the failure log of the previous version", Short(id))
		}
	}
	if got := mustNode(t, g, bID).StaleCause; got != aID {
		t.Errorf("stale cause = %s, want the edited node %s", Short(got), Short(aID))
	}

	// A replay gives the node version a fresh attempt budget.
	b.add(Event{Kind: EventNodeReplayed, Node: bID, Commit: "new1234", BaseCommit: "base1234"})
	g = b.build()
	replayed := mustNode(t, g, bID)
	if replayed.Status != StatusRunning || replayed.Attempts != 0 || replayed.Commit != "new1234" {
		t.Errorf("after replay: %s attempts %d commit %q", replayed.Status, replayed.Attempts, replayed.Commit)
	}

	// A replay that keeps the sandbox must not lose its recorded path when it conflicts.
	b.add(Event{Kind: EventNodeStarted, Node: dID, Worktree: "wt/d"})
	b.add(Event{Kind: EventNodeReplayed, Node: dID, Conflict: true, Attempt: 1, Log: "CONFLICT"})
	g = b.build()
	kept := mustNode(t, g, dID)
	if kept.Worktree != "wt/d" {
		t.Errorf("a conflicted replay cleared the sandbox path, got %q", kept.Worktree)
	}
	if kept.Status != StatusHealing {
		t.Errorf("status = %s, want HEALING", kept.Status)
	}

	// A conflicting replay needs healing, not a green flag.
	b.add(Event{Kind: EventNodeReplayed, Node: cID, Conflict: true, Attempt: 1, Log: "CONFLICT (content)"})
	g = b.build()
	conflicted := mustNode(t, g, cID)
	if g.Status(conflicted) != StatusHealing || conflicted.Log == "" {
		t.Errorf("conflicting replay = %s, want HEALING with the conflict text", g.Status(conflicted))
	}
}

func TestWorktreeRemovalInvalidatesUnfinishedWork(t *testing.T) {
	b, g := diamond(t)
	b.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b", BaseCommit: "bc"})
	b.add(Event{Kind: EventNodeCommitted, Node: bID, Commit: "snap1"})
	g = b.build()
	if got := mustNode(t, g, bID); got.Status != StatusRunning || got.Commit != "snap1" {
		t.Fatalf("after start/commit: %s %q", got.Status, got.Commit)
	}

	b.add(Event{Kind: EventWorktreeRemoved, Node: bID})
	g = b.build()
	removed := mustNode(t, g, bID)
	if removed.Status != StatusStale || removed.Worktree != "" {
		t.Errorf("a running node without a sandbox = %s %q, want STALE and no worktree", removed.Status, removed.Worktree)
	}
	if removed.Commit != "snap1" {
		t.Error("the snapshot stays recorded: it is what a replay carries over")
	}

	// A verified node keeps its status when the sandbox is cleaned up by a merge.
	b.add(Event{Kind: EventCheckPassed, Node: cID})
	b.add(Event{Kind: EventWorktreeRemoved, Node: cID})
	g = b.build()
	if got := mustNode(t, g, cID); got.Status != StatusVerified {
		t.Errorf("verified node after cleanup = %s", got.Status)
	}
}

func TestGraphMergedState(t *testing.T) {
	b, g := diamond(t)
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	b.add(Event{Kind: EventGraphMerged, Branch: "feat/auth", Tree: "tree123", Merged: []uuid.UUID{aID}})
	g = b.build()
	if !g.Merged() || g.MergedOn() != "feat/auth" {
		t.Fatalf("merged flags: %v %q", g.Merged(), g.MergedOn())
	}
	if !slices.Equal(g.MergedNodes(), []uuid.UUID{aID}) {
		t.Errorf("merged nodes = %v", g.MergedNodes())
	}
	if g.PartialMerge() {
		t.Error("a complete merge must not report itself partial")
	}
}

// A --force assembly applies what is green and leaves the stream open: the graph must not
// mark itself finished, or wp add and wp merge would refuse to continue.
func TestPartialMergeKeepsStreamOpen(t *testing.T) {
	b, g := diamond(t)
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	b.add(Event{Kind: EventGraphMerged, Branch: "feat/auth", Partial: true, Merged: []uuid.UUID{aID}})
	g = b.build()

	if g.Merged() {
		t.Error("a partial assembly must leave the stream active")
	}
	if !g.PartialMerge() {
		t.Fatal("PartialMerge = false, want true")
	}
	if !slices.Equal(g.MergedNodes(), []uuid.UUID{aID}) {
		t.Errorf("the applied nodes must be recorded: %v", g.MergedNodes())
	}
	// The other nodes keep the states the journal implies: b and c became READY when a
	// was verified, d still waits.
	if got := g.Status(mustNode(t, g, bID)); got != StatusReady {
		t.Errorf("a dependent node of the applied node = %s, want READY", got)
	}
	if got := g.Status(mustNode(t, g, dID)); got != StatusPending {
		t.Errorf("an untouched join node = %s, want PENDING", got)
	}
	if len(g.Workable()) != 2 {
		t.Errorf("workable after a partial merge = %d, want b and c", len(g.Workable()))
	}
}

func TestBuildRejectsBrokenJournals(t *testing.T) {
	tests := []struct {
		name   string
		events []Event
		want   error
	}{
		{
			name:   "unknown kind",
			events: []Event{{Kind: Kind("MADE_UP"), Node: aID}},
		},
		{
			name:   "dangling parent",
			events: []Event{{Kind: EventNodeAdded, Node: aID, Parents: []uuid.UUID{bID}}},
		},
		{
			name: "node created twice",
			events: []Event{
				{Kind: EventNodeAdded, Node: aID},
				{Kind: EventNodeAdded, Node: aID},
			},
		},
		{
			name:   "self dependency",
			events: []Event{{Kind: EventNodeAdded, Node: aID, Parents: []uuid.UUID{aID}}},
		},
		{
			name:   "record for an unknown node",
			events: []Event{{Kind: EventCheckPassed, Node: bID}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Build("feat", tc.events); err == nil {
				t.Fatal("expected the journal to be rejected")
			}
		})
	}
}

func TestCycleIsReported(t *testing.T) {
	// A journal cannot create a cycle through NODE_ADDED alone, so the projection
	// is checked against a hand built one where the edge order hides a loop.
	events := []Event{
		{Kind: EventNodeAdded, Node: aID},
		{Kind: EventNodeAdded, Node: bID, Parents: []uuid.UUID{aID}},
	}
	g, err := Build("feat", events)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	// Close the loop behind g's back: this is what a damaged journal would do.
	g.Get(aID)
	nodeA := g.nodes[aID]
	nodeA.Parents = append(nodeA.Parents, bID)
	nodeB := g.nodes[bID]
	nodeB.Children = append(nodeB.Children, aID)

	if !g.HasCycle() {
		t.Fatal("HasCycle missed the loop")
	}
	_, err = g.TopoSort()
	if !errors.Is(err, ErrCycle) {
		t.Errorf("TopoSort error = %v, want ErrCycle", err)
	}
	var cycle *CycleError
	if !errors.As(err, &cycle) || len(cycle.Nodes) == 0 {
		t.Errorf("cycle error must list the nodes: %v", err)
	}
	// A journal cannot express a loop, because a record may only reference nodes it
	// already created, so Build rejects the damaged variant as a dangling parent.
	if _, err := Build("feat", []Event{{Kind: EventNodeAdded, Node: aID, Parents: []uuid.UUID{bID}}}); err == nil {
		t.Error("a record referencing a node that does not exist must be rejected")
	}
}

func TestWouldCycle(t *testing.T) {
	_, g := diamond(t)
	// WouldCycle(parent, child) answers: may "child" wait for "parent"?
	if !g.WouldCycle(dID, aID) {
		t.Error("a cannot depend on its own descendant d")
	}
	if !g.WouldCycle(aID, aID) {
		t.Error("a node cannot depend on itself")
	}
	if g.WouldCycle(aID, dID) {
		t.Error("d may wait for a: the edge already exists and adds no loop")
	}
	if g.WouldCycle(cID, bID) {
		t.Error("two siblings may be joined by a new integration node")
	}
	if g.WouldCycle(aID, uuid.NewV7()) {
		t.Error("a brand new node cannot close a loop")
	}
}

// A node is addressed two ways and no other: the alias someone chose for it, and the full
// 36 character uuid every --json view prints. Both are matched in full, so neither can be
// ambiguous with anything.
func TestResolveAcceptsAliasAndFullUUID(t *testing.T) {
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "parse header",
		Invariant: "go test ./auth", Alias: "parse"})
	b.addNode(bID, "validate expiry", "go test ./auth -run TestExpiry", aID)
	g := b.build()

	for _, tc := range []struct {
		input string
		want  uuid.UUID
	}{
		{"parse", aID},
		{"PARSE", aID},
		{"  parse  ", aID},
		{bID.String(), bID},
		{strings.ToUpper(bID.String()), bID},
		{"  " + aID.String() + " ", aID},
	} {
		got, err := g.ResolveID(tc.input)
		if err != nil || got != tc.want {
			t.Errorf("ResolveID(%q) = %s, %v; want %s", tc.input, Short(got), err, Short(tc.want))
		}
	}

	// The alias of one node does not carry over to another, and an uuid the stream does not have
	// is not a node just because it is well formed.
	if _, err := g.ResolveID("expiry"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unclaimed alias = %v, want ErrNotFound", err)
	}
	if _, err := g.ResolveID(uuid.NewV7().String()); !errors.Is(err, ErrNotFound) {
		t.Error("a valid uuid the stream never saw must not resolve")
	}
}

// The hex fragment a node prints as its handle is a label, not an input. A refusal has to name what
// was typed, state the two accepted forms, point at wp status for the handles, and say plainly that
// prefixes are gone - the form the reader is holding is the one that stopped working.
func TestResolveRejectsHexHandle(t *testing.T) {
	_, g := diamond(t)
	full := strings.ReplaceAll(bID.String(), "-", "")

	// The printed handle is an address: it is what every command line wp suggests is written with.
	for _, input := range []string{Short(bID), strings.ToUpper(Short(bID)), " " + Short(bID) + " "} {
		if got, err := g.ResolveID(input); err != nil || got != bID {
			t.Fatalf("ResolveID(%q) = %s, %v; want the node that prints this handle", input, Short(got), err)
		}
	}

	for _, input := range []string{
		full[:12], // a long prefix, unique before
		strings.ReplaceAll(aID.String(), "-", "")[:4], // the head every node of a batch shares
		full,           // a uuid stripped of its dashes: still a fragment
		Short(bID)[:4], // the first half of a handle: a fragment too
	} {
		got, err := g.ResolveID(input)
		if got != uuid.Nil() || !errors.Is(err, ErrNotFound) {
			t.Fatalf("ResolveID(%q) = %s, %v; want ErrNotFound", input, Short(got), err)
		}
		msg := err.Error()
		for _, want := range []string{input, AcceptedForms, "wp status", "not resolved"} {
			if !strings.Contains(msg, want) {
				t.Errorf("ResolveID(%q) error = %q, want it to mention %q", input, msg, want)
			}
		}
		if strings.Contains(msg, "ambiguous") {
			t.Errorf("a hex fragment must be unknown, not ambiguous: %s", msg)
		}
	}

	// An input that cannot be a fragment at all is refused without the prefix lecture, and a blank
	// one is a different mistake: no argument was given.
	for _, input := range []string{"zzzz", "no-such-alias", bID.String() + "-f"} {
		if _, err := g.ResolveID(input); !errors.Is(err, ErrNotFound) {
			t.Errorf("ResolveID(%q) = %v, want ErrNotFound", input, err)
		} else if strings.Contains(err.Error(), "no longer resolved") {
			t.Errorf("ResolveID(%q) must not talk about prefixes: %v", input, err)
		}
	}
	if _, err := g.ResolveID("   "); !errors.Is(err, ErrEmptyID) {
		t.Errorf("a blank id = %v, want ErrEmptyID", err)
	}
}

func TestForkKeepsParents(t *testing.T) {
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")
	b.add(Event{Kind: EventNodeForked, Node: bID, From: aID, Intent: "cache the header",
		Invariant: "go test ./auth -run TestCache", Parents: []uuid.UUID{}})
	g := b.build()

	other := mustNode(t, g, aID)
	fork := mustNode(t, g, bID)
	if fork.ForkedFrom != aID {
		t.Errorf("forked_from = %s", Short(fork.ForkedFrom))
	}
	if g.Status(fork) != StatusReady || g.Status(other) != StatusReady {
		t.Error("both branches of a fork must be workable at once")
	}
	if len(other.Children) != 0 {
		t.Error("a fork is a sibling, not a child of the node it copies")
	}
}

func TestVariantsGroupTheForkFamily(t *testing.T) {
	// a, its fork b, and the fork of that fork c compete for one step; d is a dependent of a
	// and a hypothesis of its own.
	b := newBuilder(t)
	b.addNode(aID, "parse header", "go test ./auth -run TestParse")
	b.add(Event{Kind: EventNodeForked, Node: bID, From: aID, Intent: "cache the header",
		Invariant: "go test ./auth -run TestCache"})
	b.add(Event{Kind: EventNodeForked, Node: cID, From: bID, Intent: "stream the header",
		Invariant: "go test ./auth -run TestStream"})
	b.addNode(dID, "wire handlers", "go test ./api -run TestWiring", aID)
	g := b.build()

	if got := idsOf(g.Variants(mustNode(t, g, dID))); !slices.Equal(got, []uuid.UUID{dID}) {
		t.Errorf("Variants(d) = %v, want only d", got)
	}
	if got := idsOf(g.Variants(mustNode(t, g, cID))); !slices.Equal(got, []uuid.UUID{aID, bID, cID}) {
		t.Errorf("Variants of a fork of a fork = %v, want the whole family in creation order", got)
	}
	if got := g.ForkRoot(mustNode(t, g, cID)).ID; got != aID {
		t.Errorf("ForkRoot = %s, want the first variant of the chain", Short(got))
	}
	if got := g.ForkRoot(mustNode(t, g, aID)).ID; got != aID {
		t.Errorf("a node nobody forked must be its own root, got %s", Short(got))
	}
}

func TestMergeHelpers(t *testing.T) {
	b, g := diamond(t)
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	b.add(Event{Kind: EventNodeStarted, Node: bID, Worktree: "wt/b"})
	g = b.build()

	if got := idsOf(g.Pending()); !slices.Equal(got, []uuid.UUID{bID, cID, dID}) {
		t.Errorf("Pending = %v", got)
	}
	if got := idsOf(g.ActiveWorktrees()); !slices.Equal(got, []uuid.UUID{bID}) {
		t.Errorf("ActiveWorktrees = %v", got)
	}
	counts := g.Counts()
	// a verified, b running, c ready (a is done), d pending (b and c are not).
	for status, want := range map[Status]int{
		StatusVerified: 1, StatusRunning: 1, StatusReady: 1, StatusPending: 1,
	} {
		if counts[status] != want {
			t.Errorf("Counts[%s] = %d, want %d (all: %v)", status, counts[status], want, counts)
		}
	}
}

func TestProjectionIsRepeatable(t *testing.T) {
	b, first := diamond(t)
	// The journal is the state: projecting the same records again must give the
	// same graph, in the same order, with the same statuses.
	second, err := Build("feat-test", slices.Clone(b.events))
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if second.String() != first.String() {
		t.Errorf("projection is not stable:\n%s\n---\n%s", first.String(), second.String())
	}
	if !slices.Equal(first.IDs(), second.IDs()) {
		t.Error("node order changed between two projections of one journal")
	}
	if len(first.Nodes()) != first.Len() {
		t.Error("Nodes() and Len() disagree")
	}
}
