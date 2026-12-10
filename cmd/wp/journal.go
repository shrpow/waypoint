package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// This file is the wiring of the composite root: the .waypoint layout, stream
// selection, and the adapter that turns journal records into graph records.
// Internal packages never import each other, so the translation lives here.

// dirName is the folder wp owns inside a repository.
const dirName = ".waypoint"

// layout is the on-disk shape of a stream store (SPEC.md section 3).
type layout struct{ root string }

func (l layout) base() string      { return filepath.Join(l.root, dirName) }
func (l layout) agents() string    { return filepath.Join(l.base(), "AGENTS.md") }
func (l layout) streams() string   { return filepath.Join(l.base(), "streams") }
func (l layout) archives() string  { return filepath.Join(l.base(), "archive") }
func (l layout) worktrees() string { return filepath.Join(l.base(), "worktrees") }
func (l layout) gitignore() string { return filepath.Join(l.root, ".gitignore") }

func (l layout) stream(feature string) string {
	return filepath.Join(l.streams(), feature+".jsonl")
}

func (l layout) archived(feature string) string {
	return filepath.Join(l.archives(), feature+".jsonl")
}

func (l layout) worktree(feature string, id uuid.UUID) string {
	return filepath.Join(l.worktrees(), feature, ledger.Short(id))
}

// branchToStream maps a git branch to a stream file name: feat/auth-refactor
// becomes feat-auth-refactor.
func branchToStream(branch string) string {
	return strings.ReplaceAll(branch, "/", "-")
}

var featurePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)

// validFeature rejects names that could escape .waypoint/streams or that are
// unreadable in output.
func validFeature(name string) *wpError {
	if name == "" {
		return errf(CodeBadArgs, "no feature name given")
	}
	if !featurePattern.MatchString(name) {
		return errf(CodeBadArgs, "invalid feature name %q", name).
			withHint("use letters, digits, dot, dash and underscore, starting with a letter or digit")
	}
	return nil
}

// streamState is one loaded feature stream: its journal and its projection.
type streamState struct {
	feature string
	path    string
	exists  bool
	// archived is true when the active journal is gone and the projection came from
	// .waypoint/archive: the stream finished, and reading it must still work.
	archived bool
	ledger   *ledger.Ledger
	graph    *graph.Graph
	// states caches the single classification of the graph for this read; the counters let a test
	// prove that one report walks the graph once.
	states     []nodeState
	stateWalks int
	stateReuse int
}

// repo locates the git repository of the current directory.
func (a *app) repo() (*workspace.Workspace, error) {
	if a.ws != nil {
		return a.ws, nil
	}
	ws, err := workspace.Discover(workspace.CLIGit{}, a.cwd)
	if err != nil {
		if errors.Is(err, workspace.ErrNotRepo) {
			return nil, errf(CodeNoRepo, "not inside a git repository").
				withHint("run 'git init' first: wp builds node sandboxes with git worktree").
				withCause(err)
		}
		return nil, errf(CodeGit, "%v", err)
	}
	a.ws = ws
	a.root = ws.Root()
	// Reads must work from inside a sandbox, and a sandbox carries no .waypoint of its own, so the
	// store of the repository the sandbox was cut from is what the layout resolves against. The
	// sandbox guard looks at the discovered root (ws.Root()), never at this one.
	a.root = journalRoot(a.root)
	return ws, nil
}

// StreamRule is the whole answer to "which stream is this", stated once so that no message, test or
// document can disagree with it: a name given on the command line for this invocation, else the
// stream selected in .waypoint/active for this branch, else the branch name itself.
const StreamRule = "the active stream is --stream for one command, else the stream whose journal " +
	"claims the current branch, else the current branch name"

// resolveStream picks the active feature, in one order, for every command: --stream/-s for this
// invocation, then the stream selected in this working copy, then the current branch name mapped
// to a stream file. The source of the answer is recorded, because "which stream am I in" is a
// question an agent asks before it believes anything else. Every message that refuses or explains a
// choice quotes StreamRule rather than restating it in new words.
func (a *app) resolveStream() (string, error) {
	ws, err := a.repo()
	if err != nil {
		return "", err
	}
	if a.stream != "" {
		name := branchToStream(a.stream)
		if err := validFeature(name); err != nil {
			return "", err
		}
		a.streamSource = "flag"
		return name, nil
	}
	branch, err := ws.CurrentBranch()
	if feature, why := a.branchClaim(branch, err); feature != "" {
		a.streamSource = "claim"
		if why != "" {
			a.streamNote = why
		}
		return feature, nil
	} else if why != "" {
		a.streamNote = why
	}
	switch {
	case errors.Is(err, workspace.ErrUnborn):
		return "", errf(CodeNoBranch, "the repository has no commits yet").
			withHint("%s; commit something, or pass --stream <feature>", StreamRule)
	case errors.Is(err, workspace.ErrDetached):
		return "", errf(CodeNoBranch, "HEAD is detached, so no branch name maps to a stream").
			withHint("%s; pass --stream <feature> or check out a branch", StreamRule)
	case err != nil:
		return "", errf(CodeGit, "%v", err)
	}
	// A node branch carries its own stream: wp/<feature>/<handle> is the branch of one node of
	// <feature>. Reading the graph from inside a sandbox must answer about that stream, because the
	// alternative is a stream named after a temporary branch - which is how a stray 'wp' run once
	// left a journal inside a worktree and took its lock file into a snapshot.
	if feature, ok := nodeBranchStream(branch); ok {
		a.streamSource = "sandbox"
		return feature, nil
	}
	name := branchToStream(branch)
	if err := validFeature(name); err != nil {
		return "", err.withHint("branch %q does not map to a usable stream name; pass --stream <feature> or run 'wp stream claim <feature>'", branch)
	}
	a.streamSource = "branch"
	return name, nil
}

// nodeBranchStream reads the feature back out of a node branch name. The third segment is the node
// handle, so a branch of that shape belongs to wp and to nothing else; a bare 'wp/x' is not a node
// branch and stays a developer name.
func nodeBranchStream(branch string) (string, bool) {
	if !strings.HasPrefix(branch, workspace.BranchPrefix) {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(branch, workspace.BranchPrefix), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	if validFeature(parts[0]) != nil {
		return "", false
	}
	return parts[0], true
}

// claimRow is what a journal says about the branch it owns. Only these three fields are read: the
// resolution must not depend on the graph projecting cleanly, or a damaged journal would take the
// whole repository's stream selection down with it. 'wp fsck' is where damage gets reported.
type claimRow struct {
	Type string `json:"type"`
	Seq  int64  `json:"seq"`
	// TS is the only ordering that means anything between two journals: seq counts records inside
	// one file, so a stream created an hour later can easily hold a smaller number than one it is
	// supposed to have displaced.
	TS   string `json:"ts"`
	Data struct {
		Branch string `json:"branch"`
	} `json:"data"`
}

// claim is one stream's answer to "which branch do you work on", with the moment it said so.
type claim struct {
	feature string
	ts      time.Time
	seq     int64
}

// newer reports whether this claim was written after that one. Records made in the same millisecond
// are ordered by the file's own sequence, and a tie that remains is decided by name, so the answer
// is stable between runs instead of depending on a directory walk.
func (c claim) newer(than claim) bool {
	if !c.ts.Equal(than.ts) {
		return c.ts.After(than.ts)
	}
	if c.seq != than.seq {
		return c.seq > than.seq
	}
	return c.feature < than.feature
}

// branchClaim answers "which stream works on this branch" from the journals alone. Each stream
// carries its claim as a record - STREAM_CREATED for a stream planned on a branch, STREAM_BOUND for
// a claim that moved - and the newest claim wins, so the answer survives a fresh clone, a second
// worktree, and a deleted .waypoint directory alike.
//
// A second stream claiming the same branch is reported rather than guessed at: it is a decision
// somebody has to make, and the note names the command that makes it.
func (a *app) branchClaim(branch string, branchErr error) (string, string) {
	if branch == "" || branchErr != nil {
		return "", ""
	}
	files, err := listStreamFiles(a.layout().streams())
	if err != nil {
		return "", ""
	}
	var claims []claim
	for _, path := range files {
		feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		bound, at, seq := journalClaim(path)
		if bound == branch {
			claims = append(claims, claim{feature, at, seq})
		}
	}
	if len(claims) == 0 {
		return "", ""
	}
	sort.SliceStable(claims, func(i, j int) bool { return claims[i].newer(claims[j]) })
	note := ""
	if len(claims) > 1 {
		rest := make([]string, 0, len(claims)-1)
		for _, c := range claims[1:] {
			rest = append(rest, c.feature)
		}
		note = fmt.Sprintf("%s also claims this branch; 'wp stream claim %s' moves the claim",
			strings.Join(rest, ", "), claims[0].feature)
	}
	return claims[0].feature, note
}

// releaseClaim takes the branch back from every stream that claims it, by writing the opposite
// record into each one's own journal - a claim is only ever moved by a record, not a delete that
// leaves nobody explaining it. Only the newest claim is the answer, but giving the branch back has
// to clear them all: the streams that claimed it earlier are still written down as claimants, and
// the next 'wp stream claim' would otherwise find one of them again instead of falling back to the
// branch name.
func (a *app) releaseClaim(l layout, branch string) (int, error) {
	if branch == "" {
		return 0, nil
	}
	files, err := listStreamFiles(l.streams())
	if err != nil {
		return 0, nil
	}
	released := 0
	for _, path := range files {
		feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		bound, _, _ := journalClaim(path)
		if bound != branch {
			continue
		}
		s, err := a.openStream(feature)
		if err != nil {
			return released, err
		}
		if _, err := s.ledger.Record(ledger.KindStreamUnbound, uuid.Nil(),
			ledger.StreamUnbound{Branch: branch, Reason: "wp stream claim"}); err != nil {
			return released, errf(CodeIO, "cannot release the claim on %s: %v", branch, err)
		}
		released++
	}
	return released, nil
}

// openAssembly reports whether a stream has work landed halfway: a partial assembly staged on the
// branch, or a merge session that stopped on a conflict. Both mean content is in the index under a
// stream the next command may stop answering for.
func (a *app) openAssembly(feature string) (bool, string) {
	s, err := a.openStream(feature)
	if err != nil || !s.exists {
		return false, ""
	}
	// Only work that is still lying in the index blocks the branch. A committed assembly lives in
	// the branch's history, and a branch that has moved on since is nobody's pending loss - reading
	// the merge record instead of the repository made 'wp stream new' refuse forever after a partial
	// merge the developer had already committed, which is the opposite of the workflow the partial
	// assembly exists to support.
	if view := appliedView(a, s); view["state"] == "staged" {
		return true, "partially merged with the change still staged"
	}
	if sess, err := readSessionFile(a.layout(), feature); err == nil && sess != nil {
		return true, "in a merge session"
	}
	return false, ""
}

// claimHolder reports the stream that claims a branch besides the one named.
func (a *app) claimHolder(l layout, branch, except string) (string, bool) {
	holder, _ := a.claimFor(l, branch)
	if holder == "" || holder == except {
		return "", false
	}
	return holder, true
}

// claimFor is branchClaim with the file list read again, for the commands that write claims and so
// need the answer before they write.
func (a *app) claimFor(l layout, branch string) (string, time.Time) {
	files, err := listStreamFiles(l.streams())
	if err != nil {
		return "", time.Time{}
	}
	var best claim
	found := false
	for _, path := range files {
		feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		bound, at, seq := journalClaim(path)
		if bound != branch {
			continue
		}
		row := claim{feature, at, seq}
		if !found || row.newer(best) {
			best, found = row, true
		}
	}
	if !found {
		return "", time.Time{}
	}
	return best.feature, best.ts
}

// journalClaim reads the branch a stream file claims, and the sequence number of the record that
// claimed it. An unbound stream - planned before bindings existed - answers "", which is what
// 'wp fsck' migrates.
func journalClaim(path string) (string, time.Time, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, 0
	}
	defer f.Close()
	branch := ""
	var at time.Time
	var seq int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		// The three claim records are the whole question. A node record cannot move a branch, so the
		// scan stops at the type rather than parsing a journal it does not need.
		if len(line) == 0 || (!bytes.Contains(line, []byte("STREAM_CREATED")) &&
			!bytes.Contains(line, []byte("STREAM_BOUND")) &&
			!bytes.Contains(line, []byte("STREAM_UNBOUND"))) {
			continue
		}
		var row claimRow
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		stamp, perr := time.Parse(time.RFC3339, row.TS)
		if perr != nil {
			// A record whose moment cannot be read cannot be ordered against another stream's, and
			// an unordered claim would make the answer depend on the order files were listed in.
			// Say so: fsck is where a broken journal gets fixed.
			continue
		}
		if row.Type == string(ledger.KindStreamUnbound) {
			if row.Data.Branch == branch {
				branch, at, seq = "", stamp, row.Seq
			}
			continue
		}
		if row.Data.Branch == "" {
			continue
		}
		branch, at, seq = row.Data.Branch, stamp, row.Seq
	}
	return branch, at, seq
}

// layout describes wp's files for the resolved repository root. Call it only after a.repo: a zero
// layout points at the current working directory, which is where the tests run, not the project.
func (a *app) layout() layout { return layout{root: a.root} }

// streamLabel says where the active stream came from, in the header of every command that reads
// one. An agent that sees "wp add went to main" needs the reason in the same line it reads the
// counts in, not in a manual it has to trust - and a selection it did not make here must be
// visibly ignored rather than silently applied.
func (a *app) streamLabel(feature string) string {
	switch a.streamSource {
	case "flag":
		return " (--stream " + branchToStream(a.stream) + ")"
	case "claim":
		return " (the branch this stream claims)"
	case "sandbox":
		// Say so out loud: a reader who is standing in a sandbox must be able to tell which stream
		// the answers describe, and that it was the branch that chose it.
		return " (the stream of this sandbox branch)"
	}
	note := ""
	if branch := a.branchName(); branch != "" && branch != feature {
		note = " (branch " + branch + ")"
	}
	if a.streamNote != "" {
		note += " (" + a.streamNote + ")"
	}
	return note
}

// branchName returns the current branch for output, or "" when it is unavailable.
func (a *app) branchName() string {
	if a.ws == nil {
		return ""
	}
	branch, err := a.ws.CurrentBranch()
	if err != nil {
		return ""
	}
	return branch
}

// openStream loads a journal and projects the graph. A stream that does not exist
// yet yields an empty graph with exists set to false, which is what wp status
// reports and what wp add turns into a new stream.
//
// Reading a stream that is not there must leave no trace. A checkout of a fresh branch is not an
// edit, and a journal appearing under .waypoint/streams because someone ran 'wp status' is junk
// the user cannot account for and has no way to delete. So the absent case is settled by a stat:
// the ledger is handed over unloaded, and nothing reads or locks the file. Recording through it,
// which is what ensureStream and 'wp stream new' do, is what creates it.
func (a *app) openStream(feature string) (*streamState, error) {
	l := layout{root: a.root}
	path := l.stream(feature)
	archived := false
	lg := ledger.New(feature, path, ledger.NewJSONL(path))
	ok, err := lg.Exists()
	if err != nil {
		return nil, errf(CodeIO, "cannot read stream journal: %v", err)
	}
	if !ok {
		// A merged stream lives on as its archive, and reading it must still work.
		if candidate := l.archived(feature); fileExists(candidate) {
			path, archived, ok = candidate, true, true
			lg = ledger.New(feature, path, ledger.NewJSONL(path))
		}
	}
	if !ok {
		g, err := project(feature, nil)
		if err != nil {
			return nil, errf(CodeJournal, "cannot project stream %q: %v", feature, err)
		}
		return &streamState{feature: feature, path: path, exists: false, ledger: lg, graph: g}, nil
	}
	records, err := lg.ReplayAll()
	if err != nil {
		if ledger.IsCorrupt(err) {
			return nil, errf(CodeJournal, "%v", err).
				withHint("the journal is append-only: repair it by hand, never edit it through wp")
		}
		return nil, errf(CodeIO, "%v", err)
	}
	g, err := project(feature, records)
	if err != nil {
		if errors.Is(err, graph.ErrCycle) {
			return nil, errf(CodeCycle, "%v", err)
		}
		if errors.Is(err, graph.ErrApprovalWithoutGate) {
			return nil, errf(CodeJournal, "%v", err).withHint(
				"a review gate closes only through 'wp approve'; this journal was written by " +
					"something else, so repair it by hand and never through wp")
		}
		return nil, errf(CodeJournal, "cannot project stream %q: %v", feature, err)
	}
	return &streamState{feature: feature, path: path, exists: ok, archived: archived,
		ledger: lg, graph: g}, nil
}

// openStreamRow is one stream of this repository that is still unfinished, as reported when the
// selected stream has no journal of its own: the feature, how much graph it holds, where it
// stands and what holds it up.
type openStreamRow struct {
	Feature string `json:"feature"`
	Nodes   int    `json:"nodes"`
	State   string `json:"state"`
	Waiting string `json:"waiting,omitempty"`
}

// openStreamsWhenMissing answers the question a fresh branch really raises. 'wp status' reports an
// empty stream, and the reader cannot tell a plan that was never started here from a plan that
// went missing, so the open plans of the repository are named instead. It returns an empty slice
// when the selected stream exists, which lets a caller put the value straight into its document.
//
// Nothing here writes: a listing that created a journal would leave behind the junk this exists to
// avoid. An archived journal is a finished stream and not an answer to "where is my graph", and a
// journal that will not project is named rather than dropped - an omission from a warning is how a
// stream goes missing a second time.
//
// A node sandbox is exempt: its branch is wp/<stream>/<handle>, a name that has no journal by
// design, so the reader is standing in the middle of the work rather than looking for it.
func (a *app) openStreamsWhenMissing(s *streamState) []openStreamRow {
	rows := make([]openStreamRow, 0)
	if s == nil || s.exists || s.feature == "" || a.inNodeSandbox() {
		return rows
	}
	files, err := listStreamFiles(a.layout().streams())
	if err != nil {
		return rows
	}
	for _, path := range files {
		feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if feature == s.feature {
			continue
		}
		g, perr := a.projectFile(feature)
		if perr != nil {
			rows = append(rows, openStreamRow{Feature: feature, State: "unreadable journal"})
			continue
		}
		if g.Merged() {
			continue
		}
		state := g.Summary()
		if state == "" {
			state = "no nodes yet"
		}
		rows = append(rows, openStreamRow{
			Feature: feature,
			Nodes:   g.Len(),
			State:   state,
			Waiting: openStreamWaiting(&streamState{feature: feature, path: path, exists: true, graph: g}),
		})
	}
	return rows
}

// inNodeSandbox recognises the working copy of a node, by either of the two facts sandbox.go
// accepts: a repository root under .waypoint/worktrees, or a HEAD on a temporary node branch.
func (a *app) inNodeSandbox() bool {
	if a.ws != nil && insideWorktrees(a.ws.Root()) {
		return true
	}
	return strings.HasPrefix(a.branchName(), workspace.BranchPrefix)
}

// openStreamWaiting words, in the couple of lines a warning can spare, what a stream is waiting
// for and where to pick it up. Blocked nodes are named with their reason, because "main has 4
// nodes" is not an answer to "why is nothing happening there"; workable nodes are counted rather
// than listed, since they are what 'wp next -s <feature>' is for.
func openStreamWaiting(s *streamState) string {
	var parts []string
	if work := s.graph.Workable(); len(work) > 0 {
		parts = append(parts, fmt.Sprintf("%d workable ('wp next -s %s')", len(work), s.feature))
	}
	unfinished := unfinishedNodes(s)
	var blocked []string
	for _, n := range unfinished {
		if graph.Workable(graph.Status(n.Status)) {
			continue
		}
		blocked = append(blocked, fmt.Sprintf("%s %s: %s", n.Handle, strings.ToLower(n.Status), n.Reason))
	}
	if len(blocked) > 2 {
		extra := len(blocked) - 2
		blocked = append(blocked[:2], fmt.Sprintf("(%d more)", extra))
	}
	if len(blocked) > 0 {
		parts = append(parts, "blocked: "+strings.Join(blocked, ", "))
	}
	if len(parts) == 0 {
		return lastReason(s)
	}
	return strings.Join(parts, "; ")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// openActiveStream resolves the feature from flags or the branch, then opens it.
func (a *app) openActiveStream() (*streamState, error) {
	feature, err := a.resolveStream()
	if err != nil {
		return nil, err
	}
	if _, err := a.repo(); err != nil {
		return nil, err
	}
	return a.openStream(feature)
}

// ensureStream opens the active stream, creating it with the current HEAD as base
// commit when the journal file is missing.
func (a *app) ensureStream() (*streamState, error) {
	s, err := a.openActiveStream()
	if err != nil {
		return nil, err
	}
	if s.exists {
		return s, nil
	}
	base, err := a.ws.HeadCommit()
	if err != nil {
		// An unborn branch still gets a stream: nodes can be planned before the first
		// commit, and wp start will require a commit later.
		base = ""
		fmt.Fprintf(a.stderr, "warning: the repository has no commits yet, the stream base will be set when wp start needs it\n")
	}
	if _, err := s.ledger.Record(ledger.KindStreamCreated, uuid.Nil(),
		ledger.StreamCreated{Feature: s.feature, BaseCommit: base, Branch: a.branchName()}); err != nil {
		return nil, errf(CodeIO, "cannot open stream %q: %v", s.feature, err)
	}
	s.exists = true
	return a.openStream(s.feature)
}

// project adapts journal records to the graph projection input.
func project(feature string, records []ledger.Event) (*graph.Graph, error) {
	events := make([]graph.Event, 0, len(records))
	for _, rec := range records {
		ev, err := toGraphEvent(rec)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return graph.Build(feature, events)
}

func toGraphEvent(rec ledger.Event) (graph.Event, error) {
	ev := graph.Event{
		Kind: graph.Kind(rec.Kind),
		Seq:  rec.Seq,
		TS:   rec.TS,
		Node: rec.Node,
	}
	switch d := rec.Data.(type) {
	case *ledger.StreamUnbound:
		ev.Branch, ev.Note = d.Branch, d.Reason
	case *ledger.StreamArchived:
		ev.Note = d.Reason
	case *ledger.StreamBound:
		ev.Branch, ev.Note = d.Branch, d.Reason
	case *ledger.StreamCreated:
		ev.BaseCommit, ev.Branch = d.BaseCommit, d.Branch
	case *ledger.NodeAdded:
		ev.Intent, ev.Invariant, ev.Parents, ev.Review, ev.Alias = d.Intent, d.Invariant, d.Parents, boolPtr(d.Review), d.Alias
		ev.Touches = d.Touches
	case *ledger.NodeForked:
		ev.Intent, ev.Invariant, ev.Parents, ev.Review = d.Intent, d.Invariant, d.Parents, boolPtr(d.Review)
		ev.From = derefID(d.From)
		ev.Family = derefID(d.Family)
	case *ledger.NodeEdited:
		ev.Touches, ev.ReplaceTouches = d.Touches, d.ReplaceTouches
		ev.Intent, ev.Invariant, ev.Review = derefString(d.Intent), derefString(d.Invariant), d.Review
	case *ledger.NodeRelinked:
		ev.Parents = slices.Clone(d.Parents)
	case *ledger.NodeDiscarded:
		// The record is the removal; the projection keeps no state for a node that left.
		_ = d
	case *ledger.MergeAborted:
		ev.Note = d.Reason
	case *ledger.MergeStarted:
		// The plan of the session travels into the graph: nodes, base and step count are what
		// 'wp merge --continue' needs when the scratch file beside the journal is gone.
		ev.Merged, ev.BaseCommit, ev.Steps = d.Nodes, d.Base, d.Steps
		ev.IndexBefore = d.IndexBefore
	case *ledger.WorkSaved:
		// Audit-only: the ref and the commit live in the record, and the projection keeps none.
		_ = d
	case *ledger.NodeAborted:
		ev.Note, ev.Commit, ev.BaseCommit, ev.Discarded = d.Reason, d.Commit, d.BaseCommit, d.Discarded
	case *ledger.NodeRemoved:
		ev.Note = d.Reason
	case *ledger.AttemptsReset:
		ev.Note, ev.Attempt = d.Reason, d.From
	case *ledger.NodeStale:
		ev.Cause, ev.Note = derefID(d.Cause), d.Note
	case *ledger.NodeStarted:
		ev.Worktree, ev.BaseCommit, ev.Branch = d.Worktree, d.BaseCommit, d.Branch
	case *ledger.NodeCommitted:
		// The base travels with the commit: the snapshot and the ground it stands on are one fact,
		// and a projection that kept only the commit would leave the node owing a rebase it has
		// already paid - or owing nothing after a replay that conflicted.
		ev.Commit, ev.Amended, ev.BaseCommit = d.Commit, d.Amended, d.BaseCommit
		ev.Files, ev.HasSize = d.Files, d.HasSize
	case *ledger.CheckPassed:
		// The record carries the command and its duration; the projection only
		// needs the fact that the invariant went green.
	case *ledger.CheckFailed:
		ev.Attempt, ev.TimedOut, ev.Log = d.Attempt, d.TimedOut, d.Log
	case *ledger.CheckRan:
		// Audit only: the projection reads the kind, not the fields.
		ev.Commit = d.Commit
	case *ledger.NodeApproved:
		ev.Commit = d.Commit
	case *ledger.NodeReplayed:
		ev.Commit, ev.BaseCommit, ev.Worktree = d.Commit, d.BaseCommit, d.Worktree
		ev.Conflict, ev.Attempt, ev.Log = d.Conflict, d.Attempt, d.Log
	case *ledger.WorktreeRemoved:
		ev.Worktree = d.Worktree
	case *ledger.GraphMerged:
		ev.Branch, ev.Tree, ev.Merged, ev.Partial = d.Branch, d.Tree, d.Nodes, d.Partial
		ev.Paths = d.Paths
		ev.Files, ev.Additions, ev.Deletions = d.Files, d.Additions, d.Deletions
		ev.Measured = d.Files > 0 || d.Additions > 0 || d.Deletions > 0
	default:
		return graph.Event{}, fmt.Errorf("unhandled journal payload %T", rec.Data)
	}
	return ev, nil
}

func derefID(p *uuid.UUID) uuid.UUID {
	if p == nil {
		return uuid.Nil()
	}
	return *p
}

// boolPtr lifts the stored flag of a NODE_ADDED record into the tri-state the projection
// uses, where nil means "this record says nothing about the review gate".
func boolPtr(v bool) *bool { return &v }

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// resolveID resolves a single id argument.
func (s *streamState) resolveID(input string) (uuid.UUID, error) {
	ids, err := s.resolveIDs(input)
	if err != nil || len(ids) == 0 {
		if err == nil {
			err = errf(CodeUnknownNode, "no node %q in stream %q", input, s.feature)
		}
		return uuid.Nil(), err
	}
	return ids[0], nil
}

// resolveIDs turns id arguments into node ids, reporting the wp error codes that
// belong to each failure. An id is an alias or a full uuid: nothing else is resolved, so there is
// nothing to disambiguate and every miss is one unknown node.
func (s *streamState) resolveIDs(inputs ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(inputs))
	for _, in := range inputs {
		id, err := s.graph.ResolveID(in)
		if err != nil {
			switch {
			case errors.Is(err, graph.ErrNotFound), errors.Is(err, graph.ErrEmptyID):
				// The failure carries its own explanation: naming the input, the two accepted forms
				// and where to read the handles is the whole story, so the graph error is not added
				// as a cause - it would only repeat the hint as a note line.
				return nil, errf(CodeUnknownNode, "no node matches %q in stream %q", in, s.feature).
					withHint("%s; wp status lists the handles%s",
						graph.AcceptedForms, graph.HexHandleNote(in))
			default:
				return nil, errf(CodeBadArgs, "%v", err).withCause(err)
			}
		}
		if !containsID(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, have := range ids {
		if have == id {
			return true
		}
	}
	return false
}
