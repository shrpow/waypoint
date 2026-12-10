package graph

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"
)

// Errors of the projection.
var (
	// ErrEmptyID is returned for a blank id argument.
	ErrEmptyID = errors.New("empty node id")
	// ErrNotFound is the sentinel behind a node that does not exist.
	ErrNotFound = errors.New("no such node")
	// ErrCycle is the sentinel behind an acyclicity violation.
	ErrCycle = errors.New("graph contains a cycle")
	// ErrNotRunning is returned by AbortNode for a node nobody holds open.
	ErrNotRunning = errors.New("the node is not running")
	// ErrNotBlocked is returned by ResetAttempts for a node that still has a budget.
	ErrNotBlocked = errors.New("the node is not blocked")
	// ErrAliasShape is returned for an alias that cannot be printed or typed back.
	ErrAliasShape = errors.New("invalid node alias")
	// ErrAliasTaken is returned for an alias another node already answers to.
	ErrAliasTaken = errors.New("alias already used in this stream")
	// ErrAliasShadows is returned for an alias that also resolves to a node id by hex.
	ErrAliasShadows = errors.New("alias shadows a node id")
	// ErrApprovalWithoutGate is the sentinel behind an approval that no review gate was waiting
	// for. wp promises that a --review node stays REVIEW until a human runs wp approve, and that
	// promise is worth nothing if the projection accepts an approval from any state: a journal
	// that carries one is damaged, not verified.
	ErrApprovalWithoutGate = errors.New("approval without a review gate")
)

// DescendantsError refuses to remove a node that others wait for. It lists the DIRECT children -
// the nodes orphaned first, and the ones the caller can see on the graph - while the count the CLI
// adds for --force covers the whole subtree. Two numbers, two different words.
type DescendantsError struct {
	Node     uuid.UUID
	Children []uuid.UUID
}

func (e *DescendantsError) Error() string {
	parts := make([]string, 0, len(e.Children))
	for _, id := range e.Children {
		parts = append(parts, Short(id))
	}
	return fmt.Sprintf("node %s has %d child(ren): %s",
		Short(e.Node), len(e.Children), strings.Join(parts, ", "))
}

// AcceptedForms states the only ways a node is addressed. It is exported because the CLI repeats it
// in its own hint, so the library answer and the command answer cannot drift apart.
const AcceptedForms = "a node is addressed by its alias, by the handle wp prints for it, " +
	"or by its full 36 character uuid"

// IsHexHandle reports whether an input reads as a fragment of an id: the handle a node prints is
// taken from the end of its uuid, and a dashless uuid is 32 hex digits.
func IsHexHandle(input string) bool {
	raw := strings.ToLower(strings.TrimSpace(input))
	if len(raw) == shortHandleLen {
		// The exact length of a printed handle is an address, not a fragment: whether it names a
		// node is answered by the lookup, and a miss there is an ordinary unknown node.
		return false
	}
	if len(raw) < 4 || len(raw) >= 36 {
		return false
	}
	for _, r := range raw {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// HexHandleNote explains an input that looks like a typed handle. Prefixes and suffixes used to
// resolve, so a reader holding one has to be told that this form is gone rather than left to
// wonder which node the tool meant.
func HexHandleNote(input string) string {
	if !IsHexHandle(input) {
		return ""
	}
	return "; a fragment of an id is not resolved, only the whole handle a node prints"
}

// NotFoundError names the id that could not be resolved.
type NotFoundError struct{ Input string }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("%s: %q (%s; wp status lists the handles%s)",
		ErrNotFound, e.Input, AcceptedForms, HexHandleNote(e.Input))
}

func (e *NotFoundError) Unwrap() error { return ErrNotFound }

// DanglingParentError reports an edge to a node the stream does not know.
type DanglingParentError struct {
	Node   uuid.UUID
	Parent uuid.UUID
	Kind   Kind
}

func (e *DanglingParentError) Error() string {
	return fmt.Sprintf("%s references parent %s, which the stream does not have",
		Short(e.Node), Short(e.Parent))
}

// CycleError lists the nodes involved.
type CycleError struct{ Nodes []uuid.UUID }

func (e *CycleError) Error() string {
	parts := make([]string, 0, len(e.Nodes))
	for _, id := range e.Nodes {
		parts = append(parts, Short(id))
	}
	return fmt.Sprintf("%s: %s", ErrCycle, strings.Join(parts, " -> "))
}

func (e *CycleError) Unwrap() error { return ErrCycle }

// Graph is the in-memory projection of one feature stream journal.
type Graph struct {
	feature     string
	baseCommit  string
	merged      bool
	partial     bool
	mergedNodes []uuid.UUID
	mergedTree  string
	// openMerge is the assembly session the journal has not seen finished.
	openMerge   *mergePlan
	mergedPaths []string
	mergedOn    string
	// mergedStat is the size the last GRAPH_MERGED record measured, if it measured anything.
	mergedStat mergedSize
	// boundBranch is the branch this stream claims, and boundSeq is the sequence number of the
	// record that said so. Two streams answering to one branch is decided by the newest claim, so
	// the answer comes from the journal and not from a file a checkout can lose.
	boundBranch string
	boundSeq    int64

	nodes map[uuid.UUID]*Node
	order []uuid.UUID
	// aliases maps a lowercased alias to the ACTIVE node answering to it. Removing a node frees
	// the name: the journal keeps naming the old node by uuid, and a new atom may deserve the name.
	aliases map[string]uuid.UUID
}

// Build replays records into a graph and validates the result: parents must exist,
// the graph must stay acyclic and no record may address an unknown node.
func Build(feature string, events []Event) (*Graph, error) {
	g := &Graph{
		feature: feature,
		nodes:   map[uuid.UUID]*Node{},
		aliases: map[string]uuid.UUID{},
	}
	for i, ev := range events {
		if err := g.apply(ev); err != nil {
			return nil, fmt.Errorf("record %d (%s): %w", i+1, ev.Kind, err)
		}
	}
	if cycle := g.findCycle(); cycle != nil {
		return nil, &CycleError{Nodes: cycle}
	}
	return g, nil
}

func (g *Graph) apply(ev Event) error {
	switch ev.Kind {
	case EventStreamCreated:
		g.baseCommit = ev.BaseCommit
		if ev.Branch != "" {
			// The first record can already carry the claim: a stream planned on a branch owns it
			// from the moment it exists.
			g.boundBranch, g.boundSeq = ev.Branch, ev.Seq
		}
		return nil

	case EventStreamUnbound:
		if g.boundBranch == ev.Branch {
			g.boundBranch, g.boundSeq = "", ev.Seq
		}
		return nil

	case EventStreamArchived:
		// The last word of a stream moves no state: the archive is the fact, and it is the file's
		// location that says so. The record is kept for 'wp history', not for the graph.
		return nil

	case EventStreamBound:
		// The claim moves by being written down, and the newest record wins: 'which branch owns
		// this stream' must be answerable from the file alone, in the order the decisions happened.
		if ev.Branch == "" {
			return fmt.Errorf("stream bound with no branch")
		}
		g.boundBranch, g.boundSeq = ev.Branch, ev.Seq
		return nil

	case EventNodeAdded, EventNodeForked:
		if _, dup := g.nodes[ev.Node]; dup {
			return fmt.Errorf("node %s created twice", Short(ev.Node))
		}
		for _, p := range ev.Parents {
			if p == ev.Node {
				return &CycleError{Nodes: []uuid.UUID{ev.Node, ev.Node}}
			}
			if _, ok := g.nodes[p]; !ok {
				return &DanglingParentError{Node: ev.Node, Parent: p, Kind: ev.Kind}
			}
		}
		n := &Node{
			ID:        ev.Node,
			Seq:       ev.Seq,
			Created:   ev.TS,
			Intent:    ev.Intent,
			Invariant: ev.Invariant,
			Review:    ev.Review != nil && *ev.Review,
			Alias:     ev.Alias,
			Touches:   ev.Touches,
			Parents:   slices.Clone(ev.Parents),
			Status:    StatusPending,
			// The family is derived from the chain (ForkRoot), never stored twice: one fact, one
			// answer, and the record carries the root for the audit.
			ForkedFrom: ev.From,
			BaseCommit: ev.BaseCommit,
		}
		if n.Alias != "" {
			key := strings.ToLower(n.Alias)
			if other, taken := g.aliases[key]; taken {
				return fmt.Errorf("alias %q names node %s already", n.Alias, Short(other))
			}
			g.aliases[key] = n.ID
		}
		g.nodes[n.ID] = n
		g.order = append(g.order, n.ID)
		for _, p := range n.Parents {
			parent := g.nodes[p]
			if !slices.Contains(parent.Children, n.ID) {
				parent.Children = append(parent.Children, n.ID)
			}
		}
		return nil

	case EventNodeEdited:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		if ev.Intent != "" {
			n.Intent = ev.Intent
		}
		if ev.Invariant != "" {
			n.Invariant = ev.Invariant
		}
		if ev.Review != nil {
			n.Review = *ev.Review
		}
		// The scope is restated only when the record says so. An edit that changes the intent must
		// not silently widen or narrow the mask the sandbox rules are enforced with.
		if ev.ReplaceTouches {
			n.Touches = slices.Clone(ev.Touches)
		}
		// A re-described node is a new version: its healing budget starts over, while
		// the earlier attempts stay readable in the journal.
		n.Attempts = 0
		n.Log = ""
		n.TimedOut = false
		return nil

	case EventNodeStale:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		// STALE is a claim about work: "what this node proved is void, replay it". A node nobody
		// started holds no work, so the claim is about nothing. Marking it anyway turned a plan of
		// twenty unstarted nodes into twenty nodes waiting for a replay, and made an edit of one
		// unstarted node report it as stale by itself.
		if !n.hasWork() {
			return nil
		}
		n.Status = StatusStale
		n.StaleCause = ev.Cause
		n.StaleNote = ev.Note
		// Invalidated work has to be replayed, and a replay earns a fresh attempt budget.
		n.Attempts = 0
		n.Log = ""
		n.TimedOut = false
		return nil

	case EventNodeStarted:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		n.Status = StatusRunning
		n.Worktree = ev.Worktree
		n.Branch = ev.Branch
		n.StartedAt = ev.TS
		if ev.BaseCommit != "" && ev.BaseCommit != n.BaseCommit {
			// The sandbox now stands on a new combination of parent snapshots, and that combination
			// is what the node's work must be measured against from now on. A start that reuses a
			// sandbox without moving it records the same base and remembers nothing new.
			n.BaseCommit = ev.BaseCommit
			g.rememberBase(n)
		}
		return nil

	case EventNodeAborted:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		// The attempt is abandoned, the work is not: the snapshot and the attempts already
		// spent stay, and whoever picks the node up next gets a fresh claim on it.
		n.StartedAt = time.Time{}
		if ev.Commit != "" {
			n.Commit = ev.Commit
		}
		if ev.BaseCommit != "" {
			n.BaseCommit = ev.BaseCommit
		}
		if ev.Discarded {
			// The sandbox and everything uncommitted in it are gone, and the branch no longer
			// carries the snapshot: the node starts over, with its attempts still counted.
			n.Commit = ""
			n.Log = ""
			n.TimedOut = false
		}
		if n.Attempts > 0 {
			n.Status = StatusHealing
		} else {
			n.Status = StatusPending
		}
		return nil

	case EventNodeRelinked:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		for _, p := range ev.Parents {
			if p == ev.Node {
				return &CycleError{Nodes: []uuid.UUID{ev.Node, ev.Node}}
			}
			if _, ok := g.nodes[p]; !ok {
				return &DanglingParentError{Node: ev.Node, Parent: p, Kind: ev.Kind}
			}
		}
		// The new list replaces the old one wholesale, and the two directions of every edge are
		// rewritten together: a graph whose children disagree with its parents is a graph that lies.
		keep := make(map[uuid.UUID]bool, len(ev.Parents))
		for _, p := range ev.Parents {
			keep[p] = true
		}
		for _, old := range g.Parents(n) {
			if !keep[old.ID] {
				old.Children = withoutID(old.Children, n.ID)
			}
		}
		for _, p := range g.byIDs(ev.Parents) {
			if !slices.Contains(p.Children, n.ID) {
				p.Children = append(p.Children, n.ID)
			}
		}
		n.Parents = slices.Clone(ev.Parents)
		// The rewire changes the ground under the node and everything above it. The node itself
		// reports the change through its own base memory: a parent that was never recorded as a
		// base, or one whose edge was taken away, reads as drift. Everything above it carries the
		// mark, because their patches sit on the shape the old edges made. 'wp replay' is what
		// carries a patch onto the new ground, and 'wp link' itself never rewrites history.
		for _, descendant := range g.Descendants(n) {
			if descendant.baseParents != nil {
				descendant.relinked = append(descendant.relinked, ev.Node)
			}
		}
		if cycle := g.findCycle(); cycle != nil {
			return &CycleError{Nodes: cycle}
		}
		return nil

	case EventNodeRemoved:
		n, ok := g.nodes[ev.Node]
		if !ok {
			return nil // the node is already out of the graph: removal is idempotent
		}
		if kids := g.Children(n); len(kids) > 0 {
			return fmt.Errorf("node %s still has %d descendant(s): a cascade removes leaves first",
				Short(n.ID), len(kids))
		}
		g.drop(n)
		return nil

	case EventAttemptsReset:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		n.Attempts = 0
		n.Log = ""
		n.TimedOut = false
		if n.Status == StatusBlocked {
			n.Status = StatusHealing
		}
		return nil

	case EventNodeCommitted:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		n.Commit = ev.Commit
		// The size of the delta belongs to the snapshot, not to the node: a later record replaces
		// it, and a journal that measured nothing leaves the count unknown.
		if ev.HasSize {
			n.snapshotFiles = &ev.Files
		} else if ev.Commit != "" {
			n.snapshotFiles = nil
		}
		// The snapshot moved, so the ground under it is now a fact the journal states. A record
		// without a base says nothing about it, and the old memory stands.
		if ev.BaseCommit != "" && ev.BaseCommit != n.BaseCommit {
			n.BaseCommit = ev.BaseCommit
			g.rememberBase(n)
		}
		return nil

	case EventCheckRan:
		// 'wp check' proved the sandbox and changed nothing else. The record is validated (an
		// unknown kind must not read as a healthy one) and deliberately moves no field: a run that
		// did not take a snapshot cannot be allowed to claim the node was proven.
		_, err := g.must(ev.Node)
		return err

	case EventCheckPassed:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		n.Log = ""
		n.TimedOut = false
		n.Checked = ev.TS
		// A passing run discharges the invalidation: the node was stale because its parents moved,
		// and it has just been proved against them. Carrying the marker into VERIFIED made the graph
		// report a node as both verified and stale, and "stale by <itself>" was the common case -
		// the edit that marked it named it as the cause.
		n.StaleCause = uuid.Nil()
		n.StaleNote = ""
		if n.Review {
			n.Status = StatusReview
		} else {
			n.Status = StatusVerified
		}
		return nil

	case EventCheckFailed:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		attempt := ev.Attempt
		if attempt <= n.Attempts {
			attempt = n.Attempts + 1
		}
		n.Attempts = attempt
		n.Log = ev.Log
		n.TimedOut = ev.TimedOut
		n.Checked = ev.TS
		n.Status = StatusHealing
		if n.Attempts >= MaxAttempts {
			n.Status = StatusBlocked
		}
		return nil

	case EventNodeApproved:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		// The gate is checked here, and not only by the command that records the approval, so
		// that no other path - a future command, a hand edited journal, an older binary - can
		// hand a node VERIFIED without a human having said so.
		if n.Status != StatusReview {
			return fmt.Errorf("%w: node %s was approved while %s, not REVIEW",
				ErrApprovalWithoutGate, Short(n.ID), n.Status)
		}
		// A human accepting the node discharges the invalidation the same way a passing run does:
		// after approval there is nothing left stale about it.
		n.Status = StatusVerified
		n.StaleCause = uuid.Nil()
		n.StaleNote = ""
		if ev.Commit != "" {
			n.Commit = ev.Commit
		}
		return nil

	case EventNodeReplayed:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		// The record carries the attempts the moved snapshot keeps. Invalidated work is replayed as
		// a new version and comes back with a fresh budget, which is what a record without a count
		// says. A VERIFIED node only changes base, so the command writes the number it already spent:
		// drifting upstream cannot hand a node retries it had used up.
		n.Attempts = max(ev.Attempt, 0)
		n.Log = ""
		n.TimedOut = false
		if ev.Commit != "" {
			n.Commit = ev.Commit
		}
		if ev.BaseCommit != "" && !ev.Conflict && ev.BaseCommit != n.BaseCommit {
			// A replay carries the patch onto the parents as they are now, which is the one
			// operation that discharges a drifted base: the snapshot sits on the new combination
			// from this record on. A conflict carried nothing - the snapshot the node still points
			// at is the old one, on the old ground - so the drift stays where the operator can see
			// it: a rebase that was attempted and not finished is still owed.
			n.BaseCommit = ev.BaseCommit
			g.rememberBase(n)
		}
		// A conflicted replay records no new sandbox path: the one it already has stays,
		// because the directory is still there waiting for a manual resolution.
		if ev.Worktree != "" {
			n.Worktree = ev.Worktree
		}
		n.Status = StatusRunning
		if ev.Conflict {
			attempt := ev.Attempt
			if attempt < 1 {
				attempt = 1
			}
			n.Attempts = attempt
			n.Log = ev.Log
			n.Status = StatusHealing
			if n.Attempts >= MaxAttempts {
				n.Status = StatusBlocked
			}
		}
		return nil

	case EventNodeDiscarded:
		// The discard is the removal: the children were relinked onto the winner before this
		// record, so the node leaves with nothing hanging on it. The insurance ref outlives it.
		n, ok := g.nodes[ev.Node]
		if !ok {
			return nil // idempotent: a discard of a node already out is not an error
		}
		g.drop(n)
		return nil

	case EventMergeStarted:
		// The plan of an assembly session is the record, not the scratch file beside it: the file
		// caches the state of a conflict, while "which nodes, from which base, in how many steps" is
		// a decision the journal already states. Keeping it here is what lets 'wp merge --continue'
		// survive a lost .waypoint directory.
		g.openMerge = &mergePlan{nodes: slices.Clone(ev.Merged), base: ev.BaseCommit,
			steps: len(ev.Merged), seq: ev.Seq, indexBefore: ev.IndexBefore}
		if ev.Steps > 0 {
			g.openMerge.steps = ev.Steps
		}
		return nil

	case EventMergeAborted:
		g.openMerge = nil
		return nil

	case EventWorkSaved:
		// The record is the insurance itself; the graph keeps no state for it. The node it names is
		// usually on its way out, and a projection that moved fields here would be moving them for
		// a node that no longer exists.
		return nil

	case EventWorktreeRemoved:
		n, err := g.must(ev.Node)
		if err != nil {
			return err
		}
		n.Worktree = ""
		n.StartedAt = time.Time{}
		if n.Status == StatusRunning || n.Status == StatusHealing {
			n.Status = StatusStale
		}
		// The attempt budget is deliberately untouched: losing a sandbox directory is not a
		// failed check, and only ATTEMPTS_RESET returns spent attempts.
		return nil

	case EventGraphMerged:
		// The session is closed by the assembly it produced.
		g.openMerge = nil
		// The applied set accumulates across records. A partial assembly applied some nodes and
		// left the stream open; the next merge does not unapply the first one, and a node listed
		// here has content in the branch or in the index whether or not it is still in the graph.
		// Losing that is how 'wp rm' learned to say "not applied anywhere" about a staged file.
		for _, id := range ev.Merged {
			if !hasID(g.mergedNodes, id) {
				g.mergedNodes = append(g.mergedNodes, id)
			}
		}
		g.mergedTree = ev.Tree
		g.mergedOn = ev.Branch
		// Applied sets accumulate: a partial assembly and a later completion both wrote paths, and
		// the question "is the landed work still on the branch" is about all of it.
		for _, path := range ev.Paths {
			if !slices.Contains(g.mergedPaths, path) {
				g.mergedPaths = append(g.mergedPaths, path)
			}
		}
		slices.Sort(g.mergedPaths)
		// The newest record wins: it describes the state of the branch now, which is what a reader
		// of 'wp status' is asking about. A record without sizes (older journals) leaves the
		// measurement unreported rather than inventing a zero change.
		g.mergedStat = mergedSize{
			Files: ev.Files, Additions: ev.Additions, Deletions: ev.Deletions,
			Measured: ev.Measured,
		}
		// A partial assembly is not the end of a stream: the unverified nodes stay open,
		// so only a complete merge marks the graph as merged.
		g.partial = ev.Partial
		g.merged = !ev.Partial
		return nil

	default:
		return fmt.Errorf("unknown record kind %q", ev.Kind)
	}
}

func (g *Graph) must(id uuid.UUID) (*Node, error) {
	n, ok := g.nodes[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, Short(id))
	}
	return n, nil
}

// Feature is the stream name the graph was built from.
func (g *Graph) Feature() string { return g.feature }

// BaseCommit is the commit the stream was opened at.
// mergePlan is an unfinished assembly as the journal describes it.
type mergePlan struct {
	nodes       []uuid.UUID
	base        string
	steps       int
	seq         int64
	indexBefore string
}

// OpenMerge returns the assembly session the records leave unfinished, if there is one. A reader
// that has lost .waypoint/merge/*.json can still be told what was in flight.
func (g *Graph) OpenMerge() ([]uuid.UUID, string, int, string, bool) {
	if g.openMerge == nil {
		return nil, "", 0, "", false
	}
	return slices.Clone(g.openMerge.nodes), g.openMerge.base, g.openMerge.steps,
		g.openMerge.indexBefore, true
}

// Bound reports the branch the journal claims for this stream, and the record that claimed it.
// An empty branch means the stream was planned before bindings existed: fsck can migrate it.
func (g *Graph) Bound() (string, int64) { return g.boundBranch, g.boundSeq }

func (g *Graph) BaseCommit() string { return g.baseCommit }

// Merged reports whether the stream was already assembled into the branch.
func (g *Graph) Merged() bool { return g.merged }

// MergedOn is the branch a merged stream was applied to.
func (g *Graph) MergedOn() string { return g.mergedOn }

// PartialMerge reports an assembly made with wp merge --force: some node snapshots were
// applied while others are still open.
func (g *Graph) PartialMerge() bool { return g.partial }

// MergedNodes lists every node this stream has ever assembled, in merge order, across partial
// merges. The set is what the branch and the index were built from; it keeps nodes that were later
// removed, which is exactly the case a caller needs to know about.
func (g *Graph) MergedNodes() []uuid.UUID { return slices.Clone(g.mergedNodes) }

// Applied reports whether a node's snapshot went into the branch or the index at some point.
func (g *Graph) Applied(id uuid.UUID) bool { return hasID(g.mergedNodes, id) }

// MergedTree is the assembled tree the last merge staged; comparing it with the current index is
// how a later merge learns what its own apply would delete.
// SnapshotFiles reports how many paths the node's current snapshot changed, and whether any record
// ever measured it. "unknown" is not "zero": a node planned by an older wp is not a node without a
// delta.
func (g *Graph) SnapshotFiles(n *Node) (int, bool) {
	if n == nil || n.snapshotFiles == nil {
		return 0, false
	}
	return *n.snapshotFiles, true
}

func (g *Graph) MergedTree() string { return g.mergedTree }

// MergedPaths lists the files the recorded assemblies wrote, in sorted order. Journals written
// before the field existed answer with nothing, which means "cannot be proven" rather than "none".
func (g *Graph) MergedPaths() []string { return slices.Clone(g.mergedPaths) }

// mergedSize is the measured size of the last assembly written to the journal.
type mergedSize struct {
	Files, Additions, Deletions int
	Measured                    bool
}

// MergedStat reports the size of the change the last GRAPH_MERGED record applied, and whether the
// record carried one at all.
func (g *Graph) MergedStat() (files, additions, deletions int, measured bool) {
	return g.mergedStat.Files, g.mergedStat.Additions, g.mergedStat.Deletions, g.mergedStat.Measured
}

// Nodes returns nodes in creation order: UUIDv7 ids are time sorted, so this is
// the chronological order of the stream and wp status never reshuffles.
func (g *Graph) Nodes() []*Node {
	out := make([]*Node, 0, len(g.order))
	for _, id := range g.order {
		out = append(out, g.nodes[id])
	}
	return out
}

// Len is the number of nodes.
func (g *Graph) Len() int { return len(g.order) }

// Get returns a node by full id.
func (g *Graph) Get(id uuid.UUID) (*Node, bool) { n, ok := g.nodes[id]; return n, ok }

// Status returns the effective status of a node, resolving the derived READY.
func (g *Graph) Status(n *Node) Status {
	if n == nil {
		return ""
	}
	if n.Status == StatusPending && g.parentsVerified(n) {
		return StatusReady
	}
	return n.Status
}

func (g *Graph) parentsVerified(n *Node) bool {
	for _, p := range n.Parents {
		parent, ok := g.nodes[p]
		if !ok || parent.Status != StatusVerified {
			return false
		}
	}
	return true
}

// rememberBase freezes the snapshots the parents hold right now as the base the node is
// measured against. It is called where the sandbox actually moves onto a base - a start that
// cut a new one, a replay that carried the patch over - and nowhere else, so a re-verify
// cannot talk a node out of a drift it still has.
func (g *Graph) rememberBase(n *Node) {
	seen := make(map[uuid.UUID]string, len(n.Parents))
	for _, p := range n.Parents {
		if parent, ok := g.nodes[p]; ok {
			seen[p] = parent.Commit
		}
	}
	n.baseParents = seen
	// The base moved: whatever a rewire had changed above is now part of what the node is proved
	// against, and the claim is discharged.
	n.relinked = nil
}

// DriftedParents names the parents whose snapshot moved after the node fixed its own base.
//
// This is the second axis of the lifecycle, kept away from Status on purpose. A STALE node was
// invalidated: a requirement changed above it, its work is void and the graph says so. A node
// with a drifted base proved a change that is still true, against parents that have since moved
// - it is green and unmergeable-clean at the same time. Collapsing the two made 'wp replay'
// refuse a VERIFIED node ("nothing to replay") and left the operator lying through 'wp edit'
// about a changed requirement to get the graph moved. A STALE node does not report drift: its
// marker is the stronger claim on the operator's attention, and it already names the command.
func (g *Graph) DriftedParents(n *Node) []uuid.UUID {
	if n == nil || n.Commit == "" || n.baseParents == nil {
		return nil
	}
	if g.Status(n) == StatusStale {
		return nil
	}
	var out []uuid.UUID
	// A rewire above the node is drift too: the ground the patch sits on changed shape even though
	// no parent's snapshot moved.
	for _, id := range n.relinked {
		if _, ok := g.nodes[id]; ok && !hasID(out, id) {
			out = append(out, id)
		}
	}
	// An edge that was taken away is drift too: the patch was built with that parent in the base.
	// The removed ids are sorted so the report is stable between runs: a map walk is not an order.
	var removed []uuid.UUID
	for p := range n.baseParents {
		if !hasID(n.Parents, p) && !hasID(out, p) {
			removed = append(removed, p)
		}
	}
	slices.SortFunc(removed, func(a, b uuid.UUID) int { return a.Compare(b) })
	out = append(out, removed...)
	for _, p := range n.Parents {
		parent, ok := g.nodes[p]
		// A parent with no snapshot has nothing to have moved away from.
		if !ok || parent.Commit == "" {
			continue
		}
		if was, had := n.baseParents[p]; !had || was != parent.Commit {
			out = append(out, p)
		}
	}
	return out
}

// NeedsRebase reports that a node holds a snapshot whose parents have moved on. The change it
// records is verified and still worth keeping; only its base is stale.
func (g *Graph) NeedsRebase(n *Node) bool {
	return len(g.DriftedParents(n)) > 0
}

// Drifted lists the nodes waiting on a rebase, in topological order, so a report names the
// deepest work first: rebase that one and the nodes under it move with it.
func (g *Graph) Drifted() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if g.NeedsRebase(n) {
			out = append(out, n)
		}
	}
	return out
}

// ResolveID turns a node argument into an id. Three things are accepted, in this order: the alias of
// a live node (matched in full, case-insensitively), the complete 36-character uuid, and the exact
// handle wp prints for a node — its 8-character id tail.
//
// The alias comes first because it is the name a human or an agent chose, and it is unique by
// construction.
//
// The exact handle stays typeable for one plain reason: every command line wp suggests is written
// with it ('next: wp start 06e38dfc'), so a tool that prints an address it refuses to be given back
// has invented a chore and a class of avoidable errors. Nodes with an alias print the alias, and
// CheckAlias rejects an alias that reads like an id fragment, so a printed handle keeps meaning one
// thing.
//
// Fragments are not resolved. Neither a prefix, nor a suffix, nor the part before or after a dash:
// UUIDv7 begins with a 48-bit millisecond timestamp, so nodes added in one batch share their leading
// characters, and prefix matching manufactured ambiguity where the caller simply had not looked at
// the tail. wp status prints handles; that is the input.
func (g *Graph) ResolveID(input string) (uuid.UUID, error) {
	raw := strings.ToLower(strings.TrimSpace(input))
	if raw == "" {
		return uuid.Nil(), ErrEmptyID
	}
	if id, ok := g.aliases[raw]; ok {
		return id, nil
	}
	if len(raw) == 36 {
		if id, err := uuid.Parse(raw); err == nil {
			if _, ok := g.nodes[id]; ok {
				return id, nil
			}
		}
		return uuid.Nil(), &NotFoundError{Input: input}
	}
	if len(raw) == shortHandleLen {
		var found uuid.UUID
		var clash []uuid.UUID
		for id := range g.nodes {
			if Short(id) != raw {
				continue
			}
			if found == uuid.Nil() {
				found = id
				continue
			}
			clash = append(clash, id)
		}
		if found != uuid.Nil() {
			if len(clash) > 0 {
				return uuid.Nil(), &HandleClashError{Handle: raw, Nodes: append(clash, found)}
			}
			return found, nil
		}
	}
	return uuid.Nil(), &NotFoundError{Input: input}
}

// HandleClashError is the case the tail can theoretically reach: two live nodes whose printed handle
// is the same 8 characters. It is reported instead of guessed, with the full uuids so the caller can
// go on working.
type HandleClashError struct {
	Nodes  []uuid.UUID
	Handle string
}

func (e *HandleClashError) Error() string {
	parts := make([]string, 0, len(e.Nodes))
	for _, id := range e.Nodes {
		parts = append(parts, id.String())
	}
	return fmt.Sprintf("the handle %q names %d nodes: %s", e.Handle, len(e.Nodes), strings.Join(parts, ", "))
}

// CheckAlias reports whether an alias may name a node of this stream. It rejects a shape that
// cannot be printed or typed back, a name another node already answers to (including nodes
// that were removed, so one journal record keeps naming one node), and a name that reads as an id
// fragment, which would make a printed handle mean two different things. Removed nodes do
// not hold names: they stay reachable by uuid.
func (g *Graph) CheckAlias(alias string) error {
	if !ValidAlias(alias) {
		return fmt.Errorf("%w: %q wants 1 to 32 letters, digits, dot-free underscores or dashes",
			ErrAliasShape, alias)
	}
	key := strings.ToLower(alias)
	if other, live := g.aliases[key]; live {
		return fmt.Errorf("%w: %q already names node %s", ErrAliasTaken, alias, Short(other))
	}
	for _, id := range g.order {
		digits := hexDigits(id)
		if strings.HasPrefix(digits, key) || strings.HasSuffix(digits, key) {
			return fmt.Errorf("%w: %q also matches the id of node %s", ErrAliasShadows, alias, Short(id))
		}
	}
	return nil
}

// ByAlias returns the node an alias names, if the stream has one.
func (g *Graph) ByAlias(alias string) (*Node, bool) {
	id, ok := g.aliases[strings.ToLower(strings.TrimSpace(alias))]
	if !ok {
		return nil, false
	}
	n, ok := g.nodes[id]
	return n, ok
}

// RemoveNode drops a node from the projection and returns the nodes that left with it, leaves
// first. That is the order a caller must record NODE_REMOVED in: every record then addresses a
// node whose descendants are already gone.
//
// With cascade false, a node other nodes depend on is refused with *DescendantsError, because
// dropping it would silently orphan work. Removal is a projection of the journal: writing the
// records is the caller's job, and re-reading the stream is what makes the change durable.
func (g *Graph) RemoveNode(id uuid.UUID, cascade bool) ([]*Node, error) {
	n, ok := g.nodes[id]
	if !ok {
		return nil, &NotFoundError{Input: Short(id)}
	}
	family := []*Node{n}
	if cascade {
		family = append(family, g.Descendants(n)...)
	} else if kids := g.Children(n); len(kids) > 0 {
		return nil, &DescendantsError{Node: id, Children: nodeIDs(kids)}
	}

	// Creation order is a topological order (a node can only depend on nodes recorded before
	// it), so walking the family backwards removes every descendant before its ancestor.
	var removed []*Node
	for i := len(family) - 1; i >= 0; i-- {
		cur, live := g.nodes[family[i].ID]
		if !live {
			continue
		}
		g.drop(cur)
		removed = append(removed, cur)
	}
	return removed, nil
}

// hasID reports whether a list of ids holds one.
func hasID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, known := range ids {
		if known == id {
			return true
		}
	}
	return false
}

// drop takes one node out of the projection, out of every edge that mentioned it, and frees its
// alias: the journal names removed nodes by uuid, so the handle is available again.
func (g *Graph) drop(n *Node) {
	for _, parent := range g.Parents(n) {
		parent.Children = withoutID(parent.Children, n.ID)
	}
	for _, child := range g.Children(n) {
		child.Parents = withoutID(child.Parents, n.ID)
	}
	if n.Alias != "" {
		// The name is freed with the node. Old records that mention it stay readable: they carry
		// the uuid, which is what the journal is for.
		delete(g.aliases, strings.ToLower(n.Alias))
	}
	delete(g.nodes, n.ID)
	g.order = withoutID(g.order, n.ID)
}

// AbortNode releases the claim a running node holds on a worker and returns the status the
// node comes back to: HEALING when it already spent an attempt, otherwise workable from the
// start. With discardWork the sandbox is treated as thrown away as well, so the node no longer
// claims a snapshot nobody can amend onto.
func (g *Graph) AbortNode(id uuid.UUID, discardWork bool) (Status, error) {
	n, err := g.must(id)
	if err != nil {
		return "", err
	}
	if status := g.Status(n); status != StatusRunning {
		return "", fmt.Errorf("%w: %s is %s", ErrNotRunning, Short(id), status)
	}
	n.StartedAt = time.Time{}
	if discardWork {
		n.Commit = ""
		n.Log = ""
		n.TimedOut = false
		n.Worktree = ""
	}
	if n.Attempts > 0 {
		n.Status = StatusHealing
		return n.Status, nil
	}
	n.Status = StatusPending
	return g.Status(n), nil
}

// ResetAttempts gives a BLOCKED node its healing budget back and returns the number of attempts
// it forgets. Only an exhausted node needs it: HEALING still has attempts of its own, and a
// VERIFIED one is done.
func (g *Graph) ResetAttempts(id uuid.UUID) (int, error) {
	n, err := g.must(id)
	if err != nil {
		return 0, err
	}
	if status := g.Status(n); status != StatusBlocked {
		return 0, fmt.Errorf("%w: %s is %s", ErrNotBlocked, Short(id), status)
	}
	from := n.Attempts
	n.Attempts = 0
	n.Log = ""
	n.TimedOut = false
	n.Status = StatusHealing
	return from, nil
}

// nodeIDs renders nodes as ids, keeping the given order.
func nodeIDs(nodes []*Node) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

// withoutID returns ids without one element, without touching the input slice.
func withoutID(ids []uuid.UUID, id uuid.UUID) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, have := range ids {
		if have != id {
			out = append(out, have)
		}
	}
	return out
}

// Parents returns the dependencies of a node.
func (g *Graph) Parents(n *Node) []*Node { return g.byIDs(n.Parents) }

// Children returns the nodes waiting on a node.
func (g *Graph) Children(n *Node) []*Node { return g.byIDs(n.Children) }

func (g *Graph) byIDs(ids []uuid.UUID) []*Node {
	out := make([]*Node, 0, len(ids))
	for _, id := range ids {
		if n, ok := g.nodes[id]; ok {
			out = append(out, n)
		}
	}
	return out
}

// Descendants returns every node reachable through dependencies, in creation
// order, without the start node. wp edit uses it to cascade invalidation.
func (g *Graph) Descendants(start *Node) []*Node { return g.reachable(start, true) }

// ForkRoot returns the node a fork chain started at. Forking a fork keeps the family
// together, so "how many variants exist for this step" has exactly one answer.
func (g *Graph) ForkRoot(n *Node) *Node {
	if n == nil {
		return nil
	}
	seen := map[uuid.UUID]bool{n.ID: true}
	cur := n
	for {
		parent, ok := g.nodes[cur.ForkedFrom]
		if !ok || cur.ForkedFrom == uuid.Nil() || seen[parent.ID] {
			return cur
		}
		seen[parent.ID] = true
		cur = parent
	}
}

// Variants returns a node together with every alternative forked from it or from one of
// its forks, in creation order: the competing hypotheses for one step of the graph.
func (g *Graph) Variants(n *Node) []*Node {
	root := g.ForkRoot(n)
	if root == nil {
		return nil
	}
	out := []*Node{root}
	for _, candidate := range g.orderNodes() {
		if candidate.ID == root.ID || g.ForkRoot(candidate) != root {
			continue
		}
		out = append(out, candidate)
	}
	slices.SortFunc(out, byCreation)
	return out
}

// Ancestors returns every dependency of a node, transitively, in creation order.
func (g *Graph) Ancestors(start *Node) []*Node { return g.reachable(start, false) }

func (g *Graph) reachable(start *Node, down bool) []*Node {
	if start == nil {
		return nil
	}
	seen := map[uuid.UUID]bool{start.ID: true}
	queue := []*Node{start}
	var out []*Node
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		next := cur.Children
		if !down {
			next = cur.Parents
		}
		for _, n := range g.byIDs(next) {
			if seen[n.ID] {
				continue
			}
			seen[n.ID] = true
			out = append(out, n)
			queue = append(queue, n)
		}
	}
	slices.SortFunc(out, byCreation)
	return out
}

// Workable returns the nodes an agent can take now: READY, HEALING or STALE.
func (g *Graph) Workable() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if Workable(g.Status(n)) {
			out = append(out, n)
		}
	}
	return out
}

// Running returns the nodes that hold a sandbox right now, in creation order. They are not
// workable - somebody owns them - and wp next reports them so that a wedged attempt is visible
// instead of being a silent deadlock.
func (g *Graph) Running() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if g.Status(n) == StatusRunning {
			out = append(out, n)
		}
	}
	return out
}

// Verified returns the green nodes in topological order, the input of a merge.
// Frontier returns the maximal verified nodes: those that no verified descendant covers, in
// topological order. A join's snapshot already holds its parents' merged state - the base of a
// multi-parent node is the merged tree of its parents - so the assembly takes the joins and folds
// the parents into them instead of colliding the parents again. That is the difference between a
// merge that dies on a conflict the graph already resolved, and a merge that starts from the
// resolution.
func (g *Graph) Frontier() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if n.Status != StatusVerified {
			continue
		}
		covered := false
		for _, d := range g.Descendants(n) {
			if d.Status == StatusVerified {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, n)
		}
	}
	return out
}

// CoveringFrontier returns the first frontier node that covers n: the maximal descendant whose
// snapshot already holds n's change. Nil when no verified descendant covers the node.
func (g *Graph) CoveringFrontier(n *Node, frontier []*Node) *Node {
	if n == nil {
		return nil
	}
	inFrontier := make(map[uuid.UUID]bool, len(frontier))
	for _, f := range frontier {
		inFrontier[f.ID] = true
	}
	for _, d := range g.reachable(n, true) {
		if inFrontier[d.ID] {
			return d
		}
	}
	return nil
}

func (g *Graph) Verified() ([]*Node, error) {
	sorted, err := g.TopoSort()
	if err != nil {
		return nil, err
	}
	var out []*Node
	for _, n := range sorted {
		if n.Status == StatusVerified {
			out = append(out, n)
		}
	}
	return out, nil
}

// Pending returns nodes that are not verified yet, which blocks a merge.
func (g *Graph) Pending() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if n.Status != StatusVerified {
			out = append(out, n)
		}
	}
	return out
}

// ActiveWorktrees lists nodes that still own a sandbox directory.
func (g *Graph) ActiveWorktrees() []*Node {
	var out []*Node
	for _, n := range g.orderNodes() {
		if n.Worktree != "" {
			out = append(out, n)
		}
	}
	return out
}

// Counts tallies effective statuses, for the status header.
func (g *Graph) Counts() map[Status]int {
	out := map[Status]int{}
	for _, n := range g.orderNodes() {
		out[g.Status(n)]++
	}
	return out
}

// TopoSort returns nodes so that every node follows its parents. Ties break by
// creation order, which makes the output deterministic.
func (g *Graph) TopoSort() ([]*Node, error) {
	indegree := make(map[uuid.UUID]int, len(g.nodes))
	for _, n := range g.nodes {
		indegree[n.ID] = len(n.Parents)
	}
	ready := make([]*Node, 0, len(g.nodes))
	for _, n := range g.orderNodes() {
		if indegree[n.ID] == 0 {
			ready = append(ready, n)
		}
	}
	out := make([]*Node, 0, len(g.nodes))
	for len(ready) > 0 {
		slices.SortFunc(ready, byCreation)
		n := ready[0]
		ready = ready[1:]
		out = append(out, n)
		for _, child := range g.byIDs(n.Children) {
			indegree[child.ID]--
			if indegree[child.ID] == 0 {
				ready = append(ready, child)
			}
		}
	}
	if len(out) != len(g.nodes) {
		stuck := make([]uuid.UUID, 0)
		for _, n := range g.orderNodes() {
			if !slices.Contains(out, n) {
				stuck = append(stuck, n.ID)
			}
		}
		return nil, &CycleError{Nodes: stuck}
	}
	return out, nil
}

// HasCycle reports whether the dependency edges contain a cycle.
func (g *Graph) HasCycle() bool {
	_, err := g.TopoSort()
	return err != nil
}

// WouldCycle reports whether recording the dependency "child after parent" would
// close a loop: that happens when parent is already reachable from child.
func (g *Graph) WouldCycle(parent, child uuid.UUID) bool {
	if parent == child {
		return true
	}
	if _, ok := g.nodes[parent]; !ok {
		return false
	}
	c, ok := g.nodes[child]
	if !ok {
		// A node the stream does not have yet cannot be an ancestor of anything.
		return false
	}
	for _, d := range g.Descendants(c) {
		if d.ID == parent {
			return true
		}
	}
	return false
}

// Layer is the longest dependency distance of a node from a root, used to indent
// the graph in wp status.
func (g *Graph) Layer(n *Node) int {
	return g.layer(n, map[uuid.UUID]bool{})
}

func (g *Graph) layer(n *Node, seen map[uuid.UUID]bool) int {
	if len(n.Parents) == 0 || seen[n.ID] {
		return 0
	}
	seen[n.ID] = true
	depth := 0
	for _, p := range g.byIDs(n.Parents) {
		if d := g.layer(p, seen) + 1; d > depth {
			depth = d
		}
	}
	return depth
}

// findCycle returns the nodes of a cycle, or nil for a valid DAG.
func (g *Graph) findCycle() []uuid.UUID {
	const (
		free = iota
		onPath
		done
	)
	state := make(map[uuid.UUID]int, len(g.nodes))
	var path []uuid.UUID
	var found []uuid.UUID

	var visit func(*Node) bool
	visit = func(n *Node) bool {
		switch state[n.ID] {
		case onPath:
			start := slices.Index(path, n.ID)
			found = append(append([]uuid.UUID{}, path[start:]...), n.ID)
			return true
		case done:
			return false
		}
		state[n.ID] = onPath
		path = append(path, n.ID)
		for _, c := range g.byIDs(n.Children) {
			if visit(c) {
				return true
			}
		}
		path = path[:len(path)-1]
		state[n.ID] = done
		return false
	}
	for _, n := range g.orderNodes() {
		if state[n.ID] == free && visit(n) {
			return found
		}
	}
	return nil
}

func (g *Graph) orderNodes() []*Node {
	out := make([]*Node, 0, len(g.order))
	for _, id := range g.order {
		out = append(out, g.nodes[id])
	}
	return out
}

func byCreation(a, b *Node) int {
	if a.Seq != b.Seq {
		return int(a.Seq - b.Seq)
	}
	return a.ID.Compare(b.ID)
}

func hexDigits(id uuid.UUID) string {
	return strings.ReplaceAll(id.String(), "-", "")
}

// IDs returns node ids in creation order.
func (g *Graph) IDs() []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(g.nodes))
	for _, id := range g.order {
		ids = append(ids, id)
	}
	return slices.Clone(ids)
}

// String renders a compact one-line-per-node summary, used in error hints.
func (g *Graph) String() string {
	var b strings.Builder
	for _, n := range g.orderNodes() {
		fmt.Fprintf(&b, "%s %s %s\n", n.Short(), g.Status(n), n.Intent)
	}
	return b.String()
}

// statusOrder is the display order of the status summary.
var statusOrder = []Status{
	StatusVerified, StatusReview, StatusReady, StatusRunning,
	StatusHealing, StatusStale, StatusBlocked, StatusPending,
}

// Summary renders "3 verified, 1 ready" for the status header.
func (g *Graph) Summary() string {
	counts := g.Counts()
	parts := make([]string, 0, len(counts))
	for _, s := range statusOrder {
		if c := counts[s]; c > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c, strings.ToLower(string(s))))
		}
	}
	return strings.Join(parts, ", ")
}

// Statuses lists every status a projection can produce, in lifecycle order.
// READY is derived, so it is not stored anywhere but is reported by Status.
func Statuses() []Status {
	return []Status{
		StatusPending, StatusReady, StatusRunning, StatusHealing,
		StatusStale, StatusReview, StatusVerified, StatusBlocked,
	}
}
