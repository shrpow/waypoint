package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"uuid"

	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// cmdRm takes a node out of the graph: the atom somebody added by mistake, the experiment a
// fork made obsolete, the branch of the stream that will never be worked on.
//
// Removal is one recorded fact per node, leaves first, so the journal still explains the graph
// it projects. Sandboxes and temporary branches are wp's own resources and go with the node;
// nothing outside .waypoint/ is touched.
//
// --dry-run answers the question the cascade makes urgent - "what would this remove" - and writes
// nothing at all: no record, no worktree removal, no branch moved. It is answered even where the
// removal would be refused, because a preview you can only read afterwards is no preview.
func cmdRm(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp rm needs exactly one node id").
			withHint("wp rm <id> [--force] [--dry-run]")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature).
			withHint("its journal is history now (%s); wp never rewrites a merged stream", a.rel(s.path))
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
	force := in.Bool("force")
	// The sandbox is somebody's directory: work that is uncommitted inside it is work that exists
	// nowhere else. Removing the node used to take that directory with it and say nothing, and the
	// loss was a thousand lines of a stream's worth of work. The check runs before any refusal
	// below, because --force does not make a dirty sandbox safe - it only makes the cascade safe.
	dirt, derr := sandboxDirt(a, ws, node)
	if derr != nil {
		return errf(CodeIO, "cannot read the sandbox of %s: %v", handle(node), derr)
	}
	if in.Bool("dry-run") {
		// The preview answers the question the dirt makes urgent, and writes nothing.
		return rmPreview(a, s, ws, node, force, dirt)
	}
	if len(dirt) > 0 && !in.Bool("discard-work") {
		return errf(CodeState, "node %s holds %d file(s) of uncommitted work in %s: %s",
			handle(node), len(dirt), a.rel(node.Worktree), joinPaths(dirt)).
			withHint("commit or save them first, or 'wp rm --discard-work %s' removes the sandbox and the work with it",
				handle(node))
	}
	// Where the node's content actually is decides what removing it destroys. The applied set says
	// whether an earlier merge put it in the branch or the index; the index says whether that work
	// has been committed yet. Without these two the refusal below claims a staged file is nowhere.
	paths, staged := nodeWork(ws, s, node)
	if s.graph.Status(node) == graph.StatusVerified && !force {
		applied := s.graph.Applied(node.ID)
		switch {
		case applied && len(staged) > 0:
			return errf(CodeState, "node %s was merged into %s and %d of its file(s) are staged but uncommitted: %s",
				handle(node), s.graph.MergedOn(), len(staged), joinPaths(staged)).
				withHint("commit them first, or 'wp rm --force %s' accepts that the next merge drops them", handle(node)).
				withNote("the next 'wp merge' rebuilds the index from the remaining nodes")
		case applied && len(paths) > 0:
			return errf(CodeState, "node %s was merged into %s: its change is in the branch already",
				handle(node), s.graph.MergedOn()).
				withHint("removing the node only forgets it from the graph, 'git revert' is what takes the change out").
				withNote("the applied assembly is %s", shortCommit(s.graph.MergedTree()))
		default:
			return errf(CodeState, "node %s is VERIFIED: removing it drops a change that is not merged anywhere", handle(node)).
				withHint("wp rm --dry-run %s lists what would go; wp rm --force %s also removes everything that depends on it",
					handle(node), handle(node))
		}
	}

	// The view is taken before the removal: afterwards the node is out of the graph, and the
	// object a mutating command returns is the last state the stream agrees it had.
	view := nodeView(s, node)

	family, err := s.graph.RemoveNode(id, force)
	if err != nil {
		var blocked *graph.DescendantsError
		if errors.As(err, &blocked) {
			// The message names the children that block the removal; the hint names the whole
			// subtree, because that is what --force would really take.
			dependents := append([]*graph.Node{node}, s.graph.Descendants(node)...)
			return errf(CodeState, "%v", err).
				withHint("see it first with wp rm --dry-run %s; wp rm --force %s removes it and %d dependent node(s): %s",
					handle(node), handle(node), len(dependents)-1, strings.Join(handlesOfNodes(dependents), ", ")).
				withCause(errors.New("blocking children: " + strings.Join(handlesOfIDs(s, blocked.Children), ", ")))
		}
		return errf(CodeUnknownNode, "%v", err).withCause(err)
	}

	// The insurance comes after the refusal and before the destruction: a removal that is refused
	// insures nothing, and a removal that is accepted commits every node of the family to a
	// temporary ref before its directory or branch goes. A failure to write the insurance aborts
	// the removal: the work is refused, not skipped.
	saved, err := insureNodes(a, s, ws, family, "removal of")
	if err != nil {
		return err
	}

	cleaned, warnings := cleanNodes(a, s, ws, family, id, handle(node))

	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}

	if a.json {
		return a.emit("rm", map[string]any{
			"stream":        s.feature,
			"dry_run":       false,
			"node":          view,
			"removed":       removedViews(s, family),
			"removed_count": len(family),
			"cascade":       force,
			"cleaned":       cleaned,
			"saved":         savedViews(saved),
			"warnings":      warnings,
			"node_count":    after.graph.Len(),
			"next_command":  nextHint(after),
		})
	}

	what := "removed"
	if force && len(family) > 1 {
		what = "removed with its subtree"
	}
	fmt.Fprintf(a.stdout, "%s %d node(s), requested: %s, from stream %s\n", what, len(family), handle(node), s.feature)
	for _, n := range family {
		// The same row the canvas prints, with the one fact a removal needs: the snapshot outlives
		// the node.
		fmt.Fprintf(a.stdout, "%s %s %s", handle(n), s.graph.Status(n), n.Intent)
		if n.Commit != "" && n.Status != graph.StatusVerified {
			fmt.Fprintf(a.stdout, " (snapshot %s stays readable by id)", shortCommit(n.Commit))
		}
		fmt.Fprintln(a.stdout)
	}
	for _, sv := range saved {
		fmt.Fprintf(a.stdout, "saved: %s -> %s at %s\n", sv.handle, sv.ref, shortCommit(sv.commit))
	}
	if len(cleaned["worktrees"]) > 0 || len(cleaned["branches"]) > 0 {
		fmt.Fprintf(a.stdout, "cleaned %d sandbox(es) and %d branch(es)\n",
			len(cleaned["worktrees"]), len(cleaned["branches"]))
	}
	for _, warning := range warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", warning)
	}
	if after.graph.Len() == 0 {
		fmt.Fprint(a.stdout, "\nthe stream has no nodes left; wp stream new <feature> starts another one\n")
		return nil
	}
	fmt.Fprintf(a.stdout, "\nnext: %s\n", nextHint(after))
	return nil
}

// removalPlan is the answer to "what would this remove", read entirely from the graph and the
// index before any of them is written. The same order RemoveNode will walk is promised here, so
// the preview and the journal cannot disagree about who went first.
type removalPlan struct {
	graph     *graph.Graph // the projection, so the alternative can name a real parent
	target    *graph.Node
	status    graph.Status
	force     bool
	nodes     []*graph.Node     // removal order: leaves first, the target last
	kids      []*graph.Node     // the direct children, what a bare 'wp rm' refuses on
	resources []removalResource // per node, in removal order
	byID      map[uuid.UUID]*removalResource
	applied   []*graph.Node // snapshots already in the branch or the index
	staged    []string      // index files only this family produced: the next merge drops them
	lost      []*graph.Node // VERIFIED nodes whose snapshot is applied nowhere
}

// removalResource is what one node holds open: a directory, a branch and a snapshot.
type removalResource struct {
	node     *graph.Node
	sandbox  string
	branch   string
	snapshot string
	applied  bool
	staged   []string
}

// planRemoval walks the family the way RemoveNode would: creation order is a topological order, so
// reversing it removes every descendant before the node that waits for it. Whether a node's content
// is already applied, and whether that applied content is still uncommitted in the index, comes
// from the same two reads the cleanup uses (graph.Applied and nodeWork) - a preview that guessed
// them would be a second, divergent implementation of the risk.
func planRemoval(a *app, s *streamState, ws *workspace.Workspace, node *graph.Node, force bool) *removalPlan {
	family := append([]*graph.Node{node}, s.graph.Descendants(node)...)
	p := &removalPlan{
		graph: s.graph, target: node, status: s.graph.Status(node), force: force,
		nodes:     make([]*graph.Node, 0, len(family)),
		resources: make([]removalResource, 0, len(family)),
		byID:      make(map[uuid.UUID]*removalResource, len(family)),
		staged:    make([]string, 0),
		kids:      s.graph.Children(node),
	}
	for i := len(family) - 1; i >= 0; i-- {
		n := family[i]
		applied := s.graph.Applied(n.ID)
		res := removalResource{
			node: n, sandbox: relWorktree(a, n), branch: n.Branch,
			snapshot: n.Commit, applied: applied,
		}
		if applied {
			_, staged := nodeWork(ws, s, n)
			res.staged = staged
			p.applied = append(p.applied, n)
			for _, path := range staged {
				if !hasString(p.staged, path) {
					p.staged = append(p.staged, path)
				}
			}
		}
		if s.graph.Status(n) == graph.StatusVerified && !applied {
			p.lost = append(p.lost, n)
		}
		p.nodes = append(p.nodes, n)
		p.resources = append(p.resources, res)
	}
	// Indexed after the walk: a pointer into a slice that is still growing is only stable once the
	// appends stopped, and the printer looks resources up by node, not by position.
	for i := range p.resources {
		p.byID[p.resources[i].node.ID] = &p.resources[i]
	}
	return p
}

// requiresForce reports whether 'wp rm <id>' alone would be refused: the node has children waiting
// for it, or its own change is proven and merged nowhere. Both are facts about the graph, not about
// the flags typed, so the preview answers them for a bare 'wp rm <id> --dry-run'.
func (p *removalPlan) requiresForce() bool {
	return len(p.kids) > 0 || p.status == graph.StatusVerified
}

// destroysStaged reports whether removal orphans staged work: content that is in the index because
// of an applied node, and that no remaining node produces after the removal.
func (p *removalPlan) destroysStaged() bool { return len(p.staged) > 0 }

// forceReason says which of the two facts needs the confirmation, in the words the refusal uses.
func (p *removalPlan) forceReason() string {
	if len(p.kids) > 0 {
		return fmt.Sprintf("%s has %d child(ren): %s",
			handle(p.target), len(p.kids), strings.Join(handlesOfNodes(p.kids), ", "))
	}
	if p.status == graph.StatusVerified {
		return fmt.Sprintf("%s is VERIFIED and its snapshot is merged nowhere", handle(p.target))
	}
	return fmt.Sprintf("nothing depends on %s and it is not VERIFIED", handle(p.target))
}

// alternativeCommand is the typeable command that keeps the children instead of taking them: a
// rewire onto another parent. It names the first child, because that is the edge a reader would
// have to rewrite first; the rest follow the same shape. Empty when nothing depends on the target,
// where removal really is the only option.
func (p *removalPlan) alternativeCommand() string {
	if len(p.kids) == 0 {
		return ""
	}
	kid := p.kids[0]
	replacement := ""
	for _, parent := range p.target.Parents {
		if n, ok := p.graph.Get(parent); ok && n.ID != kid.ID {
			replacement = handle(n)
			break
		}
	}
	if replacement == "" {
		return "wp link " + handle(kid) + " --after <parent> --drop " + handle(p.target)
	}
	return "wp link " + handle(kid) + " --after " + replacement + " --drop " + handle(p.target)
}

// nextCommand is the typeable command that would really do it.
func (p *removalPlan) nextCommand() string {
	command := "wp rm "
	if p.force || p.requiresForce() {
		command += "--force "
	}
	return command + handle(p.target)
}

// listed is the human order: the node that was asked about first, then the descendants it would
// take, still leaves first. The JSON keeps the pure removal order.
func (p *removalPlan) listed() []*graph.Node {
	return append([]*graph.Node{p.target}, p.nodes[:len(p.nodes)-1]...)
}

// resource reads the plan back for one node, in whichever order a caller is walking.
func (p *removalPlan) resource(n *graph.Node) removalResource {
	if r := p.byID[n.ID]; r != nil {
		return *r
	}
	return removalResource{node: n}
}

func (p *removalPlan) views() []map[string]any {
	out := make([]map[string]any, 0, len(p.resources))
	for _, r := range p.resources {
		staged := r.staged
		if staged == nil {
			staged = []string{}
		}
		out = append(out, map[string]any{
			"node":     handle(r.node),
			"sandbox":  r.sandbox,
			"branch":   r.branch,
			"snapshot": r.snapshot,
			"applied":  r.applied,
			"staged":   staged,
		})
	}
	return out
}

// rmPreview renders the plan and stops. Every branch of it returns before the graph is touched, so
// there is no write to undo and no refusal to reach.
func rmPreview(a *app, s *streamState, ws *workspace.Workspace, node *graph.Node, force bool, dirt []string) error {
	p := planRemoval(a, s, ws, node, force)
	if a.json {
		return a.emit("rm", map[string]any{
			"stream":            s.feature,
			"dry_run":           true,
			"node":              nodeView(s, p.target),
			"would_remove":      removedViews(s, p.nodes),
			"remove_count":      len(p.nodes),
			"descendant_count":  len(p.nodes) - 1,
			"requires_force":    p.requiresForce(),
			"force":             p.force,
			"applied":           handlesOfNodes(p.applied),
			"destroys_staged":   p.destroysStaged(),
			"staged_paths":      p.staged,
			"lost_snapshots":    handlesOfNodes(p.lost),
			"resources":         p.views(),
			"alternative":       p.alternativeCommand(),
			"uncommitted":       dirt,
			"uncommitted_count": len(dirt),
			"next_command":      p.nextCommand(),
		})
	}

	fmt.Fprintf(a.stdout, "wp rm would remove %d node(s) from stream %s; nothing was written\n",
		len(p.nodes), s.feature)
	if len(dirt) > 0 {
		// The number a person needs before typing --force: the work is counted, not assumed.
		fmt.Fprintf(a.stdout, "uncommitted: %d file(s) in %s: %s\n",
			len(dirt), a.rel(node.Worktree), joinPaths(dirt))
	}
	for i, n := range p.listed() {
		note := ""
		if i == 0 {
			note = ", the node you named"
		}
		// Same grammar as the status canvas: handle, status, intent, then the facts in words.
		fmt.Fprintf(a.stdout, "%s %s %s (layer %d)%s\n",
			handle(n), s.graph.Status(n), n.Intent, s.graph.Layer(n), note)
	}
	fmt.Fprintf(a.stdout, "count: 1 target + %d descendant(s) = %d node(s)\n",
		len(p.nodes)-1, len(p.nodes))
	fmt.Fprintf(a.stdout, "removal order (leaves first): %s\n", strings.Join(handlesOfNodes(p.nodes), ", "))
	if p.requiresForce() {
		fmt.Fprintf(a.stdout, "--force: required, %s\n", p.forceReason())
	} else {
		fmt.Fprintf(a.stdout, "--force: not needed, %s\n", p.forceReason())
	}
	if alt := p.alternativeCommand(); alt != "" {
		// The cascade is the last resort, not the first: a child that only needs a different
		// parent should be rewired, and the preview has to say so before --force is typed.
		fmt.Fprintf(a.stdout, "alternative: %s keeps the child instead of removing it\n", alt)
	}

	fmt.Fprint(a.stdout, "resources released:\n")
	for _, n := range p.listed() {
		r := p.resource(n)
		sandbox, branch := r.sandbox, r.branch
		if sandbox == "" {
			sandbox = "-"
		}
		if branch == "" {
			branch = "-"
		}
		state := "no snapshot"
		switch {
		case r.applied && len(r.staged) > 0:
			state = fmt.Sprintf("applied to %s, %d file(s) staged: %s",
				s.graph.MergedOn(), len(r.staged), joinPaths(r.staged))
		case r.applied:
			state = "snapshot applied to " + s.graph.MergedOn() + ", stays in the branch"
		case r.snapshot != "":
			state = "snapshot " + shortCommit(r.snapshot) + " stays readable by id"
		}
		fmt.Fprintf(a.stdout, "%s sandbox %s branch %s %s\n",
			handle(r.node), sandbox, branch, state)
	}

	if len(p.applied) > 0 {
		fmt.Fprintf(a.stdout, "applied already (removal forgets the node, not the change): %s\n",
			strings.Join(handlesOfNodes(p.applied), ", "))
	}
	if p.destroysStaged() {
		fmt.Fprintf(a.stdout, "staged work destroyed: %d file(s) (%s): the next 'wp merge' drops them, commit to keep them\n",
			len(p.staged), joinPaths(p.staged))
	}
	if len(p.lost) > 0 {
		fmt.Fprintf(a.stdout, "VERIFIED snapshot(s) applied nowhere would be lost: %s\n",
			strings.Join(handlesOfNodes(p.lost), ", "))
	}
	fmt.Fprintf(a.stdout, "\nnothing was changed; to do it: %s\n", p.nextCommand())
	return nil
}

// relWorktree words a sandbox path the way the cleanup reports it: inside the repository when the
// repository can say so, absolute otherwise.
func relWorktree(a *app, n *graph.Node) string {
	if n.Worktree == "" {
		return ""
	}
	return a.rel(a.sandboxPath(n))
}

// handlesOfNodes renders nodes as the strings a user can type back.
func handlesOfNodes(nodes []*graph.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, handle(n))
	}
	return out
}

// hasString is the membership test of a small, ordered list.
func hasString(list []string, want string) bool {
	for _, have := range list {
		if have == want {
			return true
		}
	}
	return false
}

// cleanNodes releases the resources of the removed nodes and records the facts. The worktree and
// the branch are wp's own, so failing to delete one is a warning about a leftover, never a reason
// to leave the graph and the journal disagreeing.
func cleanNodes(a *app, s *streamState, ws *workspace.Workspace, family []*graph.Node,
	root uuid.UUID, rootHandle string) (map[string][]string, []string) {
	cleaned := map[string][]string{"worktrees": {}, "branches": {}}
	var warnings []string

	for _, n := range family {
		reason := "removed"
		if n.ID != root {
			reason = "cascaded from " + rootHandle
		}
		if n.Worktree != "" {
			path := a.sandboxPath(n)
			if err := ws.RemoveWorktree(path); err != nil {
				warnings = append(warnings, err.Error())
			} else {
				cleaned["worktrees"] = append(cleaned["worktrees"], a.rel(path))
			}
			if _, err := s.ledger.Record(ledger.KindWorktreeRemoved, n.ID,
				ledger.WorktreeRemoved{Worktree: n.Worktree}); err != nil {
				warnings = append(warnings, fmt.Sprintf(
					"the sandbox of %s is gone but the journal rejected the record: %v", handle(n), err))
			}
		}
		if n.Branch != "" {
			deleted, note := deleteBranch(ws, n.Branch)
			if deleted {
				cleaned["branches"] = append(cleaned["branches"], n.Branch)
			}
			if note != "" {
				warnings = append(warnings, note)
			}
		}
		if s.graph.Applied(n.ID) {
			// Removing the node does not remove its content from the branch, and does not keep it
			// in the index either: the next merge assembles the graph that remains. Say which of
			// those two the user is about to lose.
			paths, staged := nodeWork(ws, s, n)
			switch {
			case len(staged) > 0:
				warnings = append(warnings, fmt.Sprintf(
					"node %s was merged into %s and %d file(s) are still staged, not committed (%s): the next 'wp merge' drops them, commit to keep them",
					handle(n), s.graph.MergedOn(), len(staged), joinPaths(staged)))
			case len(paths) > 0:
				warnings = append(warnings, fmt.Sprintf(
					"node %s was merged into %s: its change is in the branch and stays there, removing the node does not revert it",
					handle(n), s.graph.MergedOn()))
			}
		}
		if n.Status == graph.StatusVerified && !s.graph.Applied(n.ID) {
			warnings = append(warnings, fmt.Sprintf(
				"node %s was VERIFIED: its snapshot %.12s is not applied anywhere and its branch is deleted",
				handle(n), n.Commit))
		}
		if _, err := s.ledger.Record(ledger.KindNodeRemoved, n.ID, ledger.NodeRemoved{
			Reason: reason, Descendants: others(family, n.ID)}); err != nil {
			warnings = append(warnings, fmt.Sprintf("cannot record the removal of %s: %v", handle(n), err))
		}
	}
	return cleaned, warnings
}

// deleteBranch removes a temporary branch, reporting whether it deleted one and whether the
// user should hear about it. A branch that is already gone is the state the caller wanted.
func deleteBranch(ws *workspace.Workspace, name string) (deleted bool, note string) {
	if err := ws.DeleteBranch(name, true); err == nil {
		return true, ""
	}
	if exists, checkErr := ws.BranchExists(name); checkErr == nil && !exists {
		return false, ""
	}
	return false, fmt.Sprintf(
		"the branch %s of a removed node is still there: delete it by hand if you want it gone", name)
}

// others lists the ids the cascade took besides this one, for the record that explains them.
func others(family []*graph.Node, id uuid.UUID) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(family))
	for _, n := range family {
		if n.ID != id {
			out = append(out, n.ID)
		}
	}
	return out
}

// removedViews renders the nodes that left, in removal order.
func removedViews(s *streamState, family []*graph.Node) []map[string]any {
	out := make([]map[string]any, 0, len(family))
	for _, n := range family {
		out = append(out, nodeView(s, n))
	}
	return out
}

// nodeWork lists the files a node produced and how many of them sit in the index right now -
// staged and not yet committed. That second list is what a removal orphans: the next merge rebuilds
// the index from the nodes that remain, and a file no remaining node produces disappears from it.
// sandboxDirt lists the files that are uncommitted inside a node's sandbox: the work that sits on
// top of the snapshot and exists nowhere else. A node without a sandbox has none.
func sandboxDirt(a *app, ws *workspace.Workspace, n *graph.Node) ([]string, error) {
	if n.Worktree == "" {
		return nil, nil
	}
	path := a.sandboxPath(n)
	if _, err := os.Stat(path); err != nil {
		return nil, nil // the directory is already gone: there is nothing to lose
	}
	return ws.StatusIn(path)
}

func nodeWork(ws *workspace.Workspace, s *streamState, n *graph.Node) (paths, staged []string) {
	if n.BaseCommit == "" || n.Commit == "" {
		return nil, nil
	}
	changes, err := ws.DiffTrees(n.BaseCommit, n.Commit, workspace.DiffOptions{})
	if err != nil {
		return nil, nil
	}
	for _, change := range changes {
		paths = append(paths, change.Path)
	}
	index, err := stagedIndex(ws)
	if err != nil {
		return paths, nil
	}
	for _, path := range paths {
		if index[path] {
			staged = append(staged, path)
		}
	}
	return paths, staged
}

// stagedIndex returns the paths whose staged content differs from HEAD: work that exists in the
// index and nowhere else yet.
func stagedIndex(ws *workspace.Workspace) (map[string]bool, error) {
	lines, err := ws.StatusShort()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range lines {
		if len(line) < 4 || line[0] == ' ' || line[0] == '?' {
			continue
		}
		path := strings.TrimSpace(line[3:])
		if idx := strings.Index(path, " -> "); idx >= 0 {
			path = path[idx+len(" -> "):]
		}
		out[path] = true
	}
	return out, nil
}

// joinPaths words a file list without turning a refusal into a wall of text.
func joinPaths(paths []string) string {
	shown := paths
	more := ""
	if len(shown) > 5 {
		more = fmt.Sprintf(", +%d more", len(shown)-5)
		shown = shown[:5]
	}
	return strings.Join(shown, ", ") + more
}

// sandboxPath resolves a node's recorded sandbox directory: relative paths are relative to the
// repository root, the only base the journal ever means. It is the one resolver every reader of a
// recorded worktree goes through; callers that must survive a node without a sandbox check
// Worktree != "" first, and sandboxOf adds the existence check.
func (a *app) sandboxPath(n *graph.Node) string {
	if filepath.IsAbs(n.Worktree) {
		return n.Worktree
	}
	return filepath.Join(a.root, n.Worktree)
}

// savedWork is one insurance record of the removal: the node, the ref that holds its work, and the
// commit the ref points at.
// insureNodes writes the survival refs for a set of nodes about to lose their sandbox and branch,
// and records each save. It is the single implementation of "protect the work before destroying
// it", shared by wp rm and wp stream archive: two copies of that rule is how one of them forgets.
// A failure refuses the whole operation - the insurance is not a best-effort step.
func insureNodes(a *app, s *streamState, ws *workspace.Workspace, nodes []*graph.Node, why string) ([]savedWork, error) {
	var saved []savedWork
	for _, n := range nodes {
		// The full name: a bare "wp/survive/..." lands outside refs/ and no git listing sees it.
		ref := "refs/wp/survive/" + s.feature + "/" + handle(n)
		var commit string
		var serr error
		switch {
		case n.Worktree != "" && dirExists(a.sandboxPath(n)):
			// The sandbox holds the snapshot plus whatever is uncommitted in it.
			commit, serr = ws.SaveSandbox(a.sandboxPath(n), ref)
		case n.Commit != "":
			// The sandbox is gone, but the snapshot would become unreachable when the branch is
			// deleted: pin it before the deletion, without touching any index.
			serr = ws.PinCommit(n.Commit, ref)
			commit = n.Commit
		default:
			continue // nothing of this node exists anywhere: there is nothing to insure
		}
		if serr != nil {
			return saved, errf(CodeIO, "cannot save the work of %s before %s: %v", handle(n), why, serr).
				withHint("nothing was destroyed: the branch and the sandbox were not touched")
		}
		if _, rerr := s.ledger.Record(ledger.KindWorkSaved, n.ID, ledger.WorkSaved{
			Ref: ref, Commit: commit, Reason: why + " " + handle(n)}); rerr != nil {
			return saved, errf(CodeIO, "cannot record the save of %s: %v", handle(n), rerr).
				withHint("the operation was refused: the journal could not carry the insurance record")
		}
		saved = append(saved, savedWork{handle(n), ref, commit})
	}
	return saved, nil
}

type savedWork struct{ handle, ref, commit string }

// savedViews renders the insurance records for the document: what was saved, where, and at which
// commit, so a later reader can find the work without the node.
func savedViews(saved []savedWork) []map[string]any {
	out := make([]map[string]any, 0, len(saved))
	for _, sv := range saved {
		out = append(out, map[string]any{
			"handle": sv.handle, "ref": sv.ref, "commit": sv.commit,
		})
	}
	return out
}
