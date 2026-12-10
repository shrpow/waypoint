package main

import (
	"fmt"
	"os"
	"strings"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
	"waypoint/internal/workspace"
)

// Verification commands: wp verify freezes a snapshot and runs the invariant of a node,
// wp inspect hands the failure to an agent, wp approve closes a review gate.

// cmdVerify snapshots the sandbox and runs the node invariant.
//
// The order follows the spec: record what the node changed, then check it. The snapshot is
// what makes a patch replayable later, and a check that ran against uncommitted work would
// not describe the recorded change.
func cmdVerify(a *app, in *invocation) error {
	// --dry-run is 'wp check' under the verb that already means "prove this": one invariant, two
	// effects. The record it writes is still CHECK_RAN - deliberately without consequence - so the
	// journals of previous releases replay unchanged and a reader can still tell a proof from a run.
	if in.Bool("dry-run") {
		return proveInvariant(a, in)
	}
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp verify needs exactly one node id").
			withHint("wp verify <id>, see wp next")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if _, err := a.repo(); err != nil {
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
	recheck := in.Bool("recheck")
	if err := verifiable(s.graph, node, recheck); err != nil {
		return err
	}
	// A snapshot that stands on a base which has moved cannot be proved by running the invariant in
	// the sandbox that was built from it: the command would exit 0 about a tree the graph no longer
	// believes is the node's ground, and the node would come back VERIFIED on evidence from the wrong
	// parents. This is how a stream ended up with a node verified against a stale sandbox, and the
	// way through is not a flag - it is the replay that moves the patch first.
	worktree, err := a.sandboxOf(node)
	if err != nil {
		return err
	}
	// The guard asks git rather than a status field, because two states look identical in the journal
	// and mean opposite things in the terminal. A node mid-replay has a sandbox that already carries
	// the ground its parents produce - the operator is resolving a conflict in it, and the conflict
	// hint sent them there on purpose. A node that was simply left on an old sandbox does not carry
	// it, and no run inside that tree is evidence about the new one.
	if node.Commit != "" && s.graph.NeedsRebase(node) {
		stale := true
		if snapshots, serr := s.parentSnapshots(node); serr == nil {
			if want, werr := s.baseCommitFor(a.ws, node, snapshots); werr == nil {
				if have := mustHead(a.ws, worktree); have != "" {
					stale = !a.ws.ContainsCommit(want, have)
				}
			}
		}
		if stale {
			return errf(CodeState, "node %s stands on a base that moved since its snapshot", handle(node)).
				withHint("wp replay %s carries the patch onto the parents as they are now; wp verify %s "+
					"then proves the moved work", handle(node), handle(node)).
				withNote("the sandbox does not carry the snapshots of %s",
					strings.Join(handlesOfIDs(s, s.graph.DriftedParents(node)), ", "))
		}
	}

	// The scope guard runs before anything is recorded. A node that stepped outside the paths it
	// declared has not proved the change it promised, and taking a snapshot of the stray file is how
	// junk reaches 'wp merge' - where the only way back used to be to delete and re-plan the node.
	// The violation costs an attempt, because it is a failed attempt and not a question: the node
	// goes to HEALING with the offending paths named, and a node that cannot stay inside its scope
	// after the budget is spent goes to BLOCKED, to a human.
	if len(node.Touches) > 0 {
		outside, merr := a.ws.PathsOutsideMask(worktree, node.BaseCommit, node.Touches)
		if merr != nil {
			return errf(CodeGit, "%v", merr)
		}
		if len(outside) > 0 {
			return a.outOfScope(s, node, outside)
		}
	}

	// Snapshot: a node branch stays "base + one commit", so a healing retry amends the existing
	// snapshot instead of piling up, and the diff of the node keeps its size. The word that matters
	// is *its*: a replay that conflicted reset the branch onto a new base, and the tip there is the
	// parent's commit. Amending that would rewrite the parent on this branch and detach the node's
	// delta from the ground it stands on.
	ws := a.ws
	changed, err := ws.HasChanges(worktree)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	attempt := node.Attempts + 1
	snapshot := node.Commit
	amended := node.Commit != "" && mustHead(ws, worktree) == node.Commit
	if changed || node.Commit == "" {
		label := "snapshot"
		if recheck {
			// The attempt number does not move on a successful recheck, so the branch commit message
			// is what tells the two records apart in 'wp inspect'.
			label = "recheck"
		}
		message := fmt.Sprintf("wp(%s/%s): %s attempt %d", s.feature, node.Short(), label, attempt)
		commit, serr := ws.Snapshot(worktree, message, amended)
		if serr != nil {
			return errf(CodeGit, "%v", serr)
		}
		if commit != node.Commit {
			snapshot = commit
			// The size of a snapshot is cheapest to know at the moment it exists.
			files, ferr := ws.PathsBetween(node.BaseCommit, commit)
			if _, rerr := s.ledger.Record(ledger.KindNodeCommitted, id, ledger.NodeCommitted{
				Commit: commit, Amended: amended, Message: message,
				BaseCommit: parentOf(ws, worktree, commit),
				Files:      files, HasSize: ferr == nil && node.BaseCommit != ""}); rerr != nil {
				return errf(CodeIO, "the snapshot exists but the journal rejected it: %v", rerr)
			}
		}
	} else {
		fmt.Fprintf(a.stderr, "no new changes in the sandbox, re-running the invariant\n")
	}

	// The run and the record are the same two steps every other command that runs an invariant
	// goes through (runCheck + recordCheck); only the snapshot above is cmdVerify's own business.
	res, err := a.runCheck(s, node, worktree, in.Duration("timeout", verifier.DefaultTimeout))
	if err != nil {
		return err
	}
	log := failureLog(res)
	if err := recordCheck(s, id, node, res, attempt, log); err != nil {
		return err
	}

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(id)
	status := after.graph.Status(updated)
	unblocked := newlyReady(s.graph, after.graph, id)
	failed := res.Failed()

	if a.json {
		_ = a.emit("verify", map[string]any{
			"stream":        s.feature,
			"node":          nodeView(after, updated),
			"passed":        !failed,
			"status":        string(status),
			"attempts":      updated.Attempts,
			"attempts_left": attemptsLeft(updated),
			"snapshot":      snapshot,
			"amended":       amended,
			"check":         checkDocument(res, log),
			"unblocked":     unblocked,
			"next_command":  nextFor(after, updated),
		})
	} else {
		fmt.Fprintf(a.stderr, "%s  %s\n", node.Short(), res.Summary())
		if len(unblocked) > 0 {
			fmt.Fprintf(a.stderr, "unblocked by this run: %s\n", strings.Join(unblocked, ", "))
		}
		if failed {
			fmt.Fprintf(a.stderr, "output tail:\n%s\n", indent(res.Tail(6)))
		}
		fmt.Fprintf(a.stdout, "%s %s\n", node.Short(), status)
	}

	if failed {
		message := fmt.Sprintf("node %s invariant failed on attempt %d: %s", node.Short(), attempt, res.Class)
		hint := fmt.Sprintf("wp inspect %s --json, fix the code in the sandbox, then wp verify %s again", handle(node), handle(node))
		switch status {
		case graph.StatusBlocked:
			message = fmt.Sprintf("node %s is BLOCKED after %d attempts", handle(node), updated.Attempts)
			hint = "a human takes over: wp inspect, fix, wp verify"
		case graph.StatusReview:
			message, hint = "", ""
		}
		// A human may re-run a blocked node on purpose, so the spent budget can exceed the
		// automatic healing limit. What is left is never negative: there is nothing to be left.
		state := fmt.Sprintf("status %s, attempts left %d", status, attemptsLeft(updated))
		if message == "" {
			if !a.json {
				fmt.Fprintf(a.stderr, "%s\n", state)
			}
			return nil
		}
		// The state of the node belongs under the failure that produced it, not above it.
		if a.json {
			return errf(CodeCheckFailed, "%s", message).withHint("%s", hint)
		}
		return errf(CodeCheckFailed, "%s", message).withHint("%s", hint).withNote("%s", state)
	}

	if !a.json {
		if len(unblocked) > 0 {
			fmt.Fprintf(a.stdout, "unblocked: %s\n", strings.Join(unblocked, ", "))
		}
		if status == graph.StatusReview {
			fmt.Fprintf(a.stdout, "waiting for a human: wp approve %s\n", handle(node))
		} else {
			fmt.Fprintf(a.stdout, "next: %s\n", nextFor(after, updated))
		}
	}
	return nil
}

// runCheck executes the invariant of a node inside its sandbox. The output is mirrored to
// stderr in human mode only, so --json keeps stdout and stderr machine readable.
func (a *app) runCheck(s *streamState, node *graph.Node, worktree string, timeout time.Duration) (verifier.Result, error) {
	inv := verifier.Invariant{
		Stream:   s.feature,
		Node:     node.ID,
		Branch:   node.Branch,
		Worktree: worktree,
		Command:  node.Invariant,
		Timeout:  timeout,
		// The project's env file reaches the invariant here: a clean worktree has no .env, and a
		// check that reads configuration from the environment would otherwise fail for a reason that
		// belongs to the sandbox and not to the node.
		ExtraEnv: a.invariantEnv(),
	}
	if !a.json {
		inv.Mirror = a.stderr // a human watching a long check wants to see it run
	}
	res, err := verifier.New(verifier.Shell{}).Run(inv)
	if err != nil {
		return verifier.Result{}, errf(CodeState, "%v", err)
	}
	return res, nil
}

// recordCheck writes the outcome of one run. The attempt number is the journal's, and the
// graph turns it into HEALING or BLOCKED.
func recordCheck(s *streamState, id uuid.UUID, node *graph.Node, res verifier.Result, attempt int, log string) error {
	if res.Passed() {
		if _, err := s.ledger.Record(ledger.KindCheckPassed, id, ledger.CheckPassed{
			Cmd: node.Invariant, DurationMS: res.Duration.Milliseconds()}); err != nil {
			return errf(CodeIO, "the check passed but the journal rejected the record: %v", err)
		}
		return nil
	}
	if _, err := s.ledger.Record(ledger.KindCheckFailed, id, ledger.CheckFailed{
		Cmd: node.Invariant, Attempt: attempt, ExitCode: res.ExitCode,
		DurationMS: res.Duration.Milliseconds(),
		TimedOut:   res.Class == verifier.TimedOut, Log: log}); err != nil {
		return errf(CodeIO, "the check failed but the journal rejected the record: %v", err)
	}
	return nil
}

// checkDocument is the JSON shape of one invariant run.
func checkDocument(res verifier.Result, log string) map[string]any {
	return map[string]any{
		"cmd":         res.Command,
		"class":       res.Class.String(),
		"exit_code":   res.ExitCode,
		"duration_ms": res.Duration.Milliseconds(),
		"timed_out":   res.Class == verifier.TimedOut,
		"log":         log,
	}
}

// outOfScope refuses a node whose change crosses its declared paths. Nothing was snapshotted and
// nothing will merge: what is recorded is the failed attempt and the list an agent acts on.
func (a *app) outOfScope(s *streamState, node *graph.Node, outside []string) error {
	joined := strings.Join(outside, ", ")
	message := fmt.Sprintf("touched files outside allowed glob: %s", joined)
	if _, err := s.ledger.Record(ledger.KindCheckFailed, node.ID, ledger.CheckFailed{
		Cmd:     node.Invariant,
		Attempt: node.Attempts + 1,
		Log: ledger.CapLog(message + "\n\nthe node declared --touches " +
			strings.Join(node.Touches, " ") + "\nremove these paths from the sandbox, or widen the node:" +
			" a change that must touch them is a second node\n\n$ wp verify " + handle(node)),
	}); err != nil {
		return errf(CodeIO, "the scope was refused but the journal rejected the record: %v", err)
	}

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(node.ID)
	status := after.graph.Status(updated)
	left := attemptsLeft(updated)

	if a.json {
		_ = a.emit("verify", map[string]any{
			"stream":        s.feature,
			"node":          nodeView(after, updated),
			"passed":        false,
			"status":        string(status),
			"attempts":      updated.Attempts,
			"attempts_left": left,
			"outside_scope": outside,
			"snapshot":      updated.Commit,
			"check": map[string]any{
				"cmd": node.Invariant, "class": "outside_scope", "exit_code": 0,
				"duration_ms": 0, "log": message,
			},
			"next_command": nextFor(after, updated),
		})
	} else {
		fmt.Fprintf(a.stdout, "%s %s\n", updated.Short(), status)
	}
	hint := fmt.Sprintf("remove them from %s and run wp verify %s again, or plan the extra path as its own node",
		a.rel(node.Worktree), handle(node))
	if status == graph.StatusBlocked {
		hint = "a human takes over: wp inspect " + handle(node) + " shows the paths that were touched"
	}
	return errf(CodeCheckFailed, "node %s changed files outside its scope: %s", handle(node), joined).
		withHint("%s", hint).
		withNote("status %s, attempts left %d, no snapshot was taken", status, left)
}

// verifiable guards which states may be checked. A node without a sandbox has nothing to
// snapshot, and a node in REVIEW is already green and waiting for a person.
//
// recheck opens the second door. A person looked at a REVIEW node, asked for one line to change,
// and the code in the sandbox no longer matches the snapshot they are about to approve - so the
// approval would be a lie about the work. A recheck re-snapshots and re-proves the node, leaves its
// status where it was, and spends no attempt, which is what keeps it unusable as a way to shop for
// a green run: that is what a plain verify is for, and it pays for a failure.
func verifiable(g *graph.Graph, n *graph.Node, recheck bool) *wpError {
	status := g.Status(n)
	if recheck {
		switch status {
		case graph.StatusReview, graph.StatusVerified:
			if n.Commit == "" {
				return errf(CodeState, "node %s is %s without a snapshot to recheck", handle(n), status)
			}
			return nil
		}
		return errf(CodeState, "node %s is %s: --recheck re-proves work that was already accepted",
			handle(n), status).
			withHint("wp verify %s runs the invariant and counts an attempt; wp next lists what needs it",
				handle(n))
	}
	switch status {
	case graph.StatusPending, graph.StatusReady:
		return errf(CodeState, "node %s has no sandbox yet (%s)", handle(n), status).
			withHint("wp start %s", handle(n))
	case graph.StatusReview:
		return errf(CodeState, "node %s passed its invariant and waits for approval", handle(n)).
			withHint("wp approve %s, or wp verify %s --recheck after a small fix, "+
				"or wp edit %s --no-review to close the gate", handle(n), handle(n), handle(n))
	case graph.StatusVerified:
		if n.Commit == "" {
			return errf(CodeState, "node %s is VERIFIED without a snapshot", handle(n))
		}
	}
	return nil
}

// sandboxOf resolves the recorded sandbox path of a node and checks it is still there.
func (a *app) sandboxOf(node *graph.Node) (string, error) {
	if node.Worktree == "" {
		return "", errf(CodeState, "node %s has no sandbox recorded", handle(node)).
			withHint("wp start %s", handle(node))
	}
	path := a.sandboxPath(node)
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", errf(CodeState, "the sandbox directory of %s is missing", node.Short()).
			withHint("wp start %s recreates it on the same branch, keeping the snapshot", handle(node))
	}
	return path, nil
}

// failureLog is what an agent reads to heal the node: the captured output plus a line that
// states what happened when the command produced nothing.
func failureLog(res verifier.Result) string {
	if res.Passed() {
		return ""
	}
	// Result.Log already states what ran when nothing else did; this layer adds the reason wp knows
	// and the executor could not: a deadline that passed, a process that never started.
	out := res.Log()
	switch res.Class {
	case verifier.TimedOut:
		out += fmt.Sprintf("\nwp: the invariant exceeded its %s deadline and its process group was killed",
			res.Duration.Round(time.Second))
	case verifier.NotRun:
		out = "wp: the invariant could not be started: " + res.ErrMessage
	}
	return ledger.CapLog(out)
}

// newlyReady lists the children a finished node just unblocked, as handles.
func newlyReady(before, after *graph.Graph, id uuid.UUID) []string {
	parent, ok := before.Get(id)
	if !ok {
		return nil
	}
	var out []string
	for _, child := range parent.Children {
		beforeNode, ok1 := before.Get(child)
		afterNode, ok2 := after.Get(child)
		if !ok1 || !ok2 {
			continue
		}
		if before.Status(beforeNode) != graph.StatusReady && after.Status(afterNode) == graph.StatusReady {
			out = append(out, afterNode.Short())
		}
	}
	return out
}

// nextFor words the step that follows a status change.
func nextFor(s *streamState, n *graph.Node) string {
	switch s.graph.Status(n) {
	case graph.StatusVerified:
		if len(s.graph.Pending()) == 0 {
			return "wp merge"
		}
		return "wp next"
	case graph.StatusReview:
		return "wp approve " + handle(n)
	case graph.StatusBlocked:
		return "a human must take over: wp inspect " + handle(n)
	default:
		return actionCommand(s.graph, n)
	}
}

// cmdInspect prints the whole history of a node: intent, invariant, snapshots, check runs, the
// counted diff against its base and the log of the last failure. The patch itself is opt-in with
// --diff, because the node's context window is the resource this command has to protect.
func cmdInspect(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp inspect needs exactly one node id").
			withHint("wp inspect <id> --json")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	// A node id that answers "no node matches" on a branch with no journal is the most confusing
	// message in the tool. Say where the plans are before the refusal, and only in text mode: a
	// --json failure is one object on stderr, and prose would break the reader that expects it.
	if !a.json {
		a.warnOpenStreams(s.feature, a.openStreamsWhenMissing(s))
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}

	records, err := s.ledger.ReplayAll()
	if err != nil {
		return errf(CodeJournal, "%v", err)
	}
	history := nodeHistory(s, records, id)

	// The same filter decides what is shown and what is counted, so the stat cannot disagree with
	// the patch that --diff hands over.
	opts := workspace.DiffOptions{Exclude: in.Strings("exclude")}
	// The patch is the resource this command protects: one vendored file is 400+ lines of an
	// agent's context for three numbers. The counted form is the default, so the text of the diff
	// costs an explicit --diff. --stat stays accepted and now names the default.
	wantPatch := in.Bool("diff")

	var diffStat, diff string
	var diffErr string
	var diffBytes int
	var counts workspace.DiffSummary
	worktree := ""
	if node.Worktree != "" {
		worktree = a.sandboxPath(node)
	}
	// The sandbox is the best view of a node, because it also holds work that was never
	// committed - but it is disposable. After a merge, or after wp replay --clean, the recorded
	// base and snapshot still describe exactly what the node changed, so the diff falls back to
	// those objects instead of coming back empty.
	diffSource := ""
	switch {
	case node.BaseCommit != "" && worktree != "" && dirExists(worktree):
		diffSource = "worktree"
	case node.BaseCommit != "" && node.Commit != "":
		diffSource = "snapshot"
	}

	// One view of the node, two places to read it from: the same three git calls, only the
	// receiver differs, so a snapshot view cannot drift from the live one.
	var statFn, patchFn func() (string, error)
	var numFn func() (workspace.DiffSummary, error)
	switch diffSource {
	case "worktree":
		statFn = func() (string, error) { return ws.DiffStat(worktree, node.BaseCommit, opts) }
		numFn = func() (workspace.DiffSummary, error) { return ws.NumStat(worktree, node.BaseCommit, opts) }
		patchFn = func() (string, error) { return ws.Diff(worktree, node.BaseCommit, opts) }
	case "snapshot":
		statFn = func() (string, error) { return ws.DiffStatBetween(node.BaseCommit, node.Commit, opts) }
		numFn = func() (workspace.DiffSummary, error) { return ws.NumStatBetween(node.BaseCommit, node.Commit, opts) }
		patchFn = func() (string, error) { return ws.DiffPatchBetween(node.BaseCommit, node.Commit, opts) }
	}

	if diffSource != "" {
		if stat, derr := statFn(); derr == nil {
			diffStat = stat
		} else {
			diffErr = derr.Error()
		}
		if measured, derr := numFn(); derr == nil {
			counts = measured
		} else if diffErr == "" {
			diffErr = derr.Error()
		}
		// The size of the whole patch is measured in both modes - "full patch: 412 KB" has to
		// come from somewhere - but its text is kept only when the caller asked for it.
		if full, derr := patchFn(); derr == nil {
			diffBytes = len(full)
			if wantPatch {
				diff = full
			}
		} else if diffErr == "" {
			diffErr = derr.Error()
		}
	}

	if a.json {
		view := nodeView(s, node)
		view["history"] = history
		view["diff_stat"] = diffStat
		view["diff"] = diff
		view["diff_files"] = diffRows(counts)
		// A patch that is shown is never clipped, and a patch that is not shown is not partial,
		// it is withheld: diff == "" with diff_bytes > 0 says so. The key is here so a caller
		// reads one flag instead of inferring it.
		view["diff_truncated"] = diff != "" && len(diff) != diffBytes
		view["diff_source"] = diffSource
		view["diff_bytes"] = diffBytes
		view["diff_numstat"] = counts.Entries
		view["diff_summary"] = map[string]any{
			"files": counts.Files, "additions": counts.Additions,
			"deletions": counts.Deletions, "binary": counts.Binary, "lines": counts.Lines(),
		}
		view["excluded"] = opts.Excluded()
		view["config"] = nodeConfig()
		view["unblocked"] = childrenHandles(s, node)
		view["files"] = changedFiles(diffStat)
		if diffErr != "" {
			view["diff_error"] = diffErr
		}
		return a.emit("inspect", map[string]any{
			"stream":       s.feature,
			"node":         view,
			"records":      len(records),
			"next_command": nextFor(s, node),
		})
	}

	// The first line is the row every other report prints, so a reader who came from 'wp status'
	// recognises the node before the detail starts.
	fmt.Fprintln(a.stdout, nodeRow(s, node))
	if node.Alias != "" {
		fmt.Fprintf(a.stdout, "id %s\n", node.ID)
	}
	fmt.Fprintf(a.stdout, "invariant %s\n", node.Invariant)
	fmt.Fprintf(a.stdout, "stream %s", s.feature)
	if branch := a.branchName(); branch != "" && branch != s.feature {
		fmt.Fprintf(a.stdout, " (branch %s)", branch)
	}
	fmt.Fprintln(a.stdout)
	fmt.Fprintf(a.stdout, "attempts %d/%d\n", node.Attempts, graph.MaxAttempts)
	fmt.Fprintf(a.stdout, "timeout %s (verifier default; --timeout overrides it per run)\n", verifier.DefaultTimeout)
	if node.Branch != "" {
		fmt.Fprintf(a.stdout, "branch %s\n", node.Branch)
	}
	if worktree != "" {
		fmt.Fprintf(a.stdout, "worktree %s\n", a.rel(worktree))
	}
	if node.BaseCommit != "" {
		fmt.Fprintf(a.stdout, "base %s\n", shortCommit(node.BaseCommit))
	}
	if node.Commit != "" {
		fmt.Fprintf(a.stdout, "snapshot %s\n", shortCommit(node.Commit))
	}
	if len(node.Parents) > 0 {
		fmt.Fprintf(a.stdout, "after %s\n", shortList(s, node.Parents))
	}
	if kids := childrenHandles(s, node); len(kids) > 0 {
		fmt.Fprintf(a.stdout, "blocks %s\n", strings.Join(kids, ", "))
	}
	if len(opts.Excluded()) > 0 {
		fmt.Fprintf(a.stdout, "excluded %s\n", strings.Join(opts.Excluded(), ", "))
	}
	// One label for both views, so the provenance of the numbers survives the sandbox.
	label := "diff vs base"
	if diffSource == "snapshot" {
		label = fmt.Sprintf("diff vs base, from the snapshot %.12s (the sandbox is gone)", node.Commit)
	}
	// The counted change opens both modes: one line per file, then the totals. It is what an agent
	// reads most, and the only view a 400-line vendored file cannot crowd out.
	if in.Bool("stat") || counts.Files > 0 || diffStat != "" {
		fmt.Fprint(a.stdout, "\nchange size: "+label+"\n"+indent(formatNumStat(counts)))
	}
	switch {
	case wantPatch && diffSource == "":
		// Nothing was snapshotted, so there is no patch to print and no size to promise.
	case wantPatch && diffErr != "" && diff == "":
		fmt.Fprintf(a.stdout, "\ndiff unavailable: %s\n", diffErr)
	case wantPatch:
		// The patch itself, whole and filtered only by --exclude, as the JSON view carries it.
		if diff == "" {
			fmt.Fprint(a.stdout, "\n"+label+":\n  (no change)\n")
		} else {
			fmt.Fprint(a.stdout, "\n"+label+":\n"+indent(diff))
		}
	case diffBytes > 0:
		// The default prices the patch instead of printing it.
		fmt.Fprintf(a.stdout, "\nfull patch: %s, use --diff\n", formatPatchBytes(diffBytes))
	case diffErr != "":
		fmt.Fprintf(a.stdout, "\ndiff unavailable: %s\n", diffErr)
	}
	if node.Log != "" {
		fmt.Fprint(a.stdout, "\nlast failing output:\n"+indent(node.Log))
	} else {
		fmt.Fprint(a.stdout, "\nno recorded failure\n")
	}
	fmt.Fprint(a.stdout, "\nhistory:\n")
	// The rows repeat the journal grammar of 'wp history' on purpose: the same line a reader found
	// there is the line they read here, handle included, so the two reports can be quoted alike.
	for _, h := range history {
		target := stringOf(h["handle"])
		if target == "" || target == "<nil>" {
			target = "-"
		}
		fmt.Fprintf(a.stdout, "seq %v %s %s %s %s\n", h["seq"], clockOf(h["ts"]), stringOf(h["type"]),
			target, strings.TrimRight(stringOf(h["detail"]), " \t"))
	}
	fmt.Fprintf(a.stdout, "\nnext: %s\n", nextFor(s, node))
	return nil
}

// cmdApprove closes a review gate.
func cmdApprove(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp approve needs exactly one node id")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if _, err := a.repo(); err != nil {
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
	if status := s.graph.Status(node); status != graph.StatusReview {
		return errf(CodeState, "node %s is %s, nothing to approve", node.Short(), status).
			withHint("wp next lists nodes that need work; a REVIEW node appears after a passing invariant")
	}
	if _, err := s.ledger.Record(ledger.KindNodeApproved, id, ledger.NodeApproved{Commit: node.Commit}); err != nil {
		return errf(CodeIO, "cannot record the approval: %v", err)
	}
	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(id)
	unblocked := newlyReady(s.graph, after.graph, id)

	if a.json {
		return a.emit("approve", map[string]any{
			"stream":       s.feature,
			"node":         nodeView(after, updated),
			"status":       string(after.graph.Status(updated)),
			"unblocked":    unblocked,
			"next_command": nextFor(after, updated),
		})
	}
	fmt.Fprintf(a.stdout, "%s %s\n", updated.Short(), after.graph.Status(updated))
	if len(unblocked) > 0 {
		fmt.Fprintf(a.stdout, "unblocked: %s\n", strings.Join(unblocked, ", "))
	}
	fmt.Fprintf(a.stdout, "next: %s\n", nextFor(after, updated))
	return nil
}

// nodeHistory renders the records of one node for wp inspect. The rows repeat the journal grammar
// of 'wp history' on purpose - the same words, the same handle - so a line found in one report is
// the line a reader looks for in the other; the clock time is added for a reader paging through a
// running node's day.
func nodeHistory(s *streamState, records []ledger.Event, id uuid.UUID) []map[string]any {
	out := make([]map[string]any, 0, 8)
	for _, rec := range records {
		if rec.Node != id {
			continue
		}
		target := ""
		if n, ok := s.graph.Get(rec.Node); ok {
			target = handle(n)
		}
		out = append(out, map[string]any{
			"seq":      rec.Seq,
			"ts":       timestamp(rec.TS),
			"type":     string(rec.Kind),
			"handle":   target,
			"detail":   eventDetail(rec),
			"duration": rec.TS.Format("15:04:05"),
		})
	}
	return out
}

// millis formats a stored duration, keeping sub-millisecond runs readable.
func millis(ms int64) string {
	if ms == 0 {
		return "<1ms"
	}
	return fmt.Sprintf("%dms", ms)
}

func optionalChange(intent, invariant *string) string {
	var parts []string
	if intent != nil {
		parts = append(parts, "intent -> "+*intent)
	}
	if invariant != nil {
		parts = append(parts, "invariant -> "+*invariant)
	}
	return strings.Join(parts, "; ")
}

func firstLineOf(log string) string {
	log = strings.TrimSpace(log)
	if idx := strings.IndexByte(log, '\n'); idx > 0 {
		log = log[:idx]
	}
	if len(log) > 120 {
		log = log[:120] + "..."
	}
	return log
}

func childrenHandles(s *streamState, n *graph.Node) []string {
	out := make([]string, 0, len(n.Children))
	for _, child := range s.graph.Children(n) {
		out = append(out, child.Short())
	}
	return out
}

// dirExists reports whether a path is still a directory on disk.
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// nodeConfig is the block an agent reads to know the bounds wp applies to a node. The values are
// constants of the tool, so a supervisor never has to guess them.
func nodeConfig() map[string]any {
	return map[string]any{
		"verify_timeout":   verifier.DefaultTimeout.String(),
		"verify_timeout_s": int64(verifier.DefaultTimeout / time.Second),
		"max_attempts":     graph.MaxAttempts,
		"log_bytes":        ledger.MaxLogBytes,
	}
}

// diffRows is the stat block as data: the rows the human output prints, so an agent can read the
// shape of a change - which files, how many lines, was it binary - without paying for its text.
func diffRows(summary workspace.DiffSummary) []map[string]any {
	rows := make([]map[string]any, 0, len(summary.Entries))
	for _, file := range summary.Entries {
		row := map[string]any{
			"path": file.Path, "added": file.Added,
			"deleted": file.Deleted, "binary": file.Binary,
		}
		if file.RenamedFrom != "" {
			row["renamed_from"] = file.RenamedFrom
		}
		rows = append(rows, row)
	}
	return rows
}

// formatPatchBytes says how big the withheld patch is, in the units a caller plans a context
// window against. One decimal only while it still means something: "412 KB", not "412.0 KB".
func formatPatchBytes(n int) string {
	const kib, mib = 1024, 1024 * 1024
	switch {
	case n < kib:
		return fmt.Sprintf("%d B", n)
	case n < mib:
		return fmt.Sprintf("%s KB", trimByteFraction(float64(n)/kib))
	default:
		return fmt.Sprintf("%s MB", trimByteFraction(float64(n)/mib))
	}
}

// trimByteFraction keeps one decimal for a small count and drops the ".0" nobody reads.
func trimByteFraction(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

// formatNumStat renders a counted diff: one line per file, then the totals.
func formatNumStat(summary workspace.DiffSummary) string {
	var b strings.Builder
	for _, file := range summary.Entries {
		switch {
		case file.Binary:
			fmt.Fprintf(&b, "  %s  binary\n", file.Path)
		case file.RenamedFrom != "":
			fmt.Fprintf(&b, "  %s  +%d -%d  (from %s)\n", file.Path, file.Added, file.Deleted, file.RenamedFrom)
		default:
			fmt.Fprintf(&b, "  %s  +%d -%d\n", file.Path, file.Added, file.Deleted)
		}
	}
	fmt.Fprintf(&b, "%d file(s), +%d -%d, %d line(s) touched", summary.Files, summary.Additions, summary.Deletions, summary.Lines())
	if summary.Binary > 0 {
		fmt.Fprintf(&b, ", %d binary", summary.Binary)
	}
	fmt.Fprint(&b, "\n")
	return b.String()
}

// changedFiles pulls path names out of a diff --stat block.
func changedFiles(stat string) []string {
	var out []string
	for _, line := range strings.Split(stat, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "changed") {
			continue
		}
		fields := strings.SplitN(line, "|", 2)
		if len(fields) != 2 {
			continue
		}
		out = append(out, strings.TrimSpace(fields[0]))
	}
	return out
}

// clipOutput keeps a captured block within the same bound as a journal log. It is for output the
// tool cannot show in full - git's own conflict text - not for node patches: the size of a patch
// is controlled by --stat and --exclude, and an unfiltered diff is returned whole.
func clipOutput(s string) string {
	if len(s) <= verifier.MaxOutputBytes {
		return s
	}
	return verifier.CapOutput(s)
}

func indent(block string) string {
	lines := strings.Split(strings.TrimRight(block, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n") + "\n"
}
