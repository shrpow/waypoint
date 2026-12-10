package main

import (
	"fmt"
	"strings"
	"testing"
)

// Two promises about the status report live here. The canvas is one flat, uncut row per node, so
// 'wp status --oneline' is retired rather than kept as a second way to say the same thing. And the
// node view names dependencies by the handles a reader types back - UUIDv7 shares its first eight
// characters across a batch, so a list of full uuids says nothing about the graph - with the uuids
// still available beside them.

// addFlagged plans a node with extra flags and returns the full uuid to address it with. The handle
// it is printed by - the alias when it has one - is a separate question, answered by handleOf.
func addFlagged(t *testing.T, c *harness, intent, invariant string, flags ...string) string {
	t.Helper()
	args := append([]string{"add", "--json", intent, "--invariant", invariant}, flags...)
	return c.json(args...)["node"].(map[string]any)["id"].(string)
}

func TestScenarioStatusOnelineIsRefused(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser", "test -f auth/parse.go")
	mid := addNode(t, c, "cover the expiry with a sentence long enough that a sixty rune clip would cut "+
		"the tail of it off, which is the whole complaint about the old compact mode", "true", root)

	// The flag is gone: not accepted-and-refused, but unknown. Keeping a special-case refusal alive
	// meant the parser carried shapes no command takes, and the reference had to describe a museum
	// instead of an interface. What the reader gets is the registry answering the typo.
	for _, args := range [][]string{{"status", "--oneline"}, {"--json", "status", "--oneline"}} {
		code, _, stderr := c.run(args...)
		if code == exitOK || !strings.Contains(stderr, "flag provided but not defined: -oneline") {
			t.Errorf("wp %v must be an unknown option: %d\n%s", args, code, stderr)
		}
		// The hint lists what the command really takes, so the reader is not left guessing.
		if !strings.Contains(stderr, "wp status takes") && !strings.Contains(stderr, "takes:") {
			t.Errorf("the refusal must name the options that exist:\n%s", stderr)
		}
	}
	// A refusal is a read: nothing was written, and the stream is unchanged.
	if got := c.journalLineCount("main"); got != 3 {
		t.Errorf("the refused calls wrote %d records, want the stream line and two nodes", got)
	}

	// What the flag used to buy is now the default: one row per node, in graph order, nothing clipped.
	c.ok("start", root)
	canvas := strings.TrimRight(c.ok("status"), "\n")
	rows := strings.Split(canvas, "\n")
	seen := 0
	for _, line := range rows {
		if strings.HasPrefix(line, root[:8]) || strings.HasPrefix(line, "root") ||
			strings.HasPrefix(line, handleOf(t, c, root)+" ") || strings.HasPrefix(line, handleOf(t, c, mid)+" ") {
			seen++
		}
	}
	if seen != 2 {
		t.Errorf("expected one row per node:\n%s", canvas)
	}
	if !strings.Contains(canvas, "off, which is the whole complaint about the old compact mode") {
		t.Errorf("the default canvas must not clip an intent:\n%s", canvas)
	}
	for _, line := range rows {
		if strings.HasPrefix(line, " ") {
			t.Errorf("no line of the canvas may be indented:\n%q", line)
		}
	}
}

// TestScenarioStatusJsonParentsAreHandles pins the machine half: a node view names its parents by
// the handle a reader recognises, keeps the full uuids under parent_ids, and carries the exact row
// the text mode printed - in every command, because all of them build the view in one place.
func TestScenarioStatusJsonParentsAreHandles(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")

	head := addFlagged(t, c, "parse the token header", "true", "--as", "parse")
	expiry := addFlagged(t, c, "check the expiry", "true", "--after", head)
	// The join is planned by alias and by uuid, which is how a dependency is really written down.
	added := c.json("add", "--json", "wire the api", "--invariant", "true",
		"--after", head, "--after", expiry)
	join := added["node"].(map[string]any)["id"].(string)
	// The three handles those ids are printed by: an alias, and two id tails.
	headHandle, expiryHandle := handleOf(t, c, head), handleOf(t, c, expiry)
	joinHandle := added["node"].(map[string]any)["handle"].(string)

	// The head of a UUIDv7 is a millisecond timestamp: nodes added in one batch share it, so only
	// the tail tells them apart - which is exactly the part the handle keeps.
	ids := map[string]string{}
	for _, n := range statusNodes(t, c.json("status", "--json")) {
		ids[n["handle"].(string)] = n["id"].(string)
		if n["alias"] == "" && !strings.HasSuffix(n["id"].(string), n["handle"].(string)) {
			t.Errorf("the anonymous handle %v is not the tail of %v", n["handle"], n["id"])
		}
	}
	if len(ids) != 3 {
		t.Fatalf("status shows %d nodes, want 3", len(ids))
	}

	nodes := map[string]map[string]any{}
	for _, n := range statusNodes(t, c.json("status", "--json")) {
		nodes[n["handle"].(string)] = n
	}

	if got := nodes[expiryHandle]["parents"]; fmt.Sprint(got) != fmt.Sprint([]any{headHandle}) {
		t.Errorf("parents = %v, want the parent handle [%s]", got, headHandle)
	}
	if got := nodes[joinHandle]["parents"]; fmt.Sprint(got) != fmt.Sprint([]any{headHandle, expiryHandle}) {
		t.Errorf("the join lists %v, want both handles in --after order", got)
	}
	for _, h := range []string{expiryHandle, joinHandle} {
		n := nodes[h]
		parents, _ := n["parents"].([]any)
		pids, ok := n["parent_ids"].([]any)
		if !ok {
			t.Fatalf("%s has no parent_ids: %v", h, keysOf(n))
		}
		if len(pids) != len(parents) {
			t.Errorf("parent_ids holds %d entries, parents %d: nothing may be lost", len(pids), len(parents))
		}
		for i, p := range parents {
			name, isString := p.(string)
			if !isString {
				t.Fatalf("parent %v of %s is not a string", p, h)
			}
			if len(name) == 36 {
				t.Errorf("parent %q of %s is still a whole uuid", name, h)
			}
			if id, isString2 := pids[i].(string); !isString2 || len(id) != 36 {
				t.Errorf("parent_ids[%d] = %v, want a full uuid", i, pids[i])
			}
			// The handle in the document is the handle that resolves to that uuid.
			if got := nodeFor(t, c, name)["id"]; got != pids[i] {
				t.Errorf("parent %q of %s resolves to %v, want %v", name, h, got, pids[i])
			}
		}
	}

	// The uuids themselves survive: nothing about the graph is only in the rendering.
	if got := nodes[expiryHandle]["parent_ids"].([]any)[0]; got != ids[headHandle] {
		t.Errorf("parent_ids = %v, want the parent uuid %v", got, ids[headHandle])
	}

	// One renderer, four commands: status, next, inspect and add must agree about all of it, and
	// every one of them is a read, so the rows below are the rows printed here.
	text := c.ok("status")
	for _, tc := range []struct {
		name string
		doc  map[string]any
	}{
		{"status", c.json("status", "--json")},
		{"next", c.json("next", "--json")},
		{"inspect", c.json("inspect", "--json", join)},
		{"add", added},
	} {
		view := tc.doc["node"]
		if view == nil {
			list, ok := tc.doc["nodes"].([]any)
			if !ok || len(list) == 0 {
				t.Fatalf("%s: no node object in the document: %v", tc.name, keysOf(tc.doc))
			}
			view = list[0]
		}
		node, isMap := view.(map[string]any)
		if !isMap {
			t.Fatalf("%s: the node object is %T", tc.name, view)
		}
		for _, key := range []string{"parents", "parent_ids", "handle", "status", "intent"} {
			if node[key] == nil {
				t.Errorf("%s: the node view is missing %q: %v", tc.name, key, keysOf(node))
			}
		}
		for _, p := range node["parents"].([]any) {
			if len(p.(string)) == 36 {
				t.Errorf("%s: parent %v is a whole uuid, want a handle", tc.name, p)
			}
		}
		// The retired flag is gone from the document too: a script must not be able to read a
		// pre-rendered row out of --json, because the row is the terminal's business.
		if node["oneline"] != nil {
			t.Errorf("%s: the node view still carries a pre-rendered row: %v", tc.name, node["oneline"])
		}
	}

	// The canvas and the document agree on the facts a row is made of: the handle, the status and the
	// whole intent appear in both, in the same words.
	for _, n := range statusNodes(t, c.json("status", "--json")) {
		row := canvasLineOf(t, text, n["handle"].(string))
		if !strings.Contains(row, n["status"].(string)) || !strings.Contains(row, n["intent"].(string)) {
			t.Errorf("the row %q does not carry the document's status or intent", row)
		}
	}

	// The dependency is still spelled out where structure belongs: wp graph draws the edge, and the
	// canvas row of the child keeps the parent's handle available in --json.
	if !strings.Contains(c.ok("graph"), expiryHandle) {
		t.Errorf("wp graph must draw the child:\n%s", c.ok("graph"))
	}
	edges := c.json("graph", "--json")["edges"].([]any)
	found := false
	for _, e := range edges {
		pair := e.([]any)
		if pair[0] == headHandle && pair[1] == expiryHandle {
			found = true
		}
	}
	if !found {
		t.Errorf("the edge %s -> %s is missing from the graph document: %v", headHandle, expiryHandle, edges)
	}

	// An empty stream stays readable rather than printing a header over nothing, and it is one line,
	// not a header waiting for rows that never come.
	fresh := newInProcHarness(t)
	fresh.ok("init")
	out := strings.TrimSpace(fresh.ok("status"))
	if !strings.Contains(out, "no nodes yet") {
		t.Errorf("an empty stream must say so:\n%s", out)
	}
	if len(strings.Split(out, "\n")) > 4 {
		t.Errorf("an empty stream should not print a scaffold:\n%s", out)
	}

	// The canvas is a rendering, not a second source: the document lists the same three nodes with
	// the same handles, in the same order.
	doc := c.json("status", "--json")
	if len(statusNodes(t, doc)) != 3 {
		t.Errorf("status --json shows %d nodes, want 3", len(statusNodes(t, doc)))
	}
	for _, n := range statusNodes(t, doc) {
		if !strings.Contains(c.ok("status"), n["handle"].(string)+" ") {
			t.Errorf("the handle %v is in the document but not on the canvas", n["handle"])
		}
	}

	// The same rule runs downward: both ends of an edge are printed handles, and the uuids stay
	// available. A reader that takes one axis by alias and the other by uuid cannot draw the
	// graph without a second call.
	if got := fmt.Sprint(nodes[headHandle]["children"]); got != fmt.Sprint([]any{expiryHandle, joinHandle}) {
		t.Errorf("children = %v, want the two child handles in the order they were added",
			nodes[headHandle]["children"])
	}
	if got := fmt.Sprint(nodes[headHandle]["child_ids"]); got != fmt.Sprint([]any{
		nodes[expiryHandle]["id"], nodes[joinHandle]["id"]}) {
		t.Errorf("child_ids = %v, want the full uuids of both children", nodes[headHandle]["child_ids"])
	}
	if got := nodes[joinHandle]["parent_ids"].([]any)[0]; got != nodes[headHandle]["id"] {
		t.Errorf("parent_ids = %v, want the full uuid of the head", nodes[joinHandle]["parent_ids"])
	}
}

// canvasLineOf returns the canvas line that renders the given handle.
func canvasLineOf(t *testing.T, text, handle string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, handle+" ") {
			return line
		}
	}
	t.Fatalf("no row for %q in:\n%s", handle, text)
	return ""
}

// TestRetiredSurfaceIsGone is the cut, verified from the registry outward. The mechanism that let a
// command accept an option only to refuse it is gone: no retired list, no accepted spelling that no
// behaviour implements, and no reference paragraph explaining an interface that cannot be used.
func TestRetiredSurfaceIsGone(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The parser does not know the dead spellings at all.
	for _, args := range [][]string{
		{"status", "--oneline"},
		{"--json", "merge", "--force"},
		{"fork", "x", "y", "--limit", "2"},
	} {
		code, _, stderr := c.run(args...)
		if code == exitOK || !strings.Contains(stderr, "flag provided but not defined") {
			t.Errorf("wp %v must be an unknown flag, not a kept refusal: %d\n%s", args, code, stderr)
		}
	}

	// The registry itself is clean: an option that exists only to error is not in it.
	for _, spec := range flagSpecs {
		switch spec.name {
		case "oneline", "limit":
			t.Errorf("the registry still carries the retired option --%s", spec.name)
		}
	}
	if merge := commands["merge"]; merge.takes("force") {
		t.Error("wp merge still declares --force")
	}
	if status := commands["status"]; len(status.bools) != 0 {
		t.Errorf("wp status declares %v, want the report to need no options", status.bools)
	}

	// And the reference says nothing about them, so a reader cannot be told about a thing they cannot
	// type. The retired paragraph is gone with the retired flags.
	for _, topic := range docsTopics {
		for _, gone := range []string{"--oneline", "merge --force", "--limit"} {
			if strings.Contains(topic.body, gone) {
				t.Errorf("wp docs %s still mentions %q", topic.name, gone)
			}
		}
	}
}
