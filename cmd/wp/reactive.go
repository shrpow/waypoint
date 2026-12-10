package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
	"waypoint/internal/workspace"
)

// Reactive commands: wp edit re-describes an atom and invalidates what depended on it,
// wp fork explores an alternative, wp replay moves existing work onto new parents.

// outOfScopeNow reports the paths a node's snapshot changed that the mask no longer admits. An
// unstarted node has no snapshot and therefore nothing to be out of scope in.
func (a *app) outOfScopeNow(s *streamState, node *graph.Node, mask []string) ([]string, error) {
	if node.Commit == "" || node.BaseCommit == "" || len(mask) == 0 {
		return nil, nil
	}
	ws, err := a.repo()
	if err != nil {
		return nil, err
	}
	out, werr := ws.SnapshotOutsideMask(node.BaseCommit, node.Commit, mask)
	if werr != nil {
		return nil, errf(CodeGit, "%v", werr)
	}
	return out, nil
}

// cmdEdit changes what a node is (intent, invariant), what finishing it means (the review gate)
// or how often it may still fail (the healing budget). A re-described node and every reachable
// descendant become STALE; a gate or a budget decision invalidates nothing.
func cmdEdit(a *app, in *invocation) error {
	if len(in.args) < 1 || len(in.args) > 2 {
		return errf(CodeBadArgs, "wp edit takes a node id and an optional intent").
			withHint(`wp edit <id> "<new intent>" [--invariant "<cmd>"] [--review | --no-review] [--reset-attempts]`)
	}
	s, err := a.ensureStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature)
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}

	intent := ""
	if len(in.args) == 2 {
		intent = strings.TrimSpace(in.args[1])
		if intent == "" {
			return errf(CodeBadArgs, "the intent is empty").
				withHint("pass the new intent, or omit it to change only the invariant")
		}
	}
	invariant := in.String("invariant")
	if in.String("invariant") != "" {
		invariant = strings.TrimSpace(invariant)
		if invariant == "" {
			return errf(CodeInvariant, "the invariant cannot be emptied").
				withHint("a node must keep a runnable invariant; see .waypoint/AGENTS.md")
		}
	}
	// The review gate is tri-state: --review opens it, --no-review closes it, and neither flag
	// says nothing, which is what keeps an intent edit from touching the gate.
	review, err := reviewGate(in)
	if err != nil {
		return err
	}
	resetAttempts := in.Bool("reset-attempts")
	// The declared scope is part of the atom, not of the sandbox: it is the promise about which
	// files this step may change, and until now the only way to change it was to edit the journal by
	// hand - four times in one release, which is the tool telling you the operation is missing.
	touched := in.Strings("touches")
	clearTouches := in.Bool("no-touches")
	touchedChanged := false
	if clearTouches && len(touched) > 0 {
		return errf(CodeBadArgs, "--touches and --no-touches are two answers to one question").
			withHint(`wp edit <id> --touches "cmd/wp/*" | wp edit <id> --no-touches`)
	}
	for _, pattern := range touched {
		if strings.TrimSpace(pattern) == "" {
			return errf(CodeBadArgs, "an empty --touches pattern would exclude everything").
				withHint("list the paths the node may change, or use --no-touches to declare none")
		}
	}
	if len(touched) > 0 || clearTouches {
		touchedChanged = true
	}
	if intent == "" && invariant == "" && review == nil && !resetAttempts && !touchedChanged {
		return errf(CodeBadArgs, "nothing to change").
			withHint(`wp edit <id> "<intent>" [--invariant "<cmd>"] [--review | --no-review] ` +
				`[--touches "<glob>"]... [--no-touches] [--reset-attempts]`)
	}

	before := statusSnapshot(s.graph)
	changed := []string{}

	// The budget is handed back first: ResetAttempts asks for a BLOCKED node, and re-describing
	// the atom would already have given it a fresh budget by making it STALE.
	attemptsReset := 0
	if resetAttempts {
		spent, err := s.graph.ResetAttempts(id)
		if err != nil {
			return errf(CodeState, "%v", err).
				withHint("only a BLOCKED node has an exhausted budget to reset; wp inspect %s shows why it stopped", handle(node))
		}
		attemptsReset = spent
		if _, err := s.ledger.Record(ledger.KindAttemptsReset, id, ledger.AttemptsReset{
			From: spent, Reason: "wp edit --reset-attempts"}); err != nil {
			return errf(CodeIO, "cannot record the reset: %v", err)
		}
		changed = append(changed, "attempts")
	}

	if intent != "" || invariant != "" || review != nil || touchedChanged {
		edit := ledger.NodeEdited{
			Intent: maybePtr(intent), Invariant: maybePtr(invariant), Review: review,
		}
		if touchedChanged {
			// An explicit empty list is a decision: the node declares no scope, so the sandbox rule
			// stops bounding it. Recording it needs the marker, or the projection could not tell an
			// emptying edit from an edit that said nothing about the mask.
			edit.Touches = touched
			edit.ReplaceTouches = true
		}
		if _, err := s.ledger.Record(ledger.KindNodeEdited, id, edit); err != nil {
			return errf(CodeIO, "cannot record the edit: %v", err)
		}
		if intent != "" {
			changed = append(changed, "intent")
		}
		if invariant != "" {
			changed = append(changed, "invariant")
		}
		if review != nil {
			changed = append(changed, "review")
		}
		if touchedChanged {
			changed = append(changed, "touches")
		}
	}

	// Only a re-described atom invalidates the work that depended on it: a gate or a budget is a
	// decision about the node, not a change to the code its children were built on.
	// A widened scope proves nothing false: everything the snapshot contains is still inside it. A
	// narrowed one can leave the snapshot holding files the node no longer claims, and that work is
	// void until the operator sees it - which is what the STALE note below says.
	if touchedChanged {
		after := touched
		if clearTouches {
			after = nil
		}
		out, oerr := a.outOfScopeNow(s, node, after)
		if oerr != nil {
			return oerr
		}
		if len(out) > 0 {
			if _, err := s.ledger.Record(ledger.KindNodeStale, id, ledger.NodeStale{
				Cause: &id, Note: "scope narrowed: out of scope " + strings.Join(out, ", ")}); err != nil {
				return errf(CodeIO, "cannot record the narrowing: %v", err)
			}
			changed = append(changed, "out of scope")
		}
	}

	var targets []*graph.Node
	if intent != "" || invariant != "" {
		targets = append([]*graph.Node{node}, s.graph.Descendants(node)...)
		for _, target := range targets {
			note := "ancestor edited"
			if target.ID == id {
				note = "edited"
			}
			if _, err := s.ledger.Record(ledger.KindNodeStale, target.ID, ledger.NodeStale{
				Cause: &id, Note: note}); err != nil {
				return errf(CodeIO, "cannot record the invalidation: %v", err)
			}
		}
	}

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(id)
	invalidated := changedNodes(before, after.graph, targets)
	needsReplay, needsWork := splitInvalidated(after.graph, targets)
	warnings := editWarnings(after.graph, node, targets)
	warnings = append(warnings, gateNotes(after, updated, review)...)

	next := nextFor(after, updated)
	if len(targets) > 0 {
		next = "wp replay " + handle(updated)
	}

	if a.json {
		return a.emit("edit", map[string]any{
			"stream":         s.feature,
			"node":           nodeView(after, updated),
			"changed":        changed,
			"attempts_reset": attemptsReset,
			"invalidated":    invalidated,
			"needs_replay":   needsReplay,
			"warnings":       warnings,
			"next_command":   next,
		})
	}

	fmt.Fprintf(a.stdout, "%s  %s\n", handle(updated), after.graph.Status(updated))
	if intent != "" {
		fmt.Fprintf(a.stdout, "  intent    %s\n", updated.Intent)
	}
	if invariant != "" {
		fmt.Fprintf(a.stdout, "  invariant %s\n", updated.Invariant)
	}
	if review != nil {
		if *review {
			fmt.Fprint(a.stdout, "  review    a human must approve the next passing check\n")
		} else {
			fmt.Fprint(a.stdout, "  review    not required\n")
		}
	}
	if attemptsReset > 0 {
		fmt.Fprintf(a.stdout, "  attempts  budget reset from %d/%d\n", attemptsReset, graph.MaxAttempts)
	}
	if len(invalidated) > 0 {
		fmt.Fprintf(a.stdout, "  invalidated %d node(s): %s\n", len(invalidated),
			strings.Join(handlesOf(invalidated), ", "))
		fmt.Fprintf(a.stdout, "  needs replay  %s\n", orNone2(needsReplay, "none"))
		fmt.Fprintf(a.stdout, "  needs work    %s\n", orNone2(needsWork, "none"))
	}
	for _, warning := range warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", warning)
	}
	if len(targets) > 0 {
		fmt.Fprint(a.stdout, "\nnext: replay the invalidated nodes from the leaf down: wp replay ...\n")
		return nil
	}
	fmt.Fprintf(a.stdout, "\nnext: %s\n", next)
	return nil
}

// maybePtr returns nil for an unchanged optional field.
func maybePtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// reviewGate reads the mutually exclusive --review / --no-review pair into the tri-state the
// journal carries: nil means the command says nothing about the gate.
func reviewGate(in *invocation) (*bool, error) {
	on, off := in.Bool("review"), in.Bool("no-review")
	switch {
	case on && off:
		return nil, errf(CodeBadArgs, "--review and --no-review cannot be combined").
			withHint("wp edit <id> --review opens the gate, --no-review closes it")
	case on:
		yes := true
		return &yes, nil
	case off:
		no := false
		return &no, nil
	}
	return nil, nil
}

// gateNotes tells a user when a gate decision does not move the node by itself: a node that has
// already passed behind a gate needs wp approve, and a gate opened on a VERIFIED node only bites
// on the next check.
func gateNotes(s *streamState, n *graph.Node, review *bool) []string {
	if review == nil || n == nil {
		return nil
	}
	switch {
	case !*review && s.graph.Status(n) == graph.StatusReview:
		return []string{fmt.Sprintf(
			"the gate is closed, but %s already passed behind it: run 'wp approve %s' to finish the node",
			handle(n), handle(n))}
	case *review && s.graph.Status(n) == graph.StatusVerified:
		return []string{fmt.Sprintf(
			"the gate applies to the next passing check: %s is VERIFIED already, run 'wp edit %s' or 'wp verify %s' to send it through",
			handle(n), handle(n), handle(n))}
	}
	return nil
}

// statusSnapshot remembers effective statuses before a change, so a command can report what
// actually moved.
func statusSnapshot(g *graph.Graph) map[uuid.UUID]graph.Status {
	out := map[uuid.UUID]graph.Status{}
	for _, n := range g.Nodes() {
		out[n.ID] = g.Status(n)
	}
	return out
}

func changedNodes(before map[uuid.UUID]graph.Status, after *graph.Graph, targets []*graph.Node) []map[string]any {
	out := make([]map[string]any, 0, len(targets))
	for _, n := range targets {
		updated, ok := after.Get(n.ID)
		if !ok {
			continue
		}
		newStatus := after.Status(updated)
		if before[n.ID] == newStatus && n.Intent == updated.Intent {
			continue
		}
		out = append(out, map[string]any{
			"id":       n.ID.String(),
			"short":    n.Short(),
			"from":     string(before[n.ID]),
			"to":       string(newStatus),
			"intent":   updated.Intent,
			"worktree": updated.Worktree,
		})
	}
	return out
}

// splitInvalidated separates invalidated nodes that hold a snapshot (so their work can be
// replayed) from those that were never done (so they simply need work).
func splitInvalidated(g *graph.Graph, targets []*graph.Node) (replay, fresh []string) {
	for _, n := range targets {
		current, ok := g.Get(n.ID)
		if !ok {
			continue
		}
		if current.Commit != "" {
			replay = append(replay, current.Short())
			continue
		}
		fresh = append(fresh, current.Short())
	}
	return replay, fresh
}

func orNone2(items []string, fallback string) string {
	if len(items) == 0 {
		return fallback
	}
	return strings.Join(items, ", ")
}

func handlesOf(nodes []map[string]any) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n["short"].(string))
	}
	return out
}

// editWarnings states the cost of the change in terms of work that has to be redone.
func editWarnings(g *graph.Graph, node *graph.Node, targets []*graph.Node) []string {
	var warnings []string
	verified := 0
	started := 0
	for _, n := range targets {
		current, ok := g.Get(n.ID)
		if !ok {
			continue
		}
		if n.ID == node.ID && current.Commit != "" {
			started++
			continue
		}
		if current.Commit != "" {
			verified++
		}
	}
	if len(targets) > 1 {
		warnings = append(warnings, fmt.Sprintf(
			"%d descendant(s) now need 'wp replay' to move their patches onto the new state", len(targets)-1))
	}
	if verified > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"%d invalidated node(s) already hold a verified snapshot; their work is replayed, not discarded", verified))
	}
	if started > 0 {
		warnings = append(warnings, "this node is being edited after it was checked: its snapshot is now stale")
	}
	return warnings
}

// cmdFork adds a parallel hypothesis next to a node, sharing its dependencies.
func cmdFork(a *app, in *invocation) error {
	if len(in.args) != 2 {
		return errf(CodeBadArgs, "wp fork takes a node id and an intent").
			withHint(`wp fork <id> "<intent>" [--invariant "<cmd>"]`)
	}
	s, err := a.ensureStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature)
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	source, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}
	intent := strings.TrimSpace(in.args[1])
	if intent == "" {
		return errf(CodeBadArgs, "the intent is empty")
	}
	invariant := strings.TrimSpace(in.String("invariant"))
	if invariant == "" {
		invariant = source.Invariant // a hypothesis is checked the same way, unless told otherwise
	}
	if invariant == "" {
		return errf(CodeInvariant, "the fork needs an invariant and the source has none")
	}

	forkID := uuid.NewV7()
	// The family is the root of the fork chain: forking a fork keeps the family together, so the
	// record names the root and every variant of one step answers to it.
	familyRoot := s.graph.ForkRoot(source)
	if _, err := s.ledger.Record(ledger.KindNodeForked, forkID, ledger.NodeForked{
		From: &id, Intent: intent, Invariant: invariant, Parents: source.Parents, Review: source.Review,
		Family: &familyRoot.ID}); err != nil {
		return errf(CodeIO, "cannot record the fork: %v", err)
	}

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	fork, _ := after.graph.Get(forkID)
	siblings := after.graph.Variants(fork)
	if a.json {
		return a.emit("fork", map[string]any{
			"stream":       s.feature,
			"node":         nodeView(after, fork),
			"fork_of":      source.Short(),
			"variants":     idsOf(siblings),
			"next_command": "wp start " + handle(fork),
		})
	}
	fmt.Fprintf(a.stdout, "%s  %s\n", fork.Short(), after.graph.Status(fork))
	fmt.Fprintf(a.stdout, "  intent    %s\n", fork.Intent)
	fmt.Fprintf(a.stdout, "  invariant %s\n", fork.Invariant)
	fmt.Fprintf(a.stdout, "  fork of   %s\n", source.Short())
	if len(fork.Parents) > 0 {
		fmt.Fprintf(a.stdout, "  after     %s\n", shortList(after, fork.Parents))
	}
	fmt.Fprintf(a.stdout, "  uuid      %s\n", fork.ID)
	fmt.Fprintf(a.stderr, "\nboth variants are independent: wp merge takes the verified ones, so finish or remove one\n")
	return nil
}

// cmdReplay moves the patch of a node onto its parents' current state and re-checks it.
//
// It moves two kinds of work. Invalidated work (STALE, and a RUNNING or HEALING attempt of it),
// which the graph already admits it has to redo. And proven work sitting on a base that no longer
// exists: a VERIFIED or REVIEW node whose parent snapshot moved after the node fixed its own base
// is green and unmergeable at the same time, and 'wp replay' is the only command that carries its
// patch onto the new parents without pretending the requirement changed.
// cmdReplayAll is the one argument the graph can answer better than the operator: after a link or
// a merge drift, several nodes stand on snapshots that moved, and picking them by hand is a
// guessing game. The order is the graph's own - parents before children, so each node is carried
// onto parents that are already settled. It stops at the first conflict: two unresolved patches in
// one run would compound into a third one nobody can attribute.
func cmdReplayAll(a *app, in *invocation) error {
	if len(in.args) > 0 {
		return errf(CodeBadArgs, "wp replay --all takes a whole graph, not one node").
			withHint("wp replay --all, or wp replay <id>")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature)
	}
	drifted := s.graph.Drifted()

	// A node with nothing to carry is not a rebase candidate: it has no patch and no sandbox, and
	// starting it over from the current parents is wp start's job, not replay's.
	var waiting, skipped []string
	for _, n := range drifted {
		if n.Commit == "" && n.Worktree == "" {
			skipped = append(skipped, handle(n))
			continue
		}
		waiting = append(waiting, handle(n))
	}
	if len(waiting) == 0 {
		if a.json {
			return a.emit("replay", map[string]any{
				"stream": s.feature, "all": true, "replayed": []string{}, "skipped": skipped,
				"next_command": "wp next",
			})
		}
		if len(skipped) > 0 {
			fmt.Fprintf(a.stdout, "nothing to replay: %s ha%s no work to carry\n",
				strings.Join(skipped, ", "), verbAgree(len(skipped), "s", "ve"))
			return nil
		}
		fmt.Fprintln(a.stdout, "no node is waiting on a rebase")
		return nil
	}

	var done []string
	for _, id := range waiting {
		// A bare FlagSet, not app.newFlagSet: the app's own binds --json and --stream onto the app
		// fields, so building one for a sub-run would switch the report mode off mid-run.
		sub := &invocation{cmd: in.cmd, app: a, fs: flag.NewFlagSet("replay", flag.ContinueOnError), args: []string{id}}
		sub.fs.SetOutput(io.Discard)
		// The sub flag set is bound from the replay entry in the registry — the same lists the
		// dispatcher reads — and every option the operator passed is seeded into it, so a new
		// replay option reaches each node of the run without this loop learning its name. Only
		// --all stays behind: the sub-run is one node, and cmdReplay uses that flag to come back
		// here.
		in.cmd.bindOptions(sub.fs)
		sub.fs.VisitAll(func(f *flag.Flag) {
			if f.Name == "all" {
				return
			}
			src := in.fs.Lookup(f.Name)
			if src == nil {
				return
			}
			if v := src.Value.String(); v != "" && v != "false" {
				if repeatedFlags[f.Name] {
					for _, one := range strings.Split(v, ",") {
						f.Value.Set(one)
					}
					return
				}
				f.Value.Set(v)
			}
		})

		// One run, one report. The single-node command answers for itself; here its answer is
		// folded into the run's, because a stream of JSON objects is not JSON, and a wall of
		// per-node prose is not a summary. The failure text is kept: it is what the operator has
		// to read to know where the run stopped.
		quiet, noisy := bytes.Buffer{}, bytes.Buffer{}
		outBack, errBack := a.stdout, a.stderr
		a.stdout, a.stderr = &quiet, &noisy
		err := replayOnce(a, sub)
		a.stdout, a.stderr = outBack, errBack

		if err == nil {
			moved := ""
			if after, oerr := a.openStream(s.feature); oerr == nil {
				if nid, ridErr := after.resolveID(id); ridErr == nil {
					if n, ok := after.graph.Get(nid); ok {
						moved = shortCommit(n.Commit)
					}
				}
			}
			done = append(done, id)
			if !a.json {
				if moved != "" {
					fmt.Fprintf(a.stdout, "replayed %s onto %s\n", id, moved)
				} else {
					fmt.Fprintf(a.stdout, "replayed %s\n", id)
				}
			}
			continue
		}
		// The node that failed keeps its own words: the conflict names its files and its sandbox.
		if text := strings.TrimSpace(noisy.String()); text != "" && !a.json {
			fmt.Fprintln(a.stderr, text)
		}
		// The node that conflicted is reported by replayOnce itself (the conflict hint names its
		// sandbox); here the run says what it managed before that, and how to come back.
		if len(done) > 0 || len(skipped) > 0 {
			fmt.Fprintf(a.stderr, "replayed %d of %d node(s); %s is where it stopped\n",
				len(done), len(waiting), id)
		}
		if len(done) > 0 {
			fmt.Fprintf(a.stderr, "already moved: %s\n", strings.Join(done, ", "))
		}
		if len(skipped) > 0 {
			fmt.Fprintf(a.stderr, "left alone (no work to carry): %s\n", strings.Join(skipped, ", "))
		}
		var we *wpError
		if errors.As(err, &we) && we.code == CodeConflict {
			return we.withHint("resolve it in the sandbox, then 'wp replay --all' again: it moves on " +
				"from the nodes that still need it")
		}
		return err
	}

	if a.json {
		return a.emit("replay", map[string]any{
			"stream": s.feature, "all": true, "replayed": done, "skipped": skipped,
			"count": len(done), "next_command": "wp next",
		})
	}
	if len(skipped) > 0 {
		fmt.Fprintf(a.stdout, "skipped: %s (no work to carry, wp start moves them)\n", strings.Join(skipped, ", "))
	}
	fmt.Fprintf(a.stdout, "replayed %d node(s) onto the current parents\n", len(done))
	return nil
}

// verbAgree picks the singular or plural form of a verb the report has to agree with.
func verbAgree(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func replayOnce(a *app, in *invocation) error { return cmdReplay(a, in) }

func cmdReplay(a *app, in *invocation) error {
	if in.Bool("all") {
		return cmdReplayAll(a, in)
	}
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp replay needs exactly one node id").
			withHint("wp replay <id>, or wp replay --all to move every node whose parents moved")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature)
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}
	status := s.graph.Status(node)
	if err := replayable(s, node); err != nil {
		return err
	}
	// A snapshot that was already proven keeps the attempts it spent: moving a patch onto new
	// parents is not a repair, so a drifted base must not buy a node a fresh healing budget. Work
	// the graph invalidated starts over, because the invariant now runs against different code.
	carriedAttempts := 0
	if status == graph.StatusVerified || status == graph.StatusReview {
		carriedAttempts = node.Attempts
	}

	snapshots, err := s.parentSnapshots(node)
	if err != nil {
		return err
	}
	base, err := s.baseCommitFor(ws, node, snapshots)
	if err != nil {
		return err
	}

	// A RUNNING node whose parents did not move has nothing to be carried onto. Replaying it
	// would cherry-pick its own commits onto themselves and report that as a conflict, so the
	// command releases the claim instead - which is also the only way out of a sandbox a dead
	// worker left behind. --clean throws that sandbox away as well.
	if status == graph.StatusRunning &&
		(node.Commit == "" || base == node.BaseCommit || in.Bool("clean")) {
		return releaseRunning(a, s, ws, node, base, in.Bool("clean"))
	}
	if in.Bool("clean") {
		return errf(CodeState, "--clean releases the sandbox of a RUNNING node, and %s is %s", handle(node), status).
			withHint("wp replay %s moves the patch onto the new parents and keeps the sandbox", handle(node))
	}
	if node.Commit == "" && node.Worktree == "" {
		return errf(CodeState, "node %s has no snapshot and no sandbox: there is nothing to carry over", node.Short()).
			withHint("wp start %s to work on it from the current parents", handle(node))
	}

	l := layout{root: a.root}
	sandbox, err := ws.Prepare(workspace.Sandbox{
		Path:       l.worktree(s.feature, id),
		Branch:     workspace.BranchName(s.feature, node.Short()),
		BaseCommit: base,
	})
	if err != nil {
		return errf(CodeGit, "%v", err)
	}

	// Protect uncommitted work in the sandbox before moving the branch.
	if dirty, derr := ws.HasChanges(sandbox.Path); derr == nil && dirty {
		message := fmt.Sprintf("wp(%s/%s): snapshot before replay", s.feature, node.Short())
		// Amending is for the node's own tip; after a conflicted replay the tip is the base, and a
		// snapshot on top of it is the honest shape.
		if _, serr := ws.Snapshot(sandbox.Path, message,
			node.Commit != "" && mustHead(ws, sandbox.Path) == node.Commit); serr != nil {
			return errf(CodeGit, "%v", serr)
		}
		if _, serr := s.ledger.Record(ledger.KindNodeCommitted, id, ledger.NodeCommitted{
			Commit: mustHead(ws, sandbox.Path), Amended: node.Commit != "", Message: message,
			BaseCommit: parentOf(ws, sandbox.Path, mustHead(ws, sandbox.Path))}); serr != nil {
			return errf(CodeIO, "%v", serr)
		}
		s, err = a.openStream(s.feature)
		if err != nil {
			return err
		}
		node, _ = s.graph.Get(id)
	}

	// The patch is the set of commits between the recorded base and the branch tip.
	commits, err := replayableCommits(ws, node, sandbox.Branch)
	if err != nil {
		return err
	}
	if err := ws.ResetHard(sandbox.Path, base); err != nil {
		return errf(CodeGit, "%v", err)
	}

	head, conflict, err := ws.CherryPick(sandbox.Path, commits)
	relPath := a.rel(sandbox.Path)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}

	if conflict != nil {
		attempt := node.Attempts + 1
		if _, rerr := s.ledger.Record(ledger.KindNodeReplayed, id, ledger.NodeReplayed{
			Commit: node.Commit, BaseCommit: base, Worktree: relPath,
			Conflict: true, Attempt: attempt,
			Log: ledger.CapLog(conflict.Error() + "\n\n" + conflict.Detail)}); rerr != nil {
			return errf(CodeIO, "%v", rerr)
		}
		after, oerr := a.openStream(s.feature)
		if oerr != nil {
			return errf(CodeIO, "%v", oerr)
		}
		updated, _ := after.graph.Get(id)
		if a.json {
			_ = a.emit("replay", map[string]any{
				"stream":         s.feature,
				"node":           nodeView(after, updated),
				"conflict":       true,
				"carried":        len(commits),
				"base_commit":    base,
				"worktree":       relPath,
				"conflict_files": conflict.Files,
				"detail":         clipOutput(conflict.Detail),
				"next_command":   "wp inspect " + handle(updated),
			})
		}
		fmt.Fprintf(a.stderr, "conflict while replaying %s onto %s\n", node.Short(), shortCommit(base))
		if len(conflict.Files) > 0 {
			fmt.Fprintf(a.stderr, "conflicted files: %s\n", strings.Join(conflict.Files, ", "))
		}
		return errf(CodeConflict, "replay of %s conflicts in %s", node.Short(),
			orNone(conflict.Files)).
			withHint("resolve it in %s, then wp verify %s", relPath, handle(node)).
			withCause(errors.New(conflict.Detail))
	}

	if _, err := s.ledger.Record(ledger.KindNodeReplayed, id, ledger.NodeReplayed{
		Commit: head, BaseCommit: base, Worktree: relPath, Attempt: carriedAttempts}); err != nil {
		return errf(CodeIO, "%v", err)
	}

	// A replayed patch is immediately re-checked: the parents changed, so the invariant has
	// to run against the new state.
	after, err := a.openStream(s.feature)
	if err != nil {
		return errf(CodeIO, "%v", err)
	}
	replayed, _ := after.graph.Get(id)
	res, err := a.runCheck(after, replayed, sandbox.Path, in.Duration("timeout", verifier.DefaultTimeout))
	if err != nil {
		return err
	}
	log := failureLog(res)
	attempt := 1
	if res.Failed() {
		attempt = replayed.Attempts + 1
	}
	if err := recordCheck(after, id, replayed, res, attempt, log); err != nil {
		return err
	}
	final, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := final.graph.Get(id)
	unblocked := newlyReady(after.graph, final.graph, id)

	if a.json {
		return a.emit("replay", map[string]any{
			"stream":       s.feature,
			"node":         nodeView(final, updated),
			"conflict":     false,
			"carried":      len(commits),
			"base_commit":  base,
			"commit":       head,
			"worktree":     relPath,
			"check":        checkDocument(res, log),
			"passed":       res.Passed(),
			"status":       string(final.graph.Status(updated)),
			"unblocked":    unblocked,
			"next_command": nextFor(final, updated),
		})
	}
	fmt.Fprintf(a.stdout, "%s %s\n", updated.Short(), final.graph.Status(updated))
	fmt.Fprintf(a.stderr, "replayed %d commit(s) of %s onto %s\n", len(commits), node.Short(), shortCommit(base))
	fmt.Fprintf(a.stderr, "%s  %s\n", node.Short(), res.Summary())
	if res.Failed() {
		fmt.Fprintf(a.stderr, "output tail:\n%s\n", indent(res.Tail(6)))
		return errf(CodeCheckFailed, "node %s invariant failed after the replay: %s", handle(node), res.Class).
			withHint("wp inspect %s --json, fix, then wp verify %s", handle(node), handle(node))
	}
	if len(unblocked) > 0 {
		fmt.Fprintf(a.stdout, "unblocked: %s\n", strings.Join(unblocked, ", "))
	}
	fmt.Fprintf(a.stdout, "next: %s\n", nextFor(final, updated))
	return nil
}

// replayable names what 'wp replay' is willing to move, and says why the rest is refused. The two
// refusals are different facts and must not share a message: "nothing to replay" is a node that has
// no patch to carry (it was never done, or a human holds it blocked), "no drift" is a node whose
// patch is fine and whose parents simply did not move - replaying that one would reset a snapshot
// for no reason and record a move that never happened.
func replayable(s *streamState, n *graph.Node) *wpError {
	switch status := s.graph.Status(n); status {
	case graph.StatusStale, graph.StatusRunning, graph.StatusHealing:
		// Invalidated work has a patch to carry, and a running attempt has a claim to release.
		return nil
	case graph.StatusVerified, graph.StatusReview:
		// Proven work moves only when the projection says its base drifted: a parent snapshot
		// changed after this node fixed its own. That is the case 'wp edit' could not express
		// without lying about the requirement, and a review gate must not trap the operator either.
		if s.graph.NeedsRebase(n) {
			return nil
		}
		return errf(CodeState, "node %s is %s and its parents have not moved: no drift to replay",
			handle(n), status).
			withHint("replaying it would rewrite a snapshot for nothing; wp inspect %s shows the base it stands on",
				handle(n))
	default:
		return errf(CodeState, "node %s is %s, nothing to replay", handle(n), status).
			withHint("wp replay carries an existing snapshot onto its parents' new state; wp next lists what is workable")
	}
}

// releaseRunning hands a wedged node back to the stream. The abandoned attempt is one recorded
// fact, the node comes back workable with the attempts it already spent, and with --clean the
// sandbox is removed and its branch put back on the base the parents produce. The branch and its
// objects survive either way: what ends is the claim, not the history.
func releaseRunning(a *app, s *streamState, ws *workspace.Workspace, node *graph.Node, base string, clean bool) error {
	id := node.ID
	// Read the claim out of the projection before releasing it: AbortNode clears the fields of a
	// discarded sandbox, and the records below have to name what was there.
	worktree, branch, commit := node.Worktree, node.Branch, node.Commit

	target, err := s.graph.AbortNode(id, clean)
	if err != nil {
		return errf(CodeState, "%v", err)
	}

	var cleaned []string
	var warnings []string
	if clean {
		sandbox := workspace.Sandbox{Branch: branch, BaseCommit: base}
		switch {
		case worktree == "":
			sandbox.Path = layout{root: a.root}.worktree(s.feature, id)
		case filepath.IsAbs(worktree):
			sandbox.Path = worktree
		default:
			sandbox.Path = filepath.Join(a.root, worktree)
		}
		if err := ws.CleanSandbox(sandbox); err != nil {
			return errf(CodeGit, "%v", err)
		}
		if worktree != "" {
			if _, err := s.ledger.Record(ledger.KindWorktreeRemoved, id,
				ledger.WorktreeRemoved{Worktree: worktree}); err != nil {
				warnings = append(warnings, fmt.Sprintf("the sandbox is gone but the journal rejected the record: %v", err))
			}
			cleaned = append(cleaned, a.rel(sandbox.Path))
		}
		if branch != "" {
			cleaned = append(cleaned, branch+" back on "+shortCommit(base))
		}
		if commit != "" {
			warnings = append(warnings, fmt.Sprintf(
				"the snapshot %.12s of %s is abandoned: it stays readable by id, the node no longer claims it",
				commit, handle(node)))
		}
	}

	if _, err := s.ledger.Record(ledger.KindNodeAborted, id, ledger.NodeAborted{
		Reason: "the running attempt was released by wp replay", Commit: commit,
		BaseCommit: node.BaseCommit, Discarded: clean}); err != nil {
		return errf(CodeIO, "cannot record the release: %v", err)
	}

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(id)
	view := nodeView(after, updated)
	next := nextFor(after, updated)

	if a.json {
		return a.emit("replay", map[string]any{
			"stream":       s.feature,
			"node":         view,
			"released":     true,
			"clean":        clean,
			"cleaned":      cleaned,
			"status":       string(after.graph.Status(updated)),
			"released_to":  string(target),
			"warnings":     warnings,
			"next_command": next,
		})
	}
	fmt.Fprintf(a.stdout, "%s  %s\n", handle(updated), after.graph.Status(updated))
	fmt.Fprint(a.stdout, "  released  the running attempt was abandoned, the node is workable again\n")
	if clean {
		fmt.Fprintf(a.stdout, "  sandbox   removed (%s)\n", strings.Join(cleaned, ", "))
	} else if updated.Worktree != "" {
		fmt.Fprintf(a.stdout, "  sandbox   kept at %s for whoever picks the node up\n", a.rel(filepath.Join(a.root, updated.Worktree)))
	}
	for _, warning := range warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", warning)
	}
	fmt.Fprintf(a.stdout, "\nnext: %s\n", next)
	return nil
}

// replayableCommits lists what the node contributed on its temporary branch.
func replayableCommits(ws *workspace.Workspace, node *graph.Node, branch string) ([]string, error) {
	if node.BaseCommit == "" || node.Commit == "" {
		return nil, nil
	}
	head, err := ws.BranchHead(branch)
	if err != nil {
		head = node.Commit
	}
	commits, err := ws.CommitsBetween(node.BaseCommit, head)
	if err != nil {
		// The old base may no longer be reachable from the branch after manual repair; fall
		// back to the recorded snapshot alone.
		return []string{node.Commit}, nil
	}
	return commits, nil
}

// parentOf names the commit a snapshot stands on, which is the one fact the base memory of a node
// has to match. A rootless or unreaded commit says "" and leaves the recorded memory alone.
func parentOf(ws *workspace.Workspace, path, commit string) string {
	if commit == "" {
		return ""
	}
	res, err := ws.Git().Run(nil, path, "rev-parse", "--verify", commit+"^")
	if err != nil || strings.TrimSpace(res.Out()) == "" {
		return ""
	}
	return strings.TrimSpace(res.Out())
}

// mustHead reads a sandbox tip, returning empty when git cannot answer.
func mustHead(ws *workspace.Workspace, path string) string {
	head, err := ws.HeadAt(path)
	if err != nil {
		return ""
	}
	return head
}

func orNone(files []string) string {
	if len(files) == 0 {
		return "the merged content"
	}
	return strings.Join(files, ", ")
}
