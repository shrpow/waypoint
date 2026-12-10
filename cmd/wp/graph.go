package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"uuid"
	"waypoint/internal/graph"
)

// wp graph answers the question 'wp status' cannot: a flat indented list of 15 nodes tells you
// each node's depth but not which parent it hangs from, so a join is invisible and the shape of
// the work is missing. The tree draws the dependency edges themselves, one line per node, and
// names a join where it repeats.

// Tree glyphs. A node line carries the connector of its own branch; the lines below it keep the
// vertical alive so the eye can follow the branch down.
const (
	treeBranch = "├── "
	treeLast   = "└── "
	treePipe   = "│   "
	treeSpace  = "    "
	// treeRepeat marks a node that is already drawn under another parent: the subtree is not
	// duplicated, the reader is pointed at where it lives. The word is the marker - a glyph is
	// what made the tree unreadable once it left the terminal.
	treeRepeat = "(also) "
)

// cmdGraph prints the stream as an ASCII dependency tree, or as a machine readable document
// carrying the same DAG as an explicit edge list.
func cmdGraph(a *app, in *invocation) error {
	if len(in.args) > 0 {
		return errf(CodeBadArgs, "wp graph takes no arguments").
			withHint("wp graph shows the whole stream; one node at a time is 'wp inspect <id>'")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	// TopoSort is both the ordering and the cycle guard: the tree walk below never revisits a
	// node, but a graph that cannot be linearised is a broken journal and must be reported as one.
	sorted, err := s.graph.TopoSort()
	if err != nil {
		return errf(CodeCycle, "%v", err)
	}
	outdated, note := contractStatus(a.layout().agents())

	if a.json {
		nodes := make([]map[string]any, 0, len(sorted))
		for _, n := range sorted {
			nodes = append(nodes, nodeView(s, n))
		}
		return a.emit("graph", map[string]any{
			"stream":            s.feature,
			"stream_source":     a.streamSource,
			"branch":            a.branchName(),
			"journal":           a.rel(s.path),
			"exists":            s.exists,
			"archived":          s.archived,
			"merged":            s.graph.Merged(),
			"base_commit":       s.graph.BaseCommit(),
			"roots":             rootHandles(s, sorted),
			"edges":             graphEdges(s, sorted),
			"applied":           appliedView(a, s),
			"blocked":           blockedNodes(s),
			"node_count":        len(sorted),
			"nodes":             nodes,
			"summary":           s.graph.Summary(),
			"counts":            s.graph.Counts(),
			"contract":          agentsRevision(),
			"contract_outdated": outdated,
			"next_command":      nextHint(s),
		})
	}
	if outdated {
		a.warnContract(note)
	}

	printStreamHeader(a.stdout, a, s)
	if !s.exists || len(sorted) == 0 {
		if s.archived {
			fmt.Fprint(a.stdout, "\nthe stream is finished\n")
			return nil
		}
		// An empty stream has no shape to show, so it says so and names the command that gives it
		// one, rather than printing a header above a blank screen.
		fmt.Fprintf(a.stdout, "\nno nodes yet\nnext: %s\n", nextHint(s))
		return nil
	}

	fmt.Fprintln(a.stdout)
	t := newTree(a.stdout, s, sorted)
	t.draw()
	if t.joins > 0 {
		// Say what the tree did with the joins, because "where is the second copy" is the first
		// question a reader of a diamond asks.
		fmt.Fprintf(a.stdout, "\n%d node(s) have more than one parent: each is drawn once, %d branch(es) "+
			"point at it with 'repeats as <handle>'\n", t.joins, t.refs)
	}
	if workable := s.graph.Workable(); len(workable) > 0 {
		fmt.Fprintf(a.stdout, "\nnext: %s\n", nextHint(s))
		return nil
	}
	fmt.Fprintf(a.stdout, "\nnothing to work on: %s\n", lastReason(s))
	return nil
}

// tree walks the projection and writes it as an indented ASCII tree.
type tree struct {
	w      io.Writer
	s      *streamState
	sorted []*graph.Node
	// seen holds the nodes already drawn, so a join is expanded under the first parent that
	// reaches it and referenced under the rest. It also makes the walk finite.
	seen map[uuid.UUID]bool
	// refs counts the back-reference lines, joins the nodes with several parents.
	refs  int
	joins int
}

func newTree(w io.Writer, s *streamState, sorted []*graph.Node) *tree {
	return &tree{w: w, s: s, sorted: sorted, seen: map[uuid.UUID]bool{}}
}

// draw walks from every root. A root has no parents, so it can never be reached from another node
// and the order of the sections is the topological order of the stream. Sections are separated by a
// blank line: two unrelated branches printed flush against each other read as one.
func (t *tree) draw() {
	first := true
	for _, n := range roots(t.s, t.sorted) {
		if t.seen[n.ID] {
			continue
		}
		if !first {
			fmt.Fprintln(t.w)
		}
		first = false
		t.seen[n.ID] = true
		t.node(n, "")
	}
}

// roots lists the parentless nodes in the order they were planned: the entries of the forest.
func roots(s *streamState, sorted []*graph.Node) []*graph.Node {
	out := make([]*graph.Node, 0, len(sorted))
	for _, n := range sorted {
		if len(s.graph.Parents(n)) == 0 {
			out = append(out, n)
		}
	}
	return out
}

// node writes one node line, its markers, and its children.
func (t *tree) node(n *graph.Node, prefix string) {
	if len(t.s.graph.Parents(n)) > 1 {
		t.joins++
	}
	cont := continuation(prefix)
	// The row of the canvas, hanging off the branch: the tree contributes the shape, the node
	// contributes one sentence, and nothing needs a legend.
	fmt.Fprintf(t.w, "%s%s\n", prefix, nodeRow(t.s, n))
	kids := t.children(n)
	for i, child := range kids {
		line := cont + connector(i == len(kids)-1)
		if t.seen[child.ID] {
			t.refs++
			fmt.Fprintf(t.w, "%s%srepeats as %s: %s\n", line, treeRepeat,
				handle(child), child.Intent)
			continue
		}
		t.seen[child.ID] = true
		t.node(child, line)
	}
}

// children orders a node's dependants by depth first and by creation second, so the tree lists
// the same shallow-before-deep reading order the indentation of 'wp status' has always had.
func (t *tree) children(n *graph.Node) []*graph.Node {
	kids := t.s.graph.Children(n)
	slices.SortStableFunc(kids, func(x, y *graph.Node) int {
		lx, ly := t.s.graph.Layer(x), t.s.graph.Layer(y)
		switch {
		case lx < ly:
			return -1
		case lx > ly:
			return 1
		}
		switch {
		case x.Seq < y.Seq:
			return -1
		case x.Seq > y.Seq:
			return 1
		}
		return x.ID.Compare(y.ID)
	})
	return kids
}

// connector is the glyph of a branch: the last child closes it.
func connector(last bool) string {
	if last {
		return treeLast
	}
	return treeBranch
}

// continuation turns the prefix of a node line into the prefix of the lines below it: the connector
// becomes the vertical that keeps the branch alive (or spaces, once the branch is closed).
func continuation(prefix string) string {
	if rest, ok := strings.CutSuffix(prefix, treeBranch); ok {
		return rest + treePipe
	}
	if rest, ok := strings.CutSuffix(prefix, treeLast); ok {
		return rest + treeSpace
	}
	return prefix
}

// rootHandles names the entries of the forest the way a caller would type them back.
func rootHandles(s *streamState, sorted []*graph.Node) []string {
	out := make([]string, 0, len(sorted))
	for _, n := range roots(s, sorted) {
		out = append(out, handle(n))
	}
	return out
}

// graphEdges writes the DAG itself rather than its rendering: one [parent, child] pair per
// dependency, in topological order so a reader can rebuild the graph without parsing glyphs.
// A join appears once per parent, which is exactly what the tree collapses into a back-reference.
func graphEdges(s *streamState, sorted []*graph.Node) [][2]string {
	out := make([][2]string, 0, len(sorted))
	for _, n := range sorted {
		for _, p := range s.graph.Parents(n) {
			out = append(out, [2]string{handle(p), handle(n)})
		}
	}
	return out
}
