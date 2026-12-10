package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// wp rm and node aliases: the two ways a stream gets tidied up. Removal must clean wp's own
// resources and leave the developer's tree alone; an alias must resolve everywhere an id does.

func TestScenarioRmRemovesANodeAndCleansItsResources(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("add", "parse the header", "--invariant", "test -f shared.txt", "--as", "parser")
	child := addNode(t, c, "use the parser", "test -f shared.txt", "parser")
	// The parent has to be verified before its child can be started, and buildNode addresses it
	// by alias, which is the point of having one.
	buildNode(t, c, "parser", "shared.txt", "helper v1\n")
	sandbox := strings.TrimSpace(c.ok("start", child))
	before := gitOut(t, c, "status", "--porcelain")
	branch := nodeFor(t, c, child)["branch"].(string)
	if branch == "" {
		t.Fatal("the node must have a temporary branch to clean up")
	}
	childHandle := handleOf(t, c, child)

	doc := c.json("rm", "--json", child)
	node, _ := doc["node"].(map[string]any)
	// The object a removal returns is the last state the stream agreed the node had: it cannot
	// describe a node that no longer exists.
	if node["short"] != childHandle || node["status"] != "RUNNING" {
		t.Errorf("rm must return the last state of the node: %v", doc["node"])
	}
	if node["started_at"] == "" || node["sandbox"] == "" {
		t.Errorf("the returned view carries the running telemetry: %v", node)
	}
	if node["id"] == "" || len(node["id"].(string)) != 36 {
		t.Error("the returned object is a full node view, with the uuid")
	}
	if doc["removed_count"] != float64(1) || len(doc["removed"].([]any)) != 1 {
		t.Errorf("removed = %v, want one node", doc["removed"])
	}
	if doc["node_count"] != float64(1) {
		t.Errorf("node_count = %v, want the parent to remain", doc["node_count"])
	}

	// The sandbox and the temporary branch are wp's, and they go with the node.
	if _, err := os.Stat(sandbox); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sandbox directory is still there: %v", err)
	}
	if out := gitOut(t, c, "branch", "--list", branch); strings.TrimSpace(out) != "" {
		t.Errorf("the branch %s survived the removal", branch)
	}
	// The developer's tree was never touched.
	if out := gitOut(t, c, "status", "--porcelain"); out != before {
		t.Errorf("wp rm changed the working tree:\nbefore:\n%s\nafter:\n%s", before, out)
	}

	// The journal holds the facts, not the status.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeRemoved] != 1 {
		t.Errorf("NODE_REMOVED records = %d, want 1 (%v)", kinds[ledger.KindNodeRemoved], kinds)
	}
	if kinds[ledger.KindWorktreeRemoved] != 1 {
		t.Errorf("the deleted sandbox must be recorded: %v", kinds)
	}

	human := c.ok("status")
	if strings.Contains(human, "use the parser") {
		t.Errorf("status still lists the removed node:\n%s", human)
	}
	if !strings.Contains(human, "parser") {
		t.Error("status must show the alias of the node that remains")
	}
}

func TestScenarioRmCascadesOnlyWithForce(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := handleOf(t, c, addNode(t, c, "parse the header", "test -f a.txt"))
	middle := addNode(t, c, "validate expiry", "test -f a.txt", root)
	leaf := handleOf(t, c, addNode(t, c, "sign tokens", "test -f a.txt", middle))
	// The three handles the refusal and the removal report are printed, not typed.
	rootHandle, middleHandle, leafHandle := handleOf(t, c, root), handleOf(t, c, middle), handleOf(t, c, leaf)

	// A node others depend on cannot be dropped quietly. The refusal counts the direct children -
	// what it then lists - while the hint counts the whole subtree. Two numbers, two words.
	code, _, stderr := c.run("--json", "rm", root)
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) ||
		!strings.Contains(stderr, "has 1 child(ren): "+middleHandle) {
		t.Fatalf("removing a parent without --force = %d\n%s", code, stderr)
	}
	if strings.Contains(stderr, "descendant") {
		t.Errorf("children must not be called descendants:\n%s", stderr)
	}
	if !strings.Contains(stderr, "removes it and 2 dependent node(s)") ||
		!strings.Contains(stderr, leafHandle) {
		t.Errorf("the --force hint must count and name the whole subtree:\n%s", stderr)
	}
	// The refusal points at the preview, and the preview names the very same subtree without
	// touching it - which is the whole reason it exists.
	if !strings.Contains(stderr, "wp rm --dry-run") {
		t.Error("a cascade refusal must offer 'wp rm --dry-run'")
	}
	preview := c.json("rm", "--json", "--dry-run", root)
	if preview["descendant_count"] != float64(2) || preview["requires_force"] != true {
		t.Errorf("the preview must count the cascade and ask for --force: %v", preview)
	}
	if got := preview["would_remove"].([]any); len(got) != 3 ||
		got[0].(map[string]any)["handle"] != leaf ||
		got[2].(map[string]any)["handle"] != root {
		t.Errorf("the preview lists the subtree in removal order: %v", got)
	}
	if len(statusNodes(t, c.json("status", "--json"))) != 3 {
		t.Error("neither the preview nor the refused removal may touch the graph")
	}

	docs := c.json("rm", "--json", root, "--force")
	if docs["removed_count"] != float64(3) || docs["cascade"] != true {
		t.Fatalf("cascade removal = %v", docs["removed"])
	}
	// Leaves first, so every NODE_REMOVED record addresses a node nobody waits for.
	order := []string{}
	for _, item := range docs["removed"].([]any) {
		order = append(order, item.(map[string]any)["short"].(string))
	}
	if strings.Join(order, ",") != leafHandle+","+middleHandle+","+rootHandle {
		t.Errorf("removal order = %v, want %s, %s, %s", order, leafHandle, middleHandle, rootHandle)
	}

	empty := c.json("status", "--json")
	if empty["node_count"] != float64(0) || len(statusNodes(t, empty)) != 0 {
		t.Errorf("the stream should be empty now: %v", empty["node_count"])
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeRemoved] != 3 {
		t.Errorf("each removed node needs its own record: %v", kinds)
	}
	human := c.ok("status")
	if !strings.Contains(human, "no nodes yet") {
		t.Errorf("status after removing everything:\n%s", human)
	}
}

func TestScenarioRmRefusesToDropVerifiedWorkWithoutForce(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	done := addNode(t, c, "write the helper", "test -f shared.txt")
	buildNode(t, c, done, "shared.txt", "helper v1\n")
	if statuses(t, c)[done] != "VERIFIED" {
		t.Fatalf("precondition: %v", statuses(t, c))
	}

	code, _, stderr := c.run("--json", "rm", done)
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) ||
		!strings.Contains(stderr, "VERIFIED") {
		t.Fatalf("removing a verified node without --force = %d\n%s", code, stderr)
	}

	doc := c.json("rm", "--json", done, "--force")
	found := false
	for _, item := range doc["warnings"].([]any) {
		if strings.Contains(item.(string), "not applied anywhere") {
			found = true
		}
	}
	if !found {
		t.Errorf("dropping verified work that was never merged must be stated: %v", doc["warnings"])
	}
}

func TestScenarioRmGuards(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f shared.txt")

	if code, _, stderr := c.run("--json", "rm", "deadbeef"); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("rm of an unknown node: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "rm"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("rm without an id: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "rm", node, "extra"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("rm with two ids: %d\n%s", code, stderr)
	}
	// A preview resolves ids and arguments exactly like the removal it previews, and answers with
	// exit 0 instead of a refusal: it is a read.
	if code, _, stderr := c.run("--json", "rm", "--dry-run", node); code != exitOK ||
		strings.Contains(stderr, string(CodeState)) {
		t.Errorf("rm --dry-run of a plain node = %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "rm", "--dry-run", "deadbeef"); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("rm --dry-run of an unknown node: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "rm", "--dry-run"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("rm --dry-run without an id: %d\n%s", code, stderr)
	}
	if len(statusNodes(t, c.json("status", "--json"))) != 1 {
		t.Error("the previews above must leave the node alone")
	}
	// Removing the same node twice is not a failure the second time around: the id is simply
	// gone from the graph, and wp says so.
	c.ok("rm", node)
	if code, _, stderr := c.run("--json", "rm", node); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("a repeated rm = %d\n%s", code, stderr)
	}
	if len(statusNodes(t, c.json("status", "--json"))) != 0 {
		t.Error("the stream should hold no nodes now")
	}
}

func TestScenarioAddAliasResolvesEverywhere(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	out := c.ok("add", "parse the header", "--invariant", "test -f go.mod", "--as", "parse")
	if !strings.Contains(out, "alias     parse") {
		t.Errorf("add must report the alias it took:\n%s", out)
	}
	if !strings.Contains(out, "wp start parse") {
		t.Errorf("the hint should be typeable as the alias:\n%s", out)
	}
	view := nodeFor(t, c, "parse")
	if view["alias"] != "parse" || view["handle"] != "parse" {
		t.Errorf("the node view must carry the alias: %v", view)
	}
	id := view["id"].(string)

	// An alias works wherever an id does, including --after and the id-taking commands.
	child := c.json("add", "--json", "use the parser", "--invariant", "test -f shared.txt", "--after", "parse")
	parents, _ := child["parents"].([]any)
	if len(parents) != 1 || parents[0].(map[string]any)["id"] != id {
		t.Errorf("--after parse resolved to %v, want %s", child["parents"], id)
	}
	sandbox := strings.TrimSpace(c.ok("start", "parse"))
	if !fileExists(sandbox) {
		t.Error("wp start by alias must produce a sandbox")
	}
	if doc := c.json("verify", "--json", "parse"); doc["status"] != "VERIFIED" {
		t.Errorf("wp verify by alias: %v", doc["status"])
	}
	if inspected := c.json("inspect", "--json", "parse")["node"].(map[string]any)["id"]; inspected != id {
		t.Errorf("wp inspect by alias resolved to %v", inspected)
	}
	if !strings.Contains(c.ok("status"), "parse the header") {
		t.Error("status must still list the node")
	}

	// Guards on the shape and the namespace.
	for _, bad := range []string{" ", "two words", "with/slash", strings.Repeat("x", 33)} {
		if code, _, stderr := c.run("--json", "add", "a node", "--invariant", "true", "--as", bad); code != exitUser ||
			!strings.Contains(stderr, string(CodeBadArgs)) {
			t.Errorf("--as %q must be refused: %d\n%s", bad, code, stderr)
		}
	}
	if code, _, stderr := c.run("--json", "add", "another", "--invariant", "true", "--as", "parse"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("a duplicate alias must be refused: %d\n%s", code, stderr)
	}
	// A name that already resolves to an id by hex would be ambiguous, so it is refused too.
	shadow := strings.ReplaceAll(id, "-", "")[:8]
	if code, _, stderr := c.run("--json", "add", "another", "--invariant", "true", "--as", shadow); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("an alias shadowing a node id must be refused: %d\n%s", code, stderr)
	}

	// Removing a node frees its name: the journal keeps the old node by uuid, and the next atom
	// may well be the same idea done properly.
	c.ok("rm", "parse", "--force")
	reused := c.json("add", "--json", "parse the JWT header", "--invariant", "test -f go.mod", "--as", "parse")
	reborn := reused["node"].(map[string]any)
	if reborn["alias"] != "parse" || reborn["id"] == id {
		t.Errorf("the freed alias must name a new node: %v", reborn)
	}
	// The old node left the graph but not the journal: its records still name it by uuid, and the
	// alias now belongs to the new one.
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeRemoved] != 2 || kinds[ledger.KindNodeAdded] != 3 {
		t.Errorf("journal kinds = %v, want three additions and a cascade of two removals", kinds)
	}
	// The removed node is unreachable by handle, which is what the uuid in the record is for.
	if code, _, stderr := c.run("--json", "inspect", id); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("inspecting a removed node = %d\n%s", code, stderr)
	}
	// One node answers to the name, and it is the new one.
	c.ok("status")
	nodes := c.json("status", "--json")["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["id"] != reborn["id"] {
		t.Errorf("the stream holds %v, want only the node that took the alias back", nodes)
	}
}
