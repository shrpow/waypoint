// Package graph holds the pure DAG logic of a feature stream: node states,
// dependency edges, UUID prefix resolution, topological order and invalidation.
//
// It is a projection, not a store: it takes normalised journal records and derives
// the current state. It touches neither the file system nor git, which keeps the
// state machine of Waypoint testable without a repository.
//
// Events are facts, statuses are consequences: a record such as "the invariant
// failed on attempt 2" implies HEALING, and three failed attempts imply BLOCKED.
// Only the fact is stored, so a journal cannot contain a contradictory pair.
package graph

import (
	"regexp"
	"strings"
	"time"
	"uuid"
)

// Status is the state of a node in the lifecycle of a stream.
type Status string

const (
	// StatusPending: created, parents not all verified yet.
	StatusPending Status = "PENDING"
	// StatusReady is derived, never stored: a pending node whose parents are all
	// verified. It is the state an agent acts on.
	StatusReady Status = "READY"
	// StatusRunning: a worktree exists and the node is being worked on.
	StatusRunning Status = "RUNNING"
	// StatusHealing: the invariant failed and attempts remain.
	StatusHealing Status = "HEALING"
	// StatusStale: an ancestor changed, so the node patch must be replayed.
	StatusStale Status = "STALE"
	// StatusReview: the invariant passed but a human must approve.
	StatusReview Status = "REVIEW"
	// StatusVerified: the invariant passed and descendants are unblocked.
	StatusVerified Status = "VERIFIED"
	// StatusBlocked: attempts are exhausted, a human takes over.
	StatusBlocked Status = "BLOCKED"
)

// MaxAttempts is the self-healing budget of one node version. A replay resets it,
// because the code the invariant runs against has changed.
const MaxAttempts = 3

// Kind mirrors the journal record names so this context can project a stream
// without importing the package that writes it. The composite root adapts the
// two representations.
type Kind string

const (
	EventStreamCreated  Kind = "STREAM_CREATED"
	EventStreamBound    Kind = "STREAM_BOUND"
	EventStreamUnbound  Kind = "STREAM_UNBOUND"
	EventStreamArchived Kind = "STREAM_ARCHIVED"
	EventNodeAdded      Kind = "NODE_ADDED"
	EventNodeForked     Kind = "NODE_FORKED"
	EventNodeEdited     Kind = "NODE_EDITED"
	EventNodeStale      Kind = "NODE_STALE"
	EventNodeStarted    Kind = "NODE_STARTED"
	EventNodeCommitted  Kind = "NODE_COMMITTED"
	EventNodeAborted    Kind = "NODE_ABORTED"
	EventNodeRemoved    Kind = "NODE_REMOVED"
	EventNodeRelinked   Kind = "NODE_RELINKED"
	// EventWorkSaved is an audit-only record like EventCheckRan: it is projected so that an unknown
	// kind never reads as a valid one, and it moves no field of the node.
	EventWorkSaved     Kind = "WORK_SAVED"
	EventMergeStarted  Kind = "MERGE_STARTED"
	EventNodeDiscarded Kind = "NODE_DISCARDED"
	EventAttemptsReset Kind = "ATTEMPTS_RESET"
	EventCheckPassed   Kind = "CHECK_PASSED"
	// EventCheckRan is an audit-only record: it is projected so that an unknown kind never reads as
	// a valid one, and it moves no field of the node.
	EventCheckRan        Kind = "CHECK_RAN"
	EventCheckFailed     Kind = "CHECK_FAILED"
	EventNodeApproved    Kind = "NODE_APPROVED"
	EventNodeReplayed    Kind = "NODE_REPLAYED"
	EventWorktreeRemoved Kind = "WORKTREE_REMOVED"
	EventGraphMerged     Kind = "GRAPH_MERGED"
	EventMergeAborted    Kind = "MERGE_ABORTED"
)

// Event is one journal record reduced to the fields the projection needs.
// Unused fields stay zero, which is how a record carries "unchanged". Review is a pointer
// because NODE_EDITED must be able to close a review gate, not only open one.
type Event struct {
	Kind Kind
	Seq  int64
	TS   time.Time
	Node uuid.UUID

	// Node content.
	Intent    string
	Invariant string
	Parents   []uuid.UUID
	// Paths are the files a GRAPH_MERGED record landed on the branch.
	Paths  []string
	Review *bool
	Alias  string
	// Touches is the declared path scope of a node, carried by the record that created it.
	Touches []string
	// ReplaceTouches says the record is restateing the scope, including with an empty list.
	ReplaceTouches bool
	From           uuid.UUID
	Family         uuid.UUID
	Cause          uuid.UUID
	Note           string

	// Sandbox.
	Worktree   string
	BaseCommit string
	Branch     string
	Commit     string
	Amended    bool

	// Invariant run.
	Conflict  bool
	Discarded bool
	Attempt   int
	TimedOut  bool
	Log       string

	// Merge result.
	Tree    string
	Merged  []uuid.UUID
	Partial bool
	Files   int
	// HasSize says the record measured the snapshot size; an older journal measured nothing.
	HasSize bool
	// Steps is how many cherry-picks an assembly session planned to run.
	Steps int
	// IndexBefore is the tree the index held when the session opened.
	IndexBefore string
	Additions   int
	Deletions   int
	// Measured says the record carried a size at all: a journal written before sizes were recorded
	// knows the tree and nothing else, and the CLI must not print zeros as if they were measurements.
	Measured bool
}

// Node is one atomic step of change in the graph.
type Node struct {
	ID        uuid.UUID
	Seq       int64
	Created   time.Time
	Intent    string
	Invariant string
	Review    bool
	// Alias is the optional human handle of a node: unique in its stream, resolved before
	// any hex matching, and never given to another node after the original was removed.
	Alias string

	// Touches are the path patterns this node may change; empty means no scope was declared.
	Touches []string

	Parents  []uuid.UUID
	Children []uuid.UUID

	Status   Status
	Attempts int

	Commit     string
	BaseCommit string
	Branch     string
	Worktree   string
	// StartedAt is when the RUNNING attempt began, which is what wp next reports as elapsed
	// time for a node somebody else may have to take over.
	StartedAt time.Time
	// snapshotFiles is the size of the last measured snapshot delta, kept as a pointer so
	// "never measured" stays distinguishable from "zero files".
	snapshotFiles *int

	Log      string
	TimedOut bool
	Checked  time.Time

	StaleCause uuid.UUID
	StaleNote  string
	ForkedFrom uuid.UUID

	// baseParents remembers which snapshot each parent held when this node last moved its own
	// base - the sandbox was cut, or a replay carried the patch over. It is derived bookkeeping,
	// never a journal fact: a journal records one base commit hash, and only the projection knows
	// what parent snapshots that hash was made of.
	//
	// Those two memories are what separate the two things the lifecycle used to conflate. A STALE
	// node was invalidated because a requirement moved. A node whose parents moved under it was
	// not: it is still green, still proved, and merely sitting on a base that no longer exists in
	// the graph. That is needs_rebase, and it is a fact about the graph, not a status.
	baseParents map[uuid.UUID]string

	// relinked names the nodes whose edges changed after this node fixed its base. A rewire does
	// not move a parent's snapshot, but it does change the shape of the ground the patch sits on:
	// the order of assembly, and which ancestors the change will land next to. The memory is
	// cleared where the base actually moves - a start that cut a new one, a replay that carried
	// the patch over - and nowhere else.
	relinked []uuid.UUID
}

// hasWork reports whether the node holds something a STALE marker could invalidate: a snapshot to
// re-verify, an attempt spent on an invariant, or a sandbox somebody is in. A node that was never
// started holds none of those, so invalidation leaves it alone and its workability keeps being
// derived from its parents - which is what lets a plan stay a plan.
func (n *Node) hasWork() bool {
	if n == nil {
		return false
	}
	return n.Commit != "" || n.Attempts > 0 || n.Status == StatusRunning || n.Status == StatusHealing
}

// Short returns the display handle of the node id.
func (n *Node) Short() string { return Short(n.ID) }

// Workable reports whether an agent can pick a node up now. wp next lists exactly
// these states: ready to start, needs healing, or invalidated by an ancestor.
func Workable(status Status) bool {
	switch status {
	case StatusReady, StatusHealing, StatusStale:
		return true
	default:
		return false
	}
}

// RunningTime is how long the current attempt has been holding a sandbox, or zero for a node
// nobody is working on. It is what makes a wedged worker visible in wp next.
func (n *Node) RunningTime(now time.Time) time.Duration {
	if n == nil || n.Status != StatusRunning || n.StartedAt.IsZero() {
		return 0
	}
	if d := now.Sub(n.StartedAt); d > 0 {
		return d
	}
	return 0
}

// aliasPattern is the shape of a node alias: short, typeable, and safe to print in any
// column of the CLI output.
var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// ValidAlias reports whether a string may name a node in a stream.
func ValidAlias(alias string) bool { return aliasPattern.MatchString(alias) }

// Short renders the eight character handle of an id.
//
// It is taken from the END of a UUIDv7: the first 48 bits are a millisecond
// timestamp, so leading characters are shared by everything created in the same
// window and would collide in a listing. The tail comes from the random part of
// the uuid, so it distinguishes nodes the way an abbreviated git hash does.
// A handle is a label, never an input: ResolveID accepts an alias or a full uuid.
// shortHandleLen is the number of characters Short keeps, and therefore the length of the hex
// argument ResolveID is willing to read back.
const shortHandleLen = 8

func Short(id uuid.UUID) string {
	digits := strings.ReplaceAll(id.String(), "-", "")
	if len(digits) <= 8 {
		return digits
	}
	return digits[len(digits)-8:]
}

// String lets a status be printed with %s and used in comparisons from other packages.
func (s Status) String() string { return string(s) }
