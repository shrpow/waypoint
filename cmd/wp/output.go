package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/workspace"
)

// Rendering belongs to the composite root: internal packages describe state, they do
// not decide how it looks for a human or what keys an agent parses.

// emit writes the JSON envelope shared by every command.
func (a *app) emit(command string, fields map[string]any) error {
	out := make(map[string]any, len(fields)+3)
	for k, v := range fields {
		out[k] = v
	}
	out["ok"] = true
	out["command"] = command
	out["wp_version"] = version
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}

// rel shortens a path inside the repository for output.
func (a *app) rel(path string) string {
	if a.root == "" {
		return path
	}
	if out, err := filepath.Rel(a.root, path); err == nil && !strings.HasPrefix(out, "..") {
		return filepath.ToSlash(out)
	}
	return path
}

func runtimeVersion() string { return strings.TrimPrefix(runtime.Version(), "go") }

// nodeView is the JSON shape of one node. Keys are stable so agents can rely on them.
// "status" is the effective state (READY included), "stored_status" is what the
// journal implies. "attempts" is what a node spent and "attempts_left" what it may still spend,
// so the healing budget is a field of every document rather than a number buried in a failure
// message. "parents" are the handles a reader can type back - UUIDv7 shares its first 48
// bits with every node created in the same batch, so a list of full uuids says nothing about the
// DAG - and the uuids themselves stay available under "parent_ids", so nothing is lost.
func nodeView(s *streamState, n *graph.Node) map[string]any {
	view := map[string]any{
		"id":            n.ID.String(),
		"short":         n.Short(),
		"alias":         n.Alias,
		"handle":        handle(n),
		"status":        string(s.graph.Status(n)),
		"stored_status": string(n.Status),
		"workable":      graph.Workable(s.graph.Status(n)),
		"intent":        n.Intent,
		"invariant":     n.Invariant,
		"review":        n.Review,
		"parents":       handlesOfIDs(s, n.Parents),
		"parent_ids":    idList(n.Parents),
		"children":      handlesOfIDs(s, n.Children),
		"child_ids":     idList(n.Children),
		"layer":         s.graph.Layer(n),
		"attempts":      n.Attempts,
		"attempts_left": attemptsLeft(n),
		"max_attempts":  graph.MaxAttempts,
		"commit":        n.Commit,
		"base_commit":   n.BaseCommit,
		"branch":        n.Branch,
		"worktree":      "",
		"log":           n.Log,
		"timed_out":     n.TimedOut,
		"created":       timestamp(n.Created),
		"checked":       timestamp(n.Checked),
		"started_at":    timestamp(n.StartedAt),
		"elapsed":       elapsed(n, time.Now()),
	}
	// "applied" appears only where it is true: a node whose snapshot went into the branch or the
	// index is a different kind of risk than one that only has a sandbox, and the difference decides
	// whether 'wp rm' destroys staged work.
	if s.graph.Applied(n.ID) {
		view["applied"] = true
	}
	// "no files of its own" is a structural fact about the snapshot, not a judgement about the
	// invariant: a plan node, a check step or a change that arrived through another node all hold an
	// empty delta, and a reader deciding whether this node did any work needs to see it. It is
	// reported only when a record measured it, because "unknown" is not "empty".
	if files, known := s.graph.SnapshotFiles(n); known && n.Commit != "" {
		if files == 0 {
			view["empty_delta"] = true
		}
	}
	if len(n.Touches) > 0 {
		// Only where it is true: a node that declared no scope has nothing to report, and an empty
		// list would read as "allowed to touch nothing".
		view["touches"] = n.Touches
	}
	if n.Worktree != "" {
		view["worktree"] = s.appRel(n.Worktree)
		view["sandbox"] = view["worktree"]
	}
	if n.ForkedFrom != uuid.Nil() {
		view["forked_from"] = n.ForkedFrom.String()
		// The family is the answer to "which handles are branches of one guess": the root of the
		// fork chain, by the handle a reader can type back.
		if root := s.graph.ForkRoot(n); root != nil {
			view["family"] = handle(root)
		}
	}
	if n.StaleCause != uuid.Nil() {
		view["stale_cause"] = n.StaleCause.String()
	}
	if drifted := s.graph.DriftedParents(n); len(drifted) > 0 {
		// A separate axis from the status, and it appears only where it is true: a node can be
		// VERIFIED and still unmergeable-clean, because the snapshots its patch stands on are no
		// longer the ones its parents hold.
		view["needs_rebase"] = true
		view["drifted_from"] = handlesOfIDs(s, drifted)
	}
	if n.StaleNote != "" {
		view["stale_note"] = n.StaleNote
	}
	return view
}

// attemptsLeft is the healing budget a node still has. It is never negative: the budget bounds the
// automatic retries, and a human who re-runs an exhausted node spends attempts beyond it, which
// leaves nothing to be left rather than a debt. Every document states it next to "attempts", so an
// agent reads what it may still do instead of parsing it out of a failure message.
func attemptsLeft(n *graph.Node) int {
	if n == nil {
		return graph.MaxAttempts
	}
	left := graph.MaxAttempts - n.Attempts
	if left < 0 {
		return 0
	}
	return left
}

// handle is the string a human or an agent types back: the alias when the node has one,
// because it says what the node is, and the eight character id tail otherwise.
func handle(n *graph.Node) string {
	if n == nil {
		return ""
	}
	if n.Alias != "" {
		return n.Alias
	}
	return n.Short()
}

// elapsed renders how long the running attempt has held its sandbox, empty for a node nobody
// is working on.
func elapsed(n *graph.Node, now time.Time) string {
	spent := n.RunningTime(now)
	if spent == 0 && n.StartedAt.IsZero() {
		return ""
	}
	return spent.Round(time.Second).String()
}

// runningNodes lists the nodes that hold a sandbox right now, with what a supervisor needs to
// decide about them: where the work is, since when, and the command that hands it back.
func runningNodes(s *streamState, now time.Time) []map[string]any {
	out := make([]map[string]any, 0)
	for _, n := range s.graph.Nodes() {
		if s.graph.Status(n) != graph.StatusRunning {
			continue
		}
		view := nodeView(s, n)
		view["elapsed"] = elapsed(n, now)
		view["action"] = "release"
		command := "wp replay " + handle(n)
		view["command"] = command
		view["hint"] = fmt.Sprintf("if no worker is on it: %s, add --clean to drop the sandbox", command)
		out = append(out, view)
	}
	return out
}

// appRel lets the node view print repository relative paths.
func (s *streamState) appRel(path string) string {
	if base := waypointRootOf(path); base != "" {
		if out, err := filepath.Rel(base, path); err == nil {
			return filepath.ToSlash(out)
		}
	}
	return path
}

func waypointRootOf(path string) string {
	dir := filepath.Dir(path)
	for i := 0; i < 8; i++ {
		if filepath.Base(dir) == dirName {
			return filepath.Dir(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func idList(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

func idsOf(nodes []*graph.Node) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

func timestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// shortList renders ids as the handles a user can type back, preferring the alias when a node
// has one: the name is what the caller used to name the work.
func shortList(s *streamState, ids []uuid.UUID) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if s != nil {
			if n, ok := s.graph.Get(id); ok {
				parts = append(parts, handle(n))
				continue
			}
		}
		parts = append(parts, graph.Short(id))
	}
	return strings.Join(parts, ", ")
}

func parentIDs(s *streamState, ids []uuid.UUID) []map[string]any {
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		parent := map[string]any{"id": id.String(), "short": graph.Short(id)}
		if n, ok := s.graph.Get(id); ok {
			parent["status"] = string(s.graph.Status(n))
			parent["intent"] = n.Intent
		}
		out = append(out, parent)
	}
	return out
}

// unverifiedParents names what still blocks a node.
func unverifiedParents(s *streamState, n *graph.Node) string {
	var parts []string
	for _, p := range s.graph.Parents(n) {
		if p.Status != graph.StatusVerified {
			parts = append(parts, fmt.Sprintf("%s (%s)", p.Short(), s.graph.Status(p)))
		}
	}
	return strings.Join(parts, ", ")
}

// workableNodes is the open work as node objects: the same shape ".running", ".needs_rebase" and
// ".nodes" carry, each with the action and the command that moves it forward. A worker that reads
// one of them reads all of them, and the entry point of every agent loop never hands back a bare
// string where its siblings hand back a node.
func workableNodes(s *streamState) []map[string]any {
	out := make([]map[string]any, 0)
	for _, st := range nodeStates(s) {
		if st.Class != classWorkable {
			continue
		}
		view := nodeView(s, st.Node)
		view["action"] = action(s.graph, st.Node)
		view["command"] = actionCommand(s.graph, st.Node)
		out = append(out, view)
	}
	return out
}

// nodeClass is the single answer to "what is this node to me right now". Three renderers used to
// derive three overlapping lists from three traversals of the same graph, which meant the same node
// could be described differently in two sections of one report - and the sections are read together.
type nodeClass string

const (
	classWorkable nodeClass = "workable"
	classWaiting  nodeClass = "waiting"
	classHuman    nodeClass = "human"
	classProved   nodeClass = "proved"
)

// nodeState is one node as classified by the single walk.
type nodeState struct {
	Node    *graph.Node
	Class   nodeClass
	Reason  string
	Command string
}

// nodeStates walks the graph once per stream read and caches the answer on the state. The counters
// are not decoration: 'TestListsComeFromOneWalk' asserts a report renders from one traversal, which
// is the property that keeps the sections from disagreeing.
func nodeStates(s *streamState) []nodeState {
	if s.states != nil {
		s.stateReuse++
		return s.states
	}
	s.stateWalks++
	out := make([]nodeState, 0, s.graph.Len())
	for _, n := range s.graph.Nodes() {
		status := s.graph.Status(n)
		st := nodeState{Node: n}
		switch {
		case graph.Workable(status):
			st.Class = classWorkable
			st.Reason = "ready to start"
			st.Command = "wp start " + handle(n)
			if status == graph.StatusHealing {
				st.Reason = fmt.Sprintf("invariant failed %d/%d times", n.Attempts, graph.MaxAttempts)
				st.Command = "wp verify " + handle(n)
			}
			if status == graph.StatusStale {
				st.Reason = "an ancestor changed, run 'wp replay " + handle(n) + "'"
				st.Command = "wp replay " + handle(n)
			}
		case status == graph.StatusReview || status == graph.StatusBlocked:
			st.Class = classHuman
			if status == graph.StatusReview {
				st.Reason = "waiting for 'wp approve " + handle(n) + "'"
				st.Command = "wp approve " + handle(n)
			} else {
				st.Reason = "attempts exhausted, a human must take over"
				st.Command = "wp edit " + handle(n) + " --reset-attempts"
			}
		case status == graph.StatusRunning:
			st.Class = classWaiting
			st.Reason = fmt.Sprintf("running for %s in %s, release it with 'wp replay %s'",
				elapsed(n, time.Now()), orEmpty(n.Worktree, "no sandbox"), handle(n))
			st.Command = "wp replay " + handle(n)
		case status == graph.StatusPending:
			st.Class = classWaiting
			st.Reason = "waiting for " + unverifiedParents(s, n)
		case status == graph.StatusVerified:
			st.Class = classProved
		}
		out = append(out, st)
	}
	s.states = out
	return out
}

// workableHandles is the compact form of the same list: just the strings a caller types back, for a
// script that wants names and should not have to map over objects.
func workableHandles(s *streamState) []string {
	out := make([]string, 0)
	for _, st := range nodeStates(s) {
		if st.Class == classWorkable {
			out = append(out, handle(st.Node))
		}
	}
	return out
}

// unfinishedNodes lists everything that is not proved yet, from the same walk: the reason a node is
// held and the command that releases it are decided once, so the document and the sections of the
// report cannot describe one node two ways.
func unfinishedNodes(s *streamState) []unfinishedNode {
	out := make([]unfinishedNode, 0)
	for _, st := range nodeStates(s) {
		if st.Class != classWaiting && st.Class != classHuman && st.Class != classWorkable {
			continue
		}
		n := st.Node
		out = append(out, unfinishedNode{
			ID:         n.ID.String(),
			Short:      n.Short(),
			Alias:      n.Alias,
			Handle:     handle(n),
			Status:     string(s.graph.Status(n)),
			Reason:     st.Reason,
			Sandbox:    n.Worktree,
			StartedAt:  timestamp(n.StartedAt),
			Elapsed:    elapsed(n, time.Now()),
			NeedsHuman: st.Class == classHuman,
			Class:      string(st.Class),
		})
	}
	return out
}

// unfinishedNode is one element of status.unfinished and next.needs_human. It is a typed shape
// rather than a map so that a field with nothing in it is omitted: an agent reading the document
// should not have to tell "" apart from "not applicable".
type unfinishedNode struct {
	ID         string `json:"id"`
	Short      string `json:"short"`
	Alias      string `json:"alias,omitempty"`
	Handle     string `json:"handle"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	Sandbox    string `json:"sandbox,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	Elapsed    string `json:"elapsed,omitempty"`
	NeedsHuman bool   `json:"needs_human"`
	// Class is the single classification the three lists share.
	Class string `json:"class"`
}

// needsHuman lists the nodes wp will not continue without a person for.
func needsHuman(s *streamState) []unfinishedNode {
	out := make([]unfinishedNode, 0)
	for _, st := range nodeStates(s) {
		if st.Class != classHuman {
			continue
		}
		n := st.Node
		out = append(out, unfinishedNode{
			ID: n.ID.String(), Short: n.Short(), Alias: n.Alias, Handle: handle(n),
			Status: string(s.graph.Status(n)), Reason: st.Reason, Sandbox: n.Worktree,
			StartedAt: timestamp(n.StartedAt), Elapsed: elapsed(n, time.Now()),
			NeedsHuman: true, Class: string(st.Class),
		})
	}
	return out
}

// lastReason words why there is nothing to work on right now.
func lastReason(s *streamState) string {
	// A closed stream must not send the reader back to the command that closed it. The old wording
	// said "'wp merge' is next" on a stream that was merged and archived, one line below the header
	// that said [merged into main, archived].
	if s.graph.Merged() {
		if s.archived {
			return "merged and archived; 'wp stream new <feature>' starts another"
		}
		return "merged: commit what wp staged, then 'wp stream new <feature>'"
	}
	unfinished := unfinishedNodes(s)
	if len(unfinished) == 0 {
		if s.graph.Len() > 0 {
			return "all nodes verified, 'wp merge' is next"
		}
		return "the stream has no nodes"
	}
	for _, n := range unfinished {
		if n.NeedsHuman {
			return fmt.Sprintf("%s needs a human: %s", n.Handle, n.Reason)
		}
	}
	return fmt.Sprintf("%s: %s", unfinished[0].Handle, unfinished[0].Reason)
}

// nextHint suggests the command to run after this output.
func nextHint(s *streamState) string {
	switch {
	case s.graph.Merged():
		return "the stream is merged; start a new feature"
	case s.graph.Len() == 0:
		return `wp add "<intent>" --invariant "go test ./pkg -run TestX"`
	}
	if workable := s.graph.Workable(); len(workable) > 0 {
		return "wp start " + handle(workable[0])
	}
	return "wp status --json"
}

// warnContract states, once per command, that the repository's agent contract is older than the
// binary. It goes to stderr so --json stdout stays machine readable.
func (a *app) warnContract(note string) {
	if note == "" {
		note = "the contract in .waypoint/AGENTS.md is older than this wp build"
	}
	fmt.Fprintf(a.stderr, "warning: %s; refresh it with 'wp init --force'\n", note)
}

// streamHeader names the stream being read, how big it is and what state it is in. Every command
// that shows the graph opens with it, so 'wp status' and 'wp graph' cannot disagree about the facts
// underneath the picture.
func streamHeader(a *app, s *streamState) string {
	note := a.streamLabel(s.feature)
	header := fmt.Sprintf("stream %s%s - %d node(s)", s.feature, note, s.graph.Len())
	if summary := s.graph.Summary(); summary != "" {
		header += " - " + summary
	}
	// The clause is computed from the repository, not from the presence of a merge record: a stream
	// whose landed work the developer already committed has nothing to be warned about.
	if view := appliedView(a, s); view["count"].(int) > 0 {
		if words := appliedWords(view["state"].(string), s.graph.MergedOn(), view["count"].(int)); words != "" {
			header += " - " + words
		}
	}
	if s.graph.Merged() {
		state := "merged into " + s.graph.MergedOn()
		if s.archived {
			state += ", archived"
		}
		header += " - " + state
	}
	return header
}

// printStreamHeader writes what every graph view opens with: the stream line and the base commit
// the stream was planned against.
func printStreamHeader(w io.Writer, a *app, s *streamState) {
	fmt.Fprintln(w, streamHeader(a, s))
	if base := s.graph.BaseCommit(); base != "" {
		fmt.Fprintf(w, "base commit %s\n", base[:min(12, len(base))])
	}
}

// warnOpenStreams states that the selected stream has no journal while other streams of this
// repository are still open. The ordinary cause is a branch checkout: the graph did not vanish, it
// belongs to another branch, and an empty "0 node(s)" line reads like a lost plan.
//
// It is a warning and not an error, because a fresh branch is a legitimate place to stand - and it
// goes to stderr, so the human-readable output of the command stays on stdout and --json stdout
// stays a single document.
func (a *app) warnOpenStreams(feature string, rows []openStreamRow) {
	if len(rows) == 0 {
		return
	}
	noun, verb := "streams are", "them"
	if len(rows) == 1 {
		noun, verb = "stream is", "it"
	}
	fmt.Fprintf(a.stderr, "warning: no journal for stream %q yet, but %d other %s open in this repository\n",
		feature, len(rows), noun)
	// The same flat grammar as every other row, on stderr: a warning is the one text a reader is
	// most likely to copy into a question.
	for _, r := range rows {
		line := fmt.Sprintf("%s - %d node(s), %s", r.Feature, r.Nodes, r.State)
		if r.Waiting != "" {
			line += " - " + r.Waiting
		}
		fmt.Fprintln(a.stderr, line)
	}
	target := "<feature>"
	if len(rows) == 1 {
		target = rows[0].Feature
	}
	fmt.Fprintf(a.stderr, "'wp stream list' shows every stream, 'wp stream claim %s' works on %s\n", target, verb)
}

// driftNodes lists the nodes whose base moved under them, as the same node objects every other
// section of the document uses: an agent that reads .running can read .needs_rebase.
func driftNodes(s *streamState) []map[string]any {
	out := make([]map[string]any, 0)
	for _, n := range s.graph.Drifted() {
		view := nodeView(s, n)
		view["action"] = "rebase"
		view["command"] = "wp replay " + handle(n)
		out = append(out, view)
	}
	return out
}

// appliedState answers the question a report must not answer from history alone: where is the work
// that wp landed right now. A GRAPH_MERGED record proves that an assembly happened; it says nothing
// about whether the developer committed it, replaced it, or is still holding it in the index. Reading
// the record as the fact is how 'wp status' kept warning about staged work an hour after the commit.
//
//	none        no node of this stream is in the branch or the index
//	staged      the index holds the assembled tree and HEAD does not
//	committed   HEAD holds the assembled tree
//	superseded  work landed and the branch has moved on since: neither tree matches the assembly
func appliedState(indexTree, headTree, mergedTree string, count int) string {
	switch {
	case count == 0 || mergedTree == "":
		return "none"
	case headTree != "" && headTree == mergedTree:
		return "committed"
	case indexTree != "" && indexTree == mergedTree:
		return "staged"
	default:
		return "superseded"
	}
}

// landedStillOnBranch asks whether the files the assembly wrote are still what HEAD carries. It is
// bounded to those paths on purpose: a developer who committed the landed work together with their
// own change has not abandoned the work, and comparing whole trees would call that "the branch moved
// on". Nothing is counted and nothing is listed here - the question is yes or no.
func landedStillOnBranch(ws *workspace.Workspace, mergedTree, headTree string, paths []string) bool {
	if ws == nil || mergedTree == "" || headTree == "" || len(paths) == 0 {
		return false
	}
	args := append([]string{"diff", "--quiet", mergedTree, headTree, "--"}, paths...)
	res, err := ws.Git().Run(nil, ws.Root(), args...)
	if err != nil && res.Code != 0 {
		// A failure to ask is not an answer: report the work as no longer provably on the branch and
		// let the operator look, rather than claiming it is safe.
		return false
	}
	return res.Code == 0
}

// appliedView is the single object that replaces applied_nodes, applied_count, merged_tree,
// merged_stat and partial in the documents. One computation, one shape, everywhere: five keys
// rendered from three different call sites is how they started disagreeing.
func appliedView(a *app, s *streamState) map[string]any {
	count := len(s.graph.MergedNodes())
	tree := s.graph.MergedTree()
	indexTree, headTree := "", ""
	if a.ws != nil {
		if t, err := a.ws.CurrentIndexTree(); err == nil {
			indexTree = t
		}
		if t, err := a.ws.HeadTree(); err == nil {
			headTree = t
		}
	}
	state := appliedState(indexTree, headTree, tree, count)
	// The tree comparison alone says "the branch is not the assembly", which is also true when the
	// assembly was committed inside a larger change. Check the landed paths before calling it lost.
	if state == "superseded" && landedStillOnBranch(a.ws, tree, headTree, s.graph.MergedPaths()) {
		state = "committed"
	}
	view := map[string]any{
		"state": state, "branch": s.graph.MergedOn(), "nodes": appliedHandles(s), "count": count,
	}
	// The tree and the measurement are the assembly's identity: they stay absent when there was no
	// assembly, so a reader cannot mistake an empty hash for a fact.
	if count > 0 {
		view["tree"] = tree
		if stat := mergedStatView(s); stat != nil {
			view["stat"] = stat
		}
	}
	return view
}

// appliedWords is the human half of the same computation. A committed assembly must not be reported
// as a loss waiting to happen, and a branch that moved on must not be reported as a clean merge.
func appliedWords(state, branch string, count int) string {
	switch state {
	case "staged":
		return fmt.Sprintf("%d node(s) applied to %s, staged uncommitted", count, branch)
	case "committed":
		return fmt.Sprintf("%d node(s) applied to %s, committed", count, branch)
	case "superseded":
		return fmt.Sprintf("%d node(s) applied to %s earlier, the branch has moved on (%s)",
			count, branch, diffHintFor)
	}
	return ""
}

// mergedStatView is the size of the last assembly the journal recorded, in the same object shape
// 'wp merge' prints. A stream that was merged before sizes were kept reports nothing at all: an
// invented zero would read as "the merge changed no files".
func mergedStatView(s *streamState) map[string]any {
	files, added, deleted, measured := s.graph.MergedStat()
	if !measured {
		return nil
	}
	return map[string]any{
		"measured": true, "files": files, "additions": added, "deletions": deleted,
		"lines": added + deleted,
	}
}

// handlesOfIDs names nodes the way the operator types them back, so a drift list reads as
// parents and not as a wall of uuids.
func handlesOfIDs(s *streamState, ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if n, ok := s.graph.Get(id); ok {
			out = append(out, handle(n))
			continue
		}
		out = append(out, graph.Short(id))
	}
	return out
}

// printNode renders one node as one flat line, in the order the graph was planned:
//
//	gate-holds VERIFIED a review gate only a human can close (tries 1/3)
//
// The handle comes first because it is what the next command takes, the status second because it is
// what decides whether that command matters. Everything else about a node - the invariant, the
// snapshot hash, the sandbox path, the failure log - is a detail of the step being taken rather than
// of the report, and it stays in wp next, wp inspect and wp logs. Nothing is padded to a column width
// (columns only exist on a monospace font) and nothing is truncated (a clipped intent is a fact the
// reader has to go and fetch), so the line is exactly as long as the sentence is - and it starts at
// column one, which is what lets it be pasted into plain text or markdown without becoming a code
// block or a heading.
// printNode renders one node of the graph for humans: id, status, intent, then only
// the details that describe work left to do.
func printNode(w io.Writer, s *streamState, n *graph.Node) {
	fmt.Fprintln(w, nodeRow(s, n))
}

// nodeRow renders one node as one sentence: the handle a caller types, the state it is in, the
// intent in full, and only then the facts that change what the reader does next, in one
// parenthetical. 'wp status' prints it bare, 'wp graph' prints it behind its tree prefix, and
// 'wp rm' previews with it, so the same node reads the same way in every report.
func nodeRow(s *streamState, n *graph.Node) string {
	status := s.graph.Status(n)
	line := handle(n) + " " + string(status) + " " + n.Intent

	var facts []string
	if s.graph.Applied(n.ID) {
		// The one hash worth naming here: it changes what 'wp rm' would destroy.
		facts = append(facts, "applied")
	}
	if files, known := s.graph.SnapshotFiles(n); known && n.Commit != "" && files == 0 {
		// The row says it in words: the same fact the document carries, without a second lookup.
		facts = append(facts, "no files of its own")
	}
	if status == graph.StatusRunning {
		facts = append(facts, "running "+orEmpty(elapsed(n, time.Now()), "just now"))
	}
	if n.Attempts > 0 {
		facts = append(facts, fmt.Sprintf("tries %d/%d", n.Attempts, graph.MaxAttempts))
	}
	// The stale marker is only a claim while it is the state of the node. A cause carried into any
	// other state is a discharged one, and printing it is what made a row read
	// "VERIFIED ... stale by <itself>": the edit that marked the node named the node.
	if status == graph.StatusStale && n.StaleCause != uuid.Nil() {
		facts = append(facts, "stale by "+typedHandle(s, n.StaleCause))
	}
	if drifted := s.graph.DriftedParents(n); len(drifted) > 0 {
		facts = append(facts, "base drifted from "+strings.Join(handlesOfIDs(s, drifted), ", "))
	}
	if len(n.Touches) > 0 {
		facts = append(facts, "touches "+strings.Join(n.Touches, " "))
	}
	if n.Review {
		// A gate is a promise to a person, and the promise is only open while nobody has answered
		// it. Once the human closed it the node is VERIFIED, and "needs approve" on such a row is
		// an instruction the reader cannot follow.
		if status == graph.StatusVerified {
			facts = append(facts, "approved")
		} else {
			facts = append(facts, "needs approve")
		}
	}
	if n.ForkedFrom != uuid.Nil() {
		facts = append(facts, "fork of "+typedHandle(s, n.ForkedFrom))
		// A fork of a fork names the family too: "fork of f1" alone hides that f1 is itself a
		// branch of one guess, and the reader cannot see the competing hypotheses together.
		if root := s.graph.ForkRoot(n); root != nil && root.ID != n.ForkedFrom {
			facts = append(facts, "family "+handle(root))
		}
	}
	if len(facts) > 0 {
		line += "  (" + strings.Join(facts, ", ") + ")"
	}
	return line
}

// typedHandle names a node by the string a caller would type, including for nodes the graph no longer
// holds: a stale cause or a fork source can name a removed node, and its id is still the answer.
func typedHandle(s *streamState, id uuid.UUID) string {
	if n, ok := s.graph.Get(id); ok {
		return handle(n)
	}
	return graph.Short(id)
}

// orEmpty keeps a rendered line free of blank fields.
func orEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// firstLines condenses captured output for a status line.
func firstLines(log string, max int) string {
	log = strings.TrimRight(log, "\n")
	if log == "" {
		return ""
	}
	lines := strings.Split(log, "\n")
	if len(lines) > max {
		lines = append(lines[:max], fmt.Sprintf("... %d more line(s), see wp inspect", len(lines)-max))
	}
	return strings.Join(lines, " | ")
}
