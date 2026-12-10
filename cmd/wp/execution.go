package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"uuid"

	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// Execution commands: wp next decides what an agent can do, wp start gives it an
// isolated directory built from exactly the state its dependencies produced.

// action names the command that moves a node forward, which is what an agent reads
// from wp next to decide what to do next.
func action(g *graph.Graph, n *graph.Node) string {
	switch g.Status(n) {
	case graph.StatusReady:
		return "start"
	case graph.StatusHealing:
		return "heal"
	case graph.StatusStale:
		if n.Worktree != "" {
			return "replay"
		}
		return "start"
	case graph.StatusRunning:
		return "verify"
	default:
		return "wait"
	}
}

// actionCommand renders the next step for a node.
func actionCommand(g *graph.Graph, n *graph.Node) string {
	switch action(g, n) {
	case "start":
		return "wp start " + handle(n)
	case "heal":
		return "wp inspect " + handle(n) + ", fix, then wp verify " + handle(n)
	case "replay":
		return "wp replay " + handle(n)
	case "verify":
		return "wp verify " + handle(n)
	default:
		return "wp status"
	}
}

// cmdNext lists the nodes an agent can take now, and the ones somebody else is holding open.
//
// Running nodes are reported rather than hidden: a worker that died leaves a sandbox claimed
// forever, and a supervisor that cannot see it cannot release it.
//
// Both sections hold node objects of one shape, so the loop an agent writes once against .running
// also reads .workable; the plain names it would type back are in .workable_handles. Each entry
// states the action, the command and the attempts still left, because deciding what to do is what
// this document is read for.
func cmdNext(a *app, in *invocation) error {
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	// The election gates the stream: two proved hypotheses of one step are a contradiction the
	// branch cannot take, and the work that follows would be built on whichever one the assembly
	// happened to pick. wp next and wp merge both refuse until wp pick has closed the family.
	if families := unresolvedFamilies(s); len(families) > 0 {
		return pickRefusal(s, families)
	}
	workable := s.graph.Workable()
	running := s.graph.Running()
	openStreams := a.openStreamsWhenMissing(s)

	if a.json {
		// ".workable" and ".nodes" are the same array of node objects: the first is the fact of the
		// graph, the second is this command's answer, and an agent must not have to guess which key
		// holds a node and which holds a handle. Scripts that only want the names read
		// ".workable_handles".
		nodes := workableNodes(s)
		outdated, _ := contractStatus(layout{root: a.root}.agents())
		return a.emit("next", map[string]any{
			// 'wp next --json' is the document an agent reads to decide what to do, so it has to
			// answer on its own: which work is open, how the graph counts out, what is already in
			// the index. A second call to 'wp status' for the same facts is where a script starts
			// mixing two snapshots of a stream that changed in between.
			"stream":           s.feature,
			"stream_source":    a.streamSource,
			"branch":           a.branchName(),
			"journal":          a.rel(s.path),
			"merged":           s.graph.Merged(),
			"base_commit":      s.graph.BaseCommit(),
			"node_count":       s.graph.Len(),
			"summary":          s.graph.Summary(),
			"counts":           s.graph.Counts(),
			"workable":         nodes,
			"workable_handles": workableHandles(s),
			"needs_rebase":     driftNodes(s),
			"unfinished":       unfinishedNodes(s),
			// The same applied object that wp status answers with. It used to be inlined here, on the
			// argument that each command states its own facts; what that bought was two shapes of one
			// fact, free to disagree.
			"applied":           appliedView(a, s),
			"count":             len(nodes),
			"nodes":             nodes,
			"running_count":     len(running),
			"running":           runningNodes(s, time.Now()),
			"needs_human":       needsHuman(s),
			"blocked":           blockedNodes(s),
			"contract":          agentsRevision(),
			"contract_outdated": outdated,
			"open_streams":      openStreams,
			"next_command":      nextHint(s),
		})
	}
	if outdated, note := contractStatus(layout{root: a.root}.agents()); outdated {
		a.warnContract(note)
	}
	a.warnOpenStreams(s.feature, openStreams)

	if len(workable) == 0 {
		human := needsHuman(s)
		for _, h := range human {
			fmt.Fprintf(a.stderr, "needs a human: %s (%s)\n", h.Handle, h.Reason)
		}
		fmt.Fprintf(a.stdout, "nothing to work on in stream %s: %s\n", s.feature, lastReason(s))
		printRunning(a.stdout, s, running)
		printDrift(a, s)
		return nil
	}

	for _, n := range workable {
		// One flat line per node: what it is, what state it is in, what to type next. The invariant
		// travels on the line only when the worker has not seen it yet (a fresh READY node); for
		// healing work the log matters more than the command, and it is one 'wp logs' away.
		line := handle(n) + " " + string(s.graph.Status(n)) + " " + n.Intent
		facts := []string{fmt.Sprintf("tries %d/%d, %d left", n.Attempts, graph.MaxAttempts, attemptsLeft(n))}
		if n.Worktree != "" {
			facts = append(facts, "sandbox "+s.appRel(n.Worktree))
		}
		if s.graph.Status(n) == graph.StatusReady && n.Invariant != "" {
			facts = append(facts, "invariant "+n.Invariant)
		}
		fmt.Fprintf(a.stdout, "%s  (%s)  next: %s\n", line, strings.Join(facts, ", "),
			actionCommand(s.graph, n))
	}
	fmt.Fprintf(a.stdout, "\n%d node(s) ready in stream %s\n", len(workable), s.feature)
	printRunning(a.stdout, s, running)
	printDrift(a, s)
	return nil
}

// printDrift states the work that is proved but no longer based on what its parents hold. It is
// the last section of 'wp next' on purpose: a drifted node is not the next thing to do, it is the
// reason the next thing will not merge.
func printDrift(a *app, s *streamState) {
	drift := s.graph.Drifted()
	if len(drift) == 0 {
		return
	}
	fmt.Fprintf(a.stderr, "needs a rebase (%d): the ground under these nodes moved after their snapshot - a parent's snapshot, or the edges above them\n", len(drift))
	for _, n := range drift {
		fmt.Fprintf(a.stderr, "%s %s %s  (drifted from %s)  next: wp replay %s\n",
			handle(n), s.graph.Status(n), n.Intent,
			strings.Join(handlesOfIDs(s, s.graph.DriftedParents(n)), ", "), handle(n))
	}
}

// printRunning states who holds a sandbox and how to take it back, so a wedged node is never
// an invisible deadlock.
func printRunning(w io.Writer, s *streamState, running []*graph.Node) {
	if len(running) == 0 {
		return
	}
	now := time.Now()
	fmt.Fprintf(w, "\nheld open by a running attempt (%d):\n", len(running))
	for _, n := range running {
		// One line, because a supervisor scans this to decide whether to take a node over: the
		// sandbox, the age and the release command are the whole decision.
		fmt.Fprintf(w, "%s RUNNING %s  (sandbox %s, started %s ago, snapshot %s)  release: wp replay %s --clean drops the sandbox\n",
			handle(n), n.Intent, orEmpty(n.Worktree, "not recorded"),
			orEmpty(elapsed(n, now), "unknown"), orEmpty(shortCommit(n.Commit), "none"), handle(n))
	}
}

// cmdStart creates (or returns) the isolated worktree of a node.
//
// In text mode stdout carries only the directory, so a caller can write
// cd "$(wp start a1b2c3d4)". Everything else goes to stderr.
func cmdStart(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp start needs exactly one node id").
			withHint("wp start <id>, see wp next")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	if ok, verr := ws.HasMergeTree(); verr == nil && !ok {
		return errf(CodeOldGit, "this git cannot combine parent snapshots").
			withHint("git %d.%d or newer is required for 'merge-tree --write-tree'", workspace.MinGit[0], workspace.MinGit[1])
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
	if !graph.Workable(status) && status != graph.StatusRunning {
		return errf(CodeState, "node %s is %s and cannot be started", handle(node), status).
			withHint("run 'wp next' to see what is workable now")
	}

	l := layout{root: a.root}
	parentSnapshots, err := s.parentSnapshots(node)
	if err != nil {
		return err
	}
	base, err := s.baseCommitFor(ws, node, parentSnapshots)
	if err != nil {
		return err
	}

	warnings := startWarnings(a, ws, s, node, base)

	target := workspace.Sandbox{
		Path:       l.worktree(s.feature, id),
		Branch:     workspace.BranchName(s.feature, node.Short()),
		BaseCommit: base,
	}
	sandbox, err := ws.Prepare(target)
	if err != nil {
		var conflict *workspace.MergeConflict
		if errors.As(err, &conflict) {
			return errf(CodeState, "%v", conflict).
				withHint("the parents of %s disagree; resolve them with wp edit or wp replay", handle(node)).
				withCause(errors.New(conflict.Detail))
		}
		return errf(CodeGit, "%v", err)
	}

	relPath := a.rel(sandbox.Path)
	// A reused sandbox was not moved: 'wp start' never drags a branch out from under a node, so the
	// parent snapshots the work is standing on are still the recorded base. Writing the freshly
	// computed one into the journal would claim a combination the sandbox does not have, and the
	// drift the node really holds would disappear from the graph - which is the difference between
	// telling the operator to replay now and letting 'wp merge' discover it as a conflict later.
	standing := base
	if sandbox.Reused && node.BaseCommit != "" && node.BaseCommit != base {
		standing = node.BaseCommit
		sandbox.BaseCommit = standing
	}
	unchanged := sandbox.Reused && node.Worktree == relPath && node.BaseCommit == base && status == graph.StatusRunning
	if !unchanged {
		if _, err := s.ledger.Record(ledger.KindNodeStarted, id, ledger.NodeStarted{
			Worktree:   relPath,
			BaseCommit: standing,
			Branch:     sandbox.Branch,
		}); err != nil {
			return errf(CodeIO, "the worktree exists but the journal rejected the record: %v", err)
		}
	}
	if sandbox.Reused {
		fmt.Fprintf(a.stderr, "reusing the existing sandbox of %s\n", handle(node))
	} else {
		fmt.Fprintf(a.stderr, "created sandbox for %s from %s\n", handle(node), shortCommit(base))
	}

	// Preparation happens once, on the way out of the door: a fresh worktree is a clean checkout,
	// and a project whose tools are not in git (node_modules, a .venv, a .env) is not usable until
	// something builds them. A hook that fails costs the run its exit code and nothing else - the
	// sandbox, the branch and the RUNNING claim all stay, because the agent can finish by hand what
	// the hook could not.
	cfg := a.loadConfig()
	env := a.sandboxEnv(cfg) // reading it here also says, once, when the env file is not there
	setup := a.runSetup(in, s, node, sandbox, cfg, env)
	setupWarning := setup.warning(handle(node))
	if setupWarning != "" {
		warnings = append(warnings, setupWarning)
	}
	view := nodeView(s, node)
	effective := status
	if after, aerr := a.openStream(s.feature); aerr == nil {
		if refreshed, ok := after.graph.Get(id); ok {
			// The node is read back from the journal, so what is reported describes the state on
			// disk rather than the state this command assumed.
			view, effective = nodeView(after, refreshed), after.graph.Status(refreshed)
		}
	}

	if a.json {
		_ = a.emit("start", map[string]any{
			"stream":   s.feature,
			"node":     view,
			"handle":   handle(node),
			"uuid":     id.String(),
			"sandbox":  sandboxView(a, sandbox, unchanged),
			"reused":   sandbox.Reused,
			"warnings": warnings,
			"setup":    setup.view(),
			"status":   view["status"],
		})
		return a.setupError(setup, handle(node), a.rel(sandbox.Path), string(effective))
	}
	fmt.Fprintln(a.stdout, sandbox.Path)
	a.reportSetupText(setup, handle(node), relPath, cfg)
	return a.setupError(setup, handle(node), relPath, string(effective))
}

// parentSnapshots collects the commits the parents of a node produced. A parent without
// a snapshot means the dependency has not been verified yet, so there is nothing to build
// on and the caller must be told which one.
func (s *streamState) parentSnapshots(node *graph.Node) ([]string, error) {
	var missing []string
	out := make([]string, 0, len(node.Parents))
	for _, parent := range s.graph.Parents(node) {
		if parent.Commit == "" {
			missing = append(missing, fmt.Sprintf("%s (%s)", parent.Short(), s.graph.Status(parent)))
			continue
		}
		out = append(out, parent.Commit)
	}
	if len(missing) > 0 {
		return nil, errf(CodeState, "node %s waits for %s", node.Short(), strings.Join(missing, ", ")).
			withHint("a node starts from the snapshots of its parents; verify them first with wp verify")
	}
	return out, nil
}

// baseCommitFor resolves the commit a sandbox must start from: the merge of the parent
// snapshots, or the base of the stream for a root node.
func (s *streamState) baseCommitFor(ws *workspace.Workspace, node *graph.Node, parents []string) (string, error) {
	fallback := s.graph.BaseCommit()
	if fallback == "" {
		head, err := ws.HeadCommit()
		if err != nil {
			if errors.Is(err, workspace.ErrUnborn) {
				return "", errf(CodeState, "the stream has no base commit and the repository has no commits yet").
					withHint("commit something before starting a node: a worktree needs a commit to check out")
			}
			return "", errf(CodeGit, "%v", err)
		}
		fallback = head
	}
	base, err := ws.BaseCommit(parents, fallback)
	if err != nil {
		var conflict *workspace.MergeConflict
		if errors.As(err, &conflict) {
			return "", errf(CodeState, "%v", conflict).
				withHint("parents of %s wrote the same lines; split the work with wp fork, or fix one parent with wp edit", handle(node)).
				withCause(errors.New(conflict.Detail))
		}
		return "", errf(CodeGit, "%v", err)
	}
	return base, nil
}

// startWarnings states the two surprises a sandbox can hide: uncommitted work in the
// developer tree, and a node patch that was built on an older base.
func startWarnings(a *app, ws *workspace.Workspace, s *streamState, node *graph.Node, base string) []string {
	var warnings []string
	if clean, err := ws.IsClean(); err == nil && !clean {
		warnings = append(warnings, "the working tree has uncommitted changes; the sandbox is built from commits, so they are not included")
		fmt.Fprintf(a.stderr, "warning: the working tree has uncommitted changes; the sandbox is built from %s only\n", shortCommit(base))
	}
	if node.BaseCommit != "" && node.BaseCommit != base {
		message := fmt.Sprintf("node %s was built on %s, the parents now point at %s: run 'wp replay %s' to move the patch",
			handle(node), shortCommit(node.BaseCommit), shortCommit(base), handle(node))
		warnings = append(warnings, message)
		fmt.Fprintf(a.stderr, "warning: %s\n", message)
	}
	return warnings
}

func sandboxView(a *app, sandbox workspace.Sandbox, unchanged bool) map[string]any {
	return map[string]any{
		"path":        sandbox.Path,
		"relative":    a.rel(sandbox.Path),
		"branch":      sandbox.Branch,
		"base_commit": sandbox.BaseCommit,
		"created":     !sandbox.Reused,
		"unchanged":   unchanged,
	}
}

func shortCommit(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	if commit == "" {
		return "nothing"
	}
	return commit
}

// unresolvedFamilies lists the fork families that hold two or more proved hypotheses: the XOR the
// election closes. A family is unresolved while no pick has retired the losers, and the root - the
// step under study - is not a hypothesis: only the forks are counted.
func unresolvedFamilies(s *streamState) []*graph.Node {
	seen := map[uuid.UUID]bool{}
	var out []*graph.Node
	for _, n := range s.graph.Nodes() {
		if n.ForkedFrom == uuid.Nil() {
			continue
		}
		root := s.graph.ForkRoot(n)
		if root == nil || seen[root.ID] {
			continue
		}
		proved := 0
		for _, v := range s.graph.Variants(root) {
			if v.ForkedFrom != uuid.Nil() && s.graph.Status(v) == graph.StatusVerified {
				proved++
			}
		}
		if proved >= 2 {
			seen[root.ID] = true
			out = append(out, root)
		}
	}
	return out
}

// pickRefusal is the one refusal the family earns: it names the families, the proved hypotheses
// inside them, and the command that closes them. Two proofs of one step cannot both proceed, and
// the stream says so instead of merging a contradiction.
func pickRefusal(s *streamState, families []*graph.Node) error {
	parts := make([]string, 0, len(families))
	for _, f := range families {
		proved := make([]string, 0, 2)
		for _, v := range s.graph.Variants(f) {
			if v.ForkedFrom != uuid.Nil() && s.graph.Status(v) == graph.StatusVerified {
				proved = append(proved, handle(v))
			}
		}
		parts = append(parts, fmt.Sprintf("family %s: %s", handle(f), strings.Join(proved, ", ")))
	}
	return errf(CodeState, "fork families hold two proved hypotheses of one step: %s",
		strings.Join(parts, "; ")).
		withHint("wp pick <handle> elects the winner and retires the rest; two proofs of one step cannot both proceed")
}
