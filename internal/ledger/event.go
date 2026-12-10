// Package ledger stores and replays the append-only journal of a feature stream.
//
// The journal is the only persistent form of the graph: one JSON object per line
// in .waypoint/streams/<feature>.jsonl, written with a single O_APPEND write per
// record. Current state is always a projection of the events, never a copy that
// can drift.
//
// This package knows the wire format and nothing about DAGs, git or verification:
// payload structs below are facts ("the check failed with this output"), while the
// consequences (statuses) are computed by the graph context.
package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"uuid"
)

// Version of the journal wire format. Records with a different version are
// rejected instead of being guessed at.
const Version = 1

// MaxLogBytes caps the invariant output stored inline in a record. The tail is
// what an agent needs for self-healing; the cap keeps a journal readable.
const MaxLogBytes = 32 << 10

// Kind is the stable on-disk name of an event type.
type Kind string

const (
	KindStreamCreated  Kind = "STREAM_CREATED"
	KindStreamBound    Kind = "STREAM_BOUND"
	KindStreamUnbound  Kind = "STREAM_UNBOUND"
	KindStreamArchived Kind = "STREAM_ARCHIVED"
	KindNodeAdded      Kind = "NODE_ADDED"
	KindNodeForked     Kind = "NODE_FORKED"
	KindNodeEdited     Kind = "NODE_EDITED"
	KindNodeStale      Kind = "NODE_STALE"
	KindNodeStarted    Kind = "NODE_STARTED"
	KindNodeCommitted  Kind = "NODE_COMMITTED"
	KindNodeAborted    Kind = "NODE_ABORTED"
	KindNodeRemoved    Kind = "NODE_REMOVED"
	// KindNodeRelinked rewires a node's dependencies in place: the node keeps its snapshot, its
	// history and its attempts, so a plan can be corrected without destroying work.
	KindNodeRelinked Kind = "NODE_RELINKED"
	// KindWorkSaved is the insurance record: work that was about to be destroyed was committed to a
	// temporary ref first, so a removal that went wrong can be answered with a ref instead of an
	// apology. Written before the destruction, never after.
	KindWorkSaved Kind = "WORK_SAVED"
	// KindMergeStarted opens an assembly session: the nodes it will take, in the order it will take
	// them, and the base it starts from. A conflict leaves the session open, and the record is what
	// tells 'wp merge --continue' which step the stream died on.
	KindMergeStarted Kind = "MERGE_STARTED"
	KindMergeAborted Kind = "MERGE_ABORTED"
	// KindNodeDiscarded retires a fork that lost the election: wp pick names the winner, the
	// insurance ref that holds the loser's work, and the children that moved to the winner. The
	// record is the removal - the projection takes the node out of the graph - and the journal
	// keeps the fact that a hypothesis was retired, not merely deleted.
	KindNodeDiscarded Kind = "NODE_DISCARDED"
	KindAttemptsReset Kind = "ATTEMPTS_RESET"
	KindCheckPassed   Kind = "CHECK_PASSED"
	// KindCheckRan is an invariant run that changed nothing: 'wp check' proves the sandbox as it
	// stands, without a snapshot, without a status move and without spending an attempt. The record
	// exists because a run that left no trace would let the graph claim a node was never tested
	// five minutes after it was tested.
	KindCheckRan        Kind = "CHECK_RAN"
	KindCheckFailed     Kind = "CHECK_FAILED"
	KindNodeApproved    Kind = "NODE_APPROVED"
	KindNodeReplayed    Kind = "NODE_REPLAYED"
	KindWorktreeRemoved Kind = "WORKTREE_REMOVED"
	KindGraphMerged     Kind = "GRAPH_MERGED"
)

// Payloads. Field names are part of the wire format.

// StreamCreated opens a feature stream and pins the commit the graph starts from.
type StreamCreated struct {
	Feature    string `json:"feature"`
	BaseCommit string `json:"base_commit,omitempty"`
	// Branch is the branch the stream was planned on: one branch carries one stream, and the
	// binding lives in the journal rather than in a separate pointer file that a clean checkout,
	// a second worktree or an 'rm -rf .waypoint/active' could silently change.
	Branch string `json:"branch,omitempty"`
}

// StreamBound moves the claim on a branch to this stream. It is the only way a branch changes
// hands: the record is appended, so 'which stream owns this branch' is answerable from the journal
// after the fact, and a working copy that loses its files loses no decision.
type StreamBound struct {
	Branch string `json:"branch"`
	// Reason says why the claim moved ('wp stream use', 'wp fsck --fix migration'), because a
	// binding that appears in a journal with no explanation is the same ghost as a flag with no
	// documentation.
	Reason string `json:"reason,omitempty"`
}

// NodeAdded creates a node. Invariant is required by the CLI contract: a node without a
// check cannot be verified and therefore cannot exist. Alias is the optional human handle
// of the node; ids stay UUIDv7 and the alias only names the node on the command line.
type NodeAdded struct {
	Intent    string      `json:"intent"`
	Invariant string      `json:"invariant"`
	Parents   []uuid.UUID `json:"parents,omitempty"`
	Review    bool        `json:"review,omitempty"`
	Alias     string      `json:"alias,omitempty"`
	// Touches is the scope of a node: the path patterns its change may cover. Empty means the node
	// stated no scope, and nothing guards it.
	Touches []string `json:"touches,omitempty"`
}

// NodeForked creates a parallel hypothesis node next to From.
type NodeForked struct {
	From      *uuid.UUID  `json:"from,omitempty"`
	Intent    string      `json:"intent"`
	Invariant string      `json:"invariant"`
	Parents   []uuid.UUID `json:"parents,omitempty"`
	Review    bool        `json:"review,omitempty"`
	// Family is the root of the fork chain: forking a fork keeps the family together, so "how many
	// variants exist for this step" has exactly one answer, and the record carries it instead of
	// leaving every reader to walk the chain.
	Family *uuid.UUID `json:"family,omitempty"`
}

// NodeEdited records changed intent, invariant or the review gate; nil means "unchanged".
// Review is tri-state on purpose: wp edit must be able to close a gate, not only open one.
type NodeEdited struct {
	Intent    *string `json:"intent,omitempty"`
	Invariant *string `json:"invariant,omitempty"`
	Review    *bool   `json:"review,omitempty"`
	// Touches replaces the declared scope of the node when it is present. The scope is the promise
	// about which files an atom may change, so changing it is a decision with consequences - and a
	// journal that never recorded those decisions is a journal that has to be edited by hand.
	Touches []string `json:"touches,omitempty"`
	// ReplaceTouches distinguishes "the scope is now this list" from "the scope is not what this edit
	// is about": an empty list with the flag set means the node declares no scope any more.
	ReplaceTouches bool `json:"replace_touches,omitempty"`
}

// NodeRelinked states the full new parent list of a node. A rewire is a decision about the shape of
// the graph, not about the content of a node, so it carries no intent and spends no attempt.
type NodeRelinked struct {
	Parents []uuid.UUID `json:"parents"`
}

// NodeDiscarded retires a fork that lost: the winner it was superseded by, the ref that holds its
// work, and the children that were relinked onto the winner before the node went away.
type NodeDiscarded struct {
	Winner   *uuid.UUID  `json:"winner,omitempty"`
	Ref      string      `json:"ref,omitempty"`
	Children []uuid.UUID `json:"children,omitempty"`
	Reason   string      `json:"reason,omitempty"`
}

// MergeStarted opens an assembly session: the steps it will take, the nodes in that order, and the
// base commit the session starts from.
type MergeStarted struct {
	Steps int         `json:"steps"`
	Nodes []uuid.UUID `json:"nodes"`
	Base  string      `json:"base"`
	// IndexBefore is the tree the index held when the session opened. It is what lets
	// 'wp merge --abort' restore the working state after the scratch file beside the journal is
	// gone - and a session whose way back lives only in a deletable file is not a way back.
	IndexBefore string `json:"index_before,omitempty"`
}

// WorkSaved names the ref that holds work which was about to be destroyed, and the commit it
// points at. The ref lives under wp/survive/ and is the only wp-written ref outside the node's own
// sandbox branch.
type WorkSaved struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
	Reason string `json:"reason,omitempty"`
}

// NodeStale marks a node invalidated because an ancestor changed.
type NodeStale struct {
	Cause *uuid.UUID `json:"cause,omitempty"`
	Note  string     `json:"note,omitempty"`
}

// NodeAborted releases a node whose worker never came back: the running attempt is
// abandoned, and the node becomes workable again with the attempts it already spent.
// The sandbox directory is a separate fact, recorded as WORKTREE_REMOVED when --clean
// deleted it. Commit names the abandoned snapshot, which stays readable by id.
type NodeAborted struct {
	Reason     string `json:"reason,omitempty"`
	Commit     string `json:"commit,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
	// Discarded is true when the sandbox was cleaned with it: the branch went back to the base
	// the parents produce, so the snapshot named here is abandoned rather than carried over.
	Discarded bool `json:"discarded,omitempty"`
}

// NodeRemoved takes a node out of the graph. Descendants lists what a cascade removed with
// it, leaves first, so a reader of the journal sees one deliberate decision instead of N
// unexplained records.
type NodeRemoved struct {
	Reason      string      `json:"reason,omitempty"`
	Descendants []uuid.UUID `json:"descendants,omitempty"`
}

// AttemptsReset hands the self-healing budget back to a BLOCKED node. From keeps the number
// of attempts the node had spent, so the exhausted budget stays in history.
type AttemptsReset struct {
	From   int    `json:"from"`
	Reason string `json:"reason,omitempty"`
}

// NodeStarted records the worktree and the base commit built from parents.
type NodeStarted struct {
	Worktree   string `json:"worktree"`
	BaseCommit string `json:"base_commit,omitempty"`
	Branch     string `json:"branch,omitempty"`
}

// NodeCommitted records a technical snapshot inside the sandbox.
type NodeCommitted struct {
	Commit  string `json:"commit"`
	Amended bool   `json:"amended,omitempty"`
	Message string `json:"message,omitempty"`
	// Files counts the paths the snapshot changed against its base. It is measured while the
	// snapshot is taken, so a later report can say "this node holds no files of its own" without
	// asking git again for every node in the graph. Journals from before it carry no count, and the
	// absence is reported as unknown rather than as zero.
	Files   int  `json:"files,omitempty"`
	HasSize bool `json:"has_size,omitempty"`
	// BaseCommit names the commit this snapshot stands on. The base memory of a node describes
	// where its snapshot sits, so the record that moves the snapshot is the record allowed to move
	// the base. Without it a replay that conflicted would discharge a rebase it never completed.
	BaseCommit string `json:"base_commit,omitempty"`
}

// CheckPassed stores a green invariant run.
type CheckPassed struct {
	Cmd        string `json:"cmd"`
	DurationMS int64  `json:"duration_ms"`
}

// CheckFailed stores a red run together with the tail of its output, so an agent
// can read the failure without the sandbox still existing.
type CheckFailed struct {
	Cmd        string `json:"cmd"`
	Attempt    int    `json:"attempt"`
	ExitCode   int    `json:"exit_code,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Log        string `json:"log,omitempty"`
}

// CheckRan stores a proof that changed nothing. It names the snapshot the run spoke about, so a
// later reader can tell "checked the current sandbox" from "checked a state that has moved since".
type CheckRan struct {
	Cmd        string `json:"cmd"`
	Passed     bool   `json:"passed"`
	ExitCode   int    `json:"exit_code,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Log        string `json:"log,omitempty"`
}

// NodeApproved records the human confirming a REVIEW node.
type NodeApproved struct {
	Commit string `json:"commit,omitempty"`
}

// NodeReplayed records re-applying a node patch over updated parents. Conflict is
// true when the cherry-pick itself failed and a human or agent must intervene.
// Attempt is the healing budget the moved snapshot keeps: 0 for invalidated work, which
// starts a new version, and the attempts already spent when a proven node only changed base.
type NodeReplayed struct {
	Commit     string `json:"commit,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
	Worktree   string `json:"worktree,omitempty"`
	Conflict   bool   `json:"conflict,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	Log        string `json:"log,omitempty"`
}

// WorktreeRemoved records the deletion of a sandbox directory.
type WorktreeRemoved struct {
	Worktree string `json:"worktree"`
}

// GraphMerged records that node snapshots were applied to the developer branch.
// Partial is true for an assembly done with wp merge --partial: the stream keeps working,
// because other nodes are not verified yet.
type GraphMerged struct {
	Branch  string      `json:"branch"`
	Tree    string      `json:"tree,omitempty"`
	Nodes   []uuid.UUID `json:"nodes,omitempty"`
	Partial bool        `json:"partial,omitempty"`
	// The size of what the assembly put on the branch, measured the same way 'wp merge --stat'
	// reports it. Without these three numbers the archived journal says only THAT a change landed:
	// reading what landed meant going back into git and reconstructing which tree belonged to which
	// merge. With them, the journal of a merged stream is the changelog.
	// Paths lists the files the assembly wrote, so a later reader can ask whether exactly those
	// paths still match the branch. Without it, "committed" could only mean "the whole tree is
	// identical", and a developer who committed the landed work together with their own change would
	// be told the branch had moved on.
	Paths     []string `json:"paths,omitempty"`
	Files     int      `json:"files,omitempty"`
	Additions int      `json:"additions,omitempty"`
	Deletions int      `json:"deletions,omitempty"`
}

// Event is one journal record.
type Event struct {
	Seq  int64
	TS   time.Time
	Kind Kind
	Node uuid.UUID
	Data any
	// Writer names the wp build that appended the record, "" when the journal predates the field.
	Writer string
}

// Is reports whether the event has the given kind.
func (e Event) Is(k Kind) bool { return e.Kind == k }

// Short returns the eight character display form of the node id.
func (e Event) Short() string { return Short(e.Node) }

// Short renders the eight character display handle of an id: the tail of the
// random part. The head of a UUIDv7 is a timestamp and is shared by everything
// created in the same window, so it cannot identify a node in a listing.
func Short(id uuid.UUID) string {
	digits := strings.ReplaceAll(id.String(), "-", "")
	if len(digits) <= 8 {
		return digits
	}
	return digits[len(digits)-8:]
}

// Nil reports whether the record has no node (stream level event).
func (e Event) HasNode() bool { return e.Node != uuid.Nil() }

// BuildVersion is the release that wrote a record. The CLI sets it once at startup from its own
// version constant, because this package must not import the command it stores for. "unknown" is a
// real value, not a placeholder: a build that never set it must not blame a version it does not know.
var BuildVersion = "unknown"

// envelope is the JSONL shape of an Event.
//
// WP is an additive key: the journal version stayed at 1, because a record that carries one more
// optional field is still readable by every build that ever parsed it. Bumping the version for an
// addition would have made older binaries refuse journals they can read perfectly well, which is the
// opposite of what a version is for.
type envelope struct {
	V    int             `json:"v"`
	Seq  int64           `json:"seq"`
	TS   time.Time       `json:"ts"`
	WP   string          `json:"wp,omitempty"`
	Kind Kind            `json:"type"`
	Node string          `json:"node,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// MarshalJSON renders the record, validating that the payload matches the kind.
func (e Event) MarshalJSON() ([]byte, error) {
	if _, ok := registry[e.Kind]; !ok {
		return nil, fmt.Errorf("ledger: unknown event kind %q", e.Kind)
	}
	if err := checkPayload(e.Kind, e.Data); err != nil {
		return nil, err
	}
	writer := e.Writer
	if writer == "" {
		writer = BuildVersion
	}
	env := envelope{V: Version, Seq: e.Seq, TS: e.TS, WP: writer, Kind: e.Kind}
	if e.Node != uuid.Nil() {
		env.Node = e.Node.String()
	}
	if e.Data != nil {
		raw, err := json.Marshal(e.Data)
		if err != nil {
			return nil, fmt.Errorf("ledger: marshal %s payload: %w", e.Kind, err)
		}
		if string(raw) != "null" {
			env.Data = raw
		}
	}
	return json.Marshal(env)
}

// UnmarshalJSON reads the record, resolving the payload through the registry.
func (e *Event) UnmarshalJSON(raw []byte) error {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("ledger: malformed record: %w", err)
	}
	if env.V != Version {
		return fmt.Errorf("ledger: unsupported journal version %d (this build writes %d)", env.V, Version)
	}
	makePayload, ok := registry[env.Kind]
	if !ok {
		return fmt.Errorf("ledger: unknown event kind %q", env.Kind)
	}
	e.Seq = env.Seq
	e.TS = env.TS.UTC()
	// A record written before this field existed says nothing about its author. That is reported as
	// unknown, never guessed at from the file's mtime or the version of the reader.
	e.Writer = env.WP
	e.Kind = env.Kind
	e.Node = uuid.Nil()
	if env.Node != "" {
		id, err := uuid.Parse(env.Node)
		if err != nil {
			return fmt.Errorf("ledger: malformed node id %q: %w", env.Node, err)
		}
		e.Node = id
	}
	payload := makePayload()
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, payload); err != nil {
			return fmt.Errorf("ledger: malformed %s payload: %w", env.Kind, err)
		}
	}
	e.Data = payload
	return nil
}

// checkPayload guarantees a written record cannot carry a mismatched payload.
func checkPayload(kind Kind, data any) error {
	_, err := payloadFor(kind, data)
	return err
}

// payloadFor validates a payload against its kind and returns its pointer form, so
// records held in memory and records read back from disk have one shape. Callers may
// pass structs by value, which reads better at the call site.
// kindOrder is the registry of every record kind, in the order a journal meets them: the stream
// opens, nodes enter, work runs, the graph closes. It is the single source the docs, the fsck
// validation and the coverage test read - a kind outside this list is a kind the store does not
// know, and a kind inside it that the docs or the projection miss fails the registry test.
var kindOrder = []Kind{
	KindStreamCreated,
	KindStreamBound,
	KindStreamUnbound,
	KindStreamArchived,
	KindNodeAdded,
	KindNodeForked,
	KindNodeEdited,
	KindNodeStale,
	KindNodeStarted,
	KindNodeCommitted,
	KindNodeAborted,
	KindNodeRemoved,
	KindNodeRelinked,
	KindWorkSaved,
	KindMergeStarted,
	KindMergeAborted,
	KindNodeDiscarded,
	KindAttemptsReset,
	KindCheckPassed,
	KindCheckRan,
	KindCheckFailed,
	KindNodeApproved,
	KindNodeReplayed,
	KindWorktreeRemoved,
	KindGraphMerged,
}

// AllKinds is the registry in order: the kinds a journal may hold, and the only kinds the audit
// and the projection accept.
func AllKinds() []Kind {
	out := make([]Kind, len(kindOrder))
	copy(out, kindOrder)
	return out
}

func payloadFor(kind Kind, data any) (any, error) {
	if data == nil {
		return nil, fmt.Errorf("ledger: %s requires a payload", kind)
	}
	want, ok := payloadTypes[kind]
	if !ok {
		return nil, fmt.Errorf("ledger: unknown event kind %q", kind)
	}
	got := reflect.TypeOf(data)
	if got.Kind() == reflect.Pointer {
		if got != want {
			return nil, fmt.Errorf("ledger: %s expects payload %s, got %s", kind, want, got)
		}
		return data, nil
	}
	if reflect.PointerTo(got) != want {
		return nil, fmt.Errorf("ledger: %s expects payload %s, got %s", kind, want, got)
	}
	value := reflect.New(got)
	value.Elem().Set(reflect.ValueOf(data))
	return value.Interface(), nil
}

// payloadTypes maps a kind to the Go type of its payload, derived from the
// registry so the two cannot drift apart.
var payloadTypes = func() map[Kind]reflect.Type {
	out := make(map[Kind]reflect.Type, len(registry))
	for kind, makePayload := range registry {
		out[kind] = reflect.TypeOf(makePayload())
	}
	return out
}()

// registry decodes JSONL back into typed payloads.
var registry = map[Kind]func() any{
	KindStreamCreated:   func() any { return &StreamCreated{} },
	KindStreamBound:     func() any { return &StreamBound{} },
	KindStreamUnbound:   func() any { return &StreamUnbound{} },
	KindStreamArchived:  func() any { return &StreamArchived{} },
	KindNodeAdded:       func() any { return &NodeAdded{} },
	KindNodeForked:      func() any { return &NodeForked{} },
	KindNodeEdited:      func() any { return &NodeEdited{} },
	KindNodeStale:       func() any { return &NodeStale{} },
	KindNodeStarted:     func() any { return &NodeStarted{} },
	KindNodeCommitted:   func() any { return &NodeCommitted{} },
	KindNodeAborted:     func() any { return &NodeAborted{} },
	KindNodeRemoved:     func() any { return &NodeRemoved{} },
	KindNodeRelinked:    func() any { return &NodeRelinked{} },
	KindWorkSaved:       func() any { return &WorkSaved{} },
	KindMergeStarted:    func() any { return &MergeStarted{} },
	KindMergeAborted:    func() any { return &MergeAborted{} },
	KindNodeDiscarded:   func() any { return &NodeDiscarded{} },
	KindAttemptsReset:   func() any { return &AttemptsReset{} },
	KindCheckPassed:     func() any { return &CheckPassed{} },
	KindCheckRan:        func() any { return &CheckRan{} },
	KindCheckFailed:     func() any { return &CheckFailed{} },
	KindNodeApproved:    func() any { return &NodeApproved{} },
	KindNodeReplayed:    func() any { return &NodeReplayed{} },
	KindWorktreeRemoved: func() any { return &WorktreeRemoved{} },
	KindGraphMerged:     func() any { return &GraphMerged{} },
}

// Kinds lists every known kind, sorted, for validation and tests.
func Kinds() []Kind {
	out := make([]Kind, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// CapLog keeps the tail of captured command output within MaxLogBytes, cutting on
// a UTF-8 boundary and stating how much was dropped.
func CapLog(s string) string {
	if len(s) <= MaxLogBytes {
		return s
	}
	dropped := len(s) - MaxLogBytes
	tail := s[dropped:]
	for len(tail) > 0 && !utf8Start(tail[0]) {
		tail = tail[1:]
	}
	return fmt.Sprintf("[output truncated: %d of %d bytes omitted from the start]\n%s",
		dropped, len(s), strings.ToValidUTF8(tail, ""))
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 } // StreamUnbound takes a branch's claim back: the stream still exists and still holds its work, it
// simply no longer answers for that branch. Writing the release instead of clearing a file is what
// keeps "who owns this branch" a fact with a history.
type StreamUnbound struct {
	Branch string `json:"branch"`
	Reason string `json:"reason,omitempty"`
}

// StreamArchived is the last record a stream ever writes: it says why the plan was put away without
// being merged, and how much of it was still open at that moment. A stream that was merged has this
// record's answer in GRAPH_MERGED instead, so the archive of a finished stream needs no new claim.
type StreamArchived struct {
	Reason  string `json:"reason,omitempty"`
	Nodes   int    `json:"nodes,omitempty"`
	Open    int    `json:"open,omitempty"`
	Applied int    `json:"applied,omitempty"`
}

// MergeAborted closes an assembly session without landing it: the index was taken back, the
// sandboxes and the wp/merge ref are gone, and the graph is where it was before the merge started.
// Without this record a journal could only say that a session opened, and 'which merge is still
// unfinished' would be a question about a scratch file instead of a fact in the history.
type MergeAborted struct {
	Phase  string `json:"phase,omitempty"`
	Reason string `json:"reason,omitempty"`
}
