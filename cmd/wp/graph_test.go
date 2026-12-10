package main

import (
	"path/filepath"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/ledger"
)

// wp graph exists because a flat indented list hides the shape of a stream: on 8 to 20 nodes you
// cannot see which node waits for which, and a join - the node two branches have to meet at - is
// invisible. These scenarios pin the tree: one line per node, a join drawn once with a
// back-reference where it repeats, and an edge list for the machine reader.

// treeLines splits command output into lines without the trailing blank.
func treeLines(t *testing.T, text string) []string {
	t.Helper()
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

// nodeLine returns the tree line that draws a node itself. A back-reference does not count: its
// body starts with the repeat word instead of the handle, which is exactly the difference the
// renderer promises.
func nodeLine(t *testing.T, lines []string, handle string) (string, int) {
	t.Helper()
	for i, line := range lines {
		if isNodeLine(line, handle) {
			return line, i
		}
	}
	t.Fatalf("no tree line draws node %s:\n%s", handle, strings.Join(lines, "\n"))
	return "", -1
}

// isNodeLine reports whether a tree line draws this node, as opposed to pointing at it.
func isNodeLine(line, handle string) bool {
	return strings.HasPrefix(strings.TrimLeft(line, "│ ├└─"), handle+" ")
}

// drawnAs counts the lines that draw a node: the whole point of the join rule is that this is one.
func drawnAs(lines []string, handle string) int {
	out := 0
	for _, line := range lines {
		if isNodeLine(line, handle) {
			out++
		}
	}
	return out
}

// columns reads the three parts of a tree row: the handle typed back to wp, the state word, and the
// intent sentence, which runs to the end of the line except for the parenthetical facts.
func columns(line string) (handle, status, intent string) {
	body := strings.TrimLeft(line, "│ ├└─")
	head, rest, ok := strings.Cut(body, " ")
	if !ok {
		return body, "", ""
	}
	handle = head
	status, intent, _ = strings.Cut(rest, " ")
	intent, _, _ = strings.Cut(intent, "  (")
	return handle, status, intent
}

// TestScenarioGraphTreeShape drives the case the command is for: a diamond, two parents and one
// join. The join must be drawn under its first parent and referenced - not repeated - under the
// other, so the tree stays finite and says where the work actually sits.
func TestScenarioGraphTreeShape(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")

	head := addNode(t, c, "parse the token header", "go test ./auth -run TestParse")
	expiry := addNode(t, c, "check the expiry", "go test ./auth -run TestExpiry", head)
	long := "cache the keys with an intent that runs well past one terminal line, because a long sentence is the ordinary case the tree has to carry whole"
	cache := addNode(t, c, long, "go test ./auth -run TestCache", head)
	join := addNode(t, c, "wire the api", "go test ./api -run TestWire", expiry, cache)
	h := func(id string) string { return handleOf(t, c, id) } // the tree draws handles, not ids

	text := c.ok("graph")
	lines := treeLines(t, text)

	headLine, _ := nodeLine(t, lines, h(head))
	if strings.HasPrefix(headLine, "├") || strings.HasPrefix(headLine, "└") {
		t.Errorf("a root must start at the left margin, not hang off a branch:\n%q", headLine)
	}
	if !strings.Contains(headLine, " READY ") {
		t.Errorf("a pending node whose parents are all verified reads as READY:\n%q", headLine)
	}

	// The join appears once as a node line and once as a back-reference, never twice as a subtree.
	_, joinAt := nodeLine(t, lines, h(join))
	expiryLine, expiryAt := nodeLine(t, lines, h(expiry))
	_, cacheAt := nodeLine(t, lines, h(cache))

	var refs []string
	for _, line := range lines {
		if strings.Contains(line, "repeats as "+h(join)) {
			refs = append(refs, line)
		}
	}
	if len(refs) != 1 {
		t.Fatalf("the join has %d back-reference line(s), want exactly one:\n%s", len(refs), text)
	}
	if !strings.HasPrefix(strings.TrimLeft(refs[0], "│ ├└─"), "(also) repeats as "+h(join)) {
		t.Errorf("the repeat must be marked, not printed as a node:\n%q", refs[0])
	}
	if !strings.Contains(refs[0], "wire the api") {
		t.Errorf("a back-reference must still say what it points at:\n%q", refs[0])
	}

	// Order carries the meaning: the join is drawn inside its first parent's branch, and the
	// second parent only points at it.
	if joinAt != expiryAt+1 {
		t.Errorf("the join sits on line %d, want it directly under its first parent on line %d:\n%s",
			joinAt, expiryAt, text)
	}
	if !strings.HasPrefix(expiryLine, "├── "+h(expiry)) {
		t.Errorf("the first child of a parent opens the branch:\n%q", expiryLine)
	}
	// Deeper levels keep the vertical of every branch still open above them, which is what makes the
	// picture readable at all.
	joinLine, _ := nodeLine(t, lines, h(join))
	if !strings.HasPrefix(joinLine, "│   └── ") {
		t.Errorf("the join hangs off its first parent, so the tree above it stays open:\n%q", joinLine)
	}
	if cacheAt < joinAt {
		t.Errorf("the join must be closed before its second parent is drawn:\n%s", text)
	}
	if !strings.Contains(refs[0], "└── ") && !strings.Contains(refs[0], "├── ") {
		t.Errorf("a back-reference is still a branch line:\n%q", refs[0])
	}

	// The intent is printed whole. A clipped line is unreadable once it leaves a terminal, and the
	// tree is exactly what a reader pastes into a note: an ellipsis there is a fact destroyed.
	_, _, cacheIntent := columns(mustLine(t, lines, h(cache)))
	if !strings.Contains(cacheIntent, "carry whole") {
		t.Errorf("the long intent must reach the reader whole: %q", cacheIntent)
	}
	if strings.Contains(text, "…") {
		t.Error("nothing in the tree may be clipped with an ellipsis")
	}
	// One line per node: a handle that shows up twice as a node line is a duplicated subtree.
	for _, id := range []string{head, expiry, cache, join} {
		if n := drawnAs(lines, h(id)); n != 1 {
			t.Errorf("node %s is drawn %d time(s), want once", h(id), n)
		}
	}
	if got := strings.Count(text, h(join)); got != 2 {
		t.Errorf("the join handle appears %d time(s), want the node line plus the back-reference", got)
	}
	// The join collapsed, so say what happened rather than letting the reader hunt for a copy.
	if !strings.Contains(text, "repeats as <handle>") {
		t.Errorf("the footer must explain the back-references:\n%s", text)
	}
	if !strings.Contains(text, "next: wp start "+h(head)) {
		t.Errorf("the tree should still name the next command:\n%s", text)
	}
}

// TestScenarioGraphJsonKeepsEdges covers the other half of the promise: the tree is a rendering,
// the document is the graph. Edges must list every dependency, including the one the tree hid.
func TestScenarioGraphJsonKeepsEdges(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	head := addNode(t, c, "parse the token header", "go test ./auth -run TestParse")
	expiry := addNode(t, c, "check the expiry", "go test ./auth -run TestExpiry", head)
	cache := addNode(t, c, "cache the keys", "go test ./auth -run TestCache", head)
	join := addNode(t, c, "wire the api", "go test ./api -run TestWire", expiry, cache)
	h := func(id string) string { return handleOf(t, c, id) } // roots, edges and commands name nodes by handle

	doc := c.json("--json", "graph")
	if doc["stream"] != "main" {
		t.Errorf("stream = %v, want main", doc["stream"])
	}
	rootList := doc["roots"].([]any)
	if len(rootList) != 1 || rootList[0] != h(head) {
		t.Errorf("roots = %v, want the one parentless node [%s]", rootList, h(head))
	}
	edges := pairList(t, doc["edges"])
	if len(edges) != 4 {
		t.Fatalf("edges = %v, want the four dependencies of a diamond", edges)
	}
	for _, want := range [][2]string{{h(head), h(expiry)}, {h(head), h(cache)}, {h(expiry), h(join)}, {h(cache), h(join)}} {
		if !hasPair(edges, want) {
			t.Errorf("edge %v is missing from %v", want, edges)
		}
	}

	nodes := statusNodes(t, doc)
	if len(nodes) != 4 {
		t.Fatalf("nodes = %d, want 4", len(nodes))
	}
	if doc["node_count"] != float64(len(nodes)) {
		t.Errorf("node_count = %v, want the length of the nodes array", doc["node_count"])
	}
	// Topological order: a node never precedes its parents, so a reader can walk the array once.
	place := map[string]int{}
	for i, n := range nodes {
		place[n["handle"].(string)] = i
	}
	for _, e := range edges {
		if place[e[0]] >= place[e[1]] {
			t.Errorf("edge %v contradicts the node order %v", e, place)
		}
	}
	// The edge list must agree with the node objects it describes, and the join's two parents are
	// the fact the tree renders as one line plus one back-reference.
	edgesPerNode := 0
	for _, n := range nodes {
		edgesPerNode += len(n["parents"].([]any))
		if _, ok := n["layer"]; !ok {
			t.Errorf("node view lost the nodeView shape, layer is missing: %v", n["handle"])
		}
		if _, ok := n["workable"]; !ok {
			t.Errorf("node view lost the nodeView shape, workable is missing: %v", n["handle"])
		}
	}
	if edgesPerNode != len(edges) {
		t.Errorf("the nodes list %d parent links, edges list %d", edgesPerNode, len(edges))
	}
	if got := place[h(join)] - place[h(cache)]; got != 1 {
		t.Errorf("the join sits %d place(s) after its second parent, want it last in the topological order", got)
	}
	if doc["summary"] == "" || doc["counts"] == nil {
		t.Errorf("summary and counts belong to the document: %v / %v", doc["summary"], doc["counts"])
	}
	if doc["next_command"] != "wp start "+h(head) {
		t.Errorf("next_command = %v", doc["next_command"])
	}
	if doc["merged"] != false || doc["archived"] != false {
		t.Errorf("an open stream reports %v / %v", doc["merged"], doc["archived"])
	}
}

// TestScenarioGraphOnEmptyStream is the honest-nothing case: a stream that was planned but never
// filled, a stream with no journal, and a stream that is finished. All three print something a
// reader can act on instead of a blank screen or a crash.
func TestScenarioGraphOnEmptyStream(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")

	text := c.ok("graph")
	if !strings.Contains(text, "no nodes yet") {
		t.Errorf("an empty stream must say so:\n%s", text)
	}
	if !strings.Contains(text, "stream main") || !strings.Contains(text, "0 node(s)") {
		t.Errorf("the header still names the stream and its size:\n%s", text)
	}
	if !strings.Contains(text, `wp add "<intent>"`) {
		t.Errorf("the empty case must name the command that fills it:\n%s", text)
	}
	if strings.Contains(text, "├──") || strings.Contains(text, "└──") {
		t.Errorf("no nodes means no branches:\n%s", text)
	}

	doc := c.json("--json", "graph")
	for _, key := range []string{"roots", "nodes", "edges"} {
		list, ok := doc[key].([]any)
		if !ok {
			t.Fatalf("%s = %T, want an array", key, doc[key])
		}
		if len(list) != 0 {
			t.Errorf("%s = %v, want an empty array", key, list)
		}
	}
	if doc["node_count"] != float64(0) {
		t.Errorf("node_count = %v, want 0", doc["node_count"])
	}

	// A stream that does not exist at all is the same honest answer, not an error.
	code, stdout, stderr := c.run("-s", "never-planned", "graph")
	if code != exitOK {
		t.Fatalf("reading an unknown stream exited %d\n%s\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "no nodes yet") {
		t.Errorf("an unknown stream printed:\n%s", stdout)
	}

	// A merged stream keeps its shape: the tree is what a person reviews before committing, and it
	// must not send them back to the command that closed the stream.
	m := newGoProject(t)
	m.ok("init")
	node := addNode(t, m, "the only step", "test -f a.txt")
	buildNode(t, m, node, "a.txt", "done\n")
	m.ok("--json", "merge")

	merged := m.ok("graph")
	if !strings.Contains(merged, "merged into main") {
		t.Errorf("a finished stream must wear its state:\n%s", merged)
	}
	if !strings.Contains(merged, handleOf(t, m, node)) {
		t.Errorf("the merged tree must still show the work:\n%s", merged)
	}
	if strings.Contains(merged, "next: wp merge") || strings.Contains(merged, "next: wp start") {
		t.Errorf("a closed stream must not be sent to a command that refuses:\n%s", merged)
	}
	if !strings.Contains(merged, "wp stream new") {
		t.Errorf("a closed stream names the way out:\n%s", merged)
	}
	mdoc := m.json("--json", "graph")
	if mdoc["merged"] != true {
		t.Errorf("merged = %v, want true", mdoc["merged"])
	}
	if !strings.Contains(mdoc["next_command"].(string), "new feature") {
		t.Errorf("next_command = %v", mdoc["next_command"])
	}
	if len(pairList(t, mdoc["edges"])) != 0 || len(statusNodes(t, mdoc)) != 1 {
		t.Errorf("the merged document still describes the graph: %v / %v", mdoc["edges"], mdoc["nodes"])
	}
}

// TestScenarioGraphMarkersForHumanAndDrift checks the notes under a node line. The review gate and
// a base that moved are the two facts that change what a reader does next, and neither is visible
// in the status column: a VERIFIED node with drift is green and unmergeable at the same time.
func TestScenarioGraphMarkersForHumanAndDrift(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")

	parent := addNode(t, c, "produce the token", "go test ./auth -run TestParse")
	child := addNode(t, c, "consume the token", "go test ./auth -run TestExpiry", parent)
	// wp add is the only way to set the review gate, and it takes no id argument, so this node is
	// planned by hand rather than through the addNode helper.
	gatedOut := c.ok("add", "touch the public api", "--invariant", "go test ./api -run TestAPI", "--review")
	gated := strings.Fields(strings.SplitN(gatedOut, "\n", 2)[0])[0]

	parentID := uuid.MustParse(nodeFor(t, c, parent)["id"].(string))
	childID := uuid.MustParse(nodeFor(t, c, child)["id"].(string))
	gatedID := uuid.MustParse(nodeFor(t, c, gated)["id"].(string))
	h := func(id string) string { return handleOf(t, c, id) } // the tree and the journal name nodes by handle

	l := c.journal("main")
	// The parent goes green first, then the child fixes that snapshot as its base and goes green on
	// top of it. When the parent's snapshot moves afterwards, the child's change is still true and
	// its ground is not: that is drift, and the tree has to show it.
	mustRecord(t, l, ledger.KindNodeCommitted, parentID, ledger.NodeCommitted{Commit: "snap1"})
	mustRecord(t, l, ledger.KindNodeStarted, childID, ledger.NodeStarted{
		Worktree:   filepath.Join(c.dir, ".waypoint", "worktrees", "main", h(child)),
		BaseCommit: "tree1", Branch: "wp/main/" + h(child),
	})
	mustRecord(t, l, ledger.KindNodeCommitted, childID, ledger.NodeCommitted{Commit: "snapChild"})
	mustRecord(t, l, ledger.KindCheckPassed, childID, ledger.CheckPassed{Cmd: "go test", DurationMS: 5})
	mustRecord(t, l, ledger.KindCheckPassed, parentID, ledger.CheckPassed{Cmd: "go test", DurationMS: 5})
	// The parent is re-snapshotted: the child's base moved under it.
	mustRecord(t, l, ledger.KindNodeCommitted, parentID, ledger.NodeCommitted{Commit: "snap2"})
	// The gated node passed its check, so it waits for a person.
	mustRecord(t, l, ledger.KindCheckPassed, gatedID, ledger.CheckPassed{Cmd: "go test ./api", DurationMS: 20})

	text := c.ok("graph")
	lines := treeLines(t, text)
	parentLine, _ := nodeLine(t, lines, h(parent))
	if !strings.Contains(parentLine, "VERIFIED") {
		t.Fatalf("the parent should be green:\n%s", text)
	}
	// The state is the word on the row, so no marker line and no glyph follows it: a tree that needs
	// a legend cannot be read in an issue tracker.
	if strings.Contains(text, "✓") || strings.Contains(text, "⚑") || strings.Contains(text, "✗") ||
		strings.Contains(text, "↻") {
		t.Errorf("the tree still draws a glyph:\n%s", text)
	}
	if strings.Contains(parentLine, "base drifted") {
		t.Errorf("the parent itself did not move, so it has no drift:\n%s", parentLine)
	}

	childLine, childAt := nodeLine(t, lines, h(child))
	if !strings.Contains(childLine, "VERIFIED") {
		t.Fatalf("the child should be green: %q", childLine)
	}
	if !strings.Contains(childLine, "base drifted from "+h(parent)) {
		t.Errorf("the child's base moved, the row must say so in words:\n%s", childLine)
	}
	if !strings.Contains(childLine, "VERIFIED") {
		t.Errorf("a drifted node is still verified, both facts belong on the line:\n%s", childLine)
	}
	if childAt+1 < len(lines) && strings.Contains(lines[childAt+1], "drift") {
		t.Errorf("drift no longer gets a marker line of its own:\n%s", text)
	}
	edges := pairList(t, c.json("--json", "graph")["edges"])
	if want := [2]string{h(parent), h(child)}; len(edges) != 1 || edges[0] != want {
		t.Errorf("edges = %v, want the single dependency %v", edges, want)
	}
	if node := nodeFor(t, c, child); node["needs_rebase"] != true {
		t.Errorf("the graph document must carry the nodeView drift keys: %v", node)
	} else if node["drifted_from"].([]any)[0] != h(parent) {
		t.Errorf("drifted_from = %v, want the parent that moved", node["drifted_from"])
	}

	gatedLine, _ := nodeLine(t, lines, gated)
	if !strings.Contains(gatedLine, "REVIEW") {
		t.Fatalf("the gated node should stop at REVIEW: %q", gatedLine)
	}
	if !strings.Contains(gatedLine, "needs approve") {
		t.Errorf("a node waiting for a human must say so in words:\n%s", gatedLine)
	}
	// Everything a reader needs is on the row: no continuation lines, no legend.
	for _, line := range lines {
		body := strings.TrimLeft(line, "│ ├└─")
		if body == "" || strings.HasPrefix(body, "(also) ") {
			continue
		}
		if _, _, intent := columns(body); intent == "" {
			t.Errorf("a tree row must carry its intent: %q", line)
		}
	}
}

// mustLine is nodeLine without the error path, for a check that wants the text either way.
func mustLine(t *testing.T, lines []string, handle string) string {
	t.Helper()
	line, _ := nodeLine(t, lines, handle)
	return line
}

// pairList reads the edge array of the graph document.
func pairList(t *testing.T, raw any) [][2]string {
	t.Helper()
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("edges = %T, want an array", raw)
	}
	out := make([][2]string, 0, len(list))
	for _, item := range list {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			t.Fatalf("edge %v is not a [parent, child] pair", item)
		}
		out = append(out, [2]string{pair[0].(string), pair[1].(string)})
	}
	return out
}

func hasPair(pairs [][2]string, want [2]string) bool {
	for _, p := range pairs {
		if p == want {
			return true
		}
	}
	return false
}
