package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waypoint/internal/ledger"
)

// wp rm --dry-run answers "what would this remove" before the cascade happens. The cascade itself is
// legal (a node with children needs --force, and --force takes the subtree), so the only defence an
// operator has is the list: it must name every node that goes, in the order the journal would record
// them, say whether --force is needed, and show which resources are released - and it must be a read.

// handleOrder pulls the handles out of a list of node views, in the order they were written.
func handleOrder(t *testing.T, list []any) []string {
	t.Helper()
	out := make([]string, 0, len(list))
	for _, item := range list {
		view, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("would_remove holds %T, want node views", item)
		}
		out = append(out, view["handle"].(string))
	}
	return out
}

func TestScenarioRmDryRunListsDescendants(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// A chain (root -> middle -> leaf) plus a branch off the middle (side), so the preview has to
	// prove it walks the whole subtree and not just one line of it.
	root := handleOf(t, c, addNode(t, c, "parse the header", "test -f a.txt"))
	middle := handleOf(t, c, addNode(t, c, "validate expiry", "test -f a.txt", root))
	side := handleOf(t, c, addNode(t, c, "log the attempt", "test -f a.txt", middle))
	leaf := handleOf(t, c, addNode(t, c, "sign tokens", "test -f a.txt", middle))
	buildNode(t, c, root, "a.txt", "header\n")
	sandbox := strings.TrimSpace(c.ok("start", middle))

	before := c.journalLineCount("main")
	head := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD"))
	branches := gitOut(t, c, "branch", "--list", "wp/*")
	worktrees := gitOut(t, c, "worktree", "list")

	// A preview is a read: the same graph a bare 'wp rm' refuses to touch answers it with exit 0.
	doc := c.json("rm", "--json", "--dry-run", root)
	if doc["stream"] != "main" || doc["dry_run"] != true {
		t.Fatalf("preview envelope = %v", doc)
	}
	target, _ := doc["node"].(map[string]any)
	if target == nil || target["handle"] != root || target["status"] != "VERIFIED" ||
		target["intent"] != "parse the header" {
		t.Errorf("the preview must describe the target: %v", doc["node"])
	}
	if doc["descendant_count"] != float64(3) || len(doc["would_remove"].([]any)) != 4 {
		t.Fatalf("would_remove = %v, want the target and 3 descendants", doc["would_remove"])
	}
	// Leaves first, exactly the order RemoveNode writes: the preview predicts the journal.
	want := strings.Join([]string{leaf, side, middle, root}, ",")
	if got := strings.Join(handleOrder(t, doc["would_remove"].([]any)), ","); got != want {
		t.Errorf("would_remove order = %s, want %s (leaves first)", got, want)
	}
	if doc["requires_force"] != true {
		t.Error("a node with children must report that --force is required")
	}
	if doc["next_command"] != "wp rm --force "+root {
		t.Errorf("next_command = %v, want the typeable cascade", doc["next_command"])
	}
	// Nothing of this graph reached the branch, so nothing is applied and no staged work is at risk.
	if len(doc["applied"].([]any)) != 0 {
		t.Errorf("applied = %v, want none", doc["applied"])
	}
	if doc["destroys_staged"] != false {
		t.Errorf("destroys_staged = %v, want false", doc["destroys_staged"])
	}
	// The resources are listed per node: the running sandbox is the one an operator would miss.
	found := false
	for _, item := range doc["resources"].([]any) {
		res := item.(map[string]any)
		if res["node"] != middle {
			continue
		}
		found = true
		if res["sandbox"] == "" || res["branch"] == "" {
			t.Errorf("the resources of a RUNNING node must be named: %v", res)
		}
	}
	if !found {
		t.Errorf("resources must cover every removed node: %v", doc["resources"])
	}

	// The proof that a preview writes nothing: the journal, the sandboxes and the branches are the
	// ones that were there before the command ran.
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("wp rm --dry-run appended %d record(s), want 0", after-before)
	}
	if got := journalKinds(t, c, "main")[ledger.KindNodeRemoved]; got != 0 {
		t.Errorf("the preview recorded %d NODE_REMOVED record(s), want 0", got)
	}
	if _, err := os.Stat(sandbox); err != nil {
		t.Errorf("the preview destroyed a sandbox: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "worktrees")); err != nil {
		t.Errorf("the preview removed the sandbox tree: %v", err)
	}
	if got := strings.TrimSpace(gitOut(t, c, "rev-parse", "HEAD")); got != head {
		t.Errorf("the preview moved HEAD from %s to %s", head, got)
	}
	if got := gitOut(t, c, "branch", "--list", "wp/*"); got != branches {
		t.Errorf("the preview moved the node branches:\nbefore:\n%s\nafter:\n%s", branches, got)
	}
	if got := gitOut(t, c, "worktree", "list"); got != worktrees {
		t.Errorf("the preview touched the worktrees:\nbefore:\n%s\nafter:\n%s", worktrees, got)
	}
	if len(statusNodes(t, c.json("status", "--json"))) != 4 {
		t.Error("the preview removed nodes from the graph")
	}

	// The human answer: the target first, then its descendants with their layer, the counts, whether
	// --force is needed and the command that would do it.
	human := c.ok("rm", "--dry-run", root)
	for _, wantLine := range []string{
		"wp rm would remove 4 node(s) from stream main",
		"count: 1 target + 3 descendant(s) = 4 node(s)",
		"--force: required, " + root + " has 1 child(ren)",
		"parse the header", "validate expiry", "sign tokens", "log the attempt",
		"removal order (leaves first): " + leaf + ", " + side + ", " + middle + ", " + root,
		"sandbox .waypoint/worktrees", "branch wp/main",
		"nothing was changed; to do it: wp rm --force " + root,
	} {
		if !strings.Contains(human, wantLine) {
			t.Errorf("the preview is missing %q:\n%s", wantLine, human)
		}
	}
	if strings.Index(human, root) > strings.Index(human, leaf) {
		t.Errorf("the target must be listed before its descendants:\n%s", human)
	}
	if !strings.Contains(human, "layer 2") {
		t.Errorf("a descendant must show its layer:\n%s", human)
	}

	// And the refusal the preview replaces still has to point at it - both of the ways a bare
	// 'wp rm' refuses here: the blocking children and the VERIFIED change.
	for _, args := range [][]string{{"rm", root}, {"rm", middle}} {
		code, _, stderr := c.run(append([]string{"--json"}, args...)...)
		if code != exitUser || !strings.Contains(stderr, "wp rm --dry-run") {
			t.Fatalf("wp %v must offer the preview: %d\n%s", args, code, stderr)
		}
	}
	if _, _, stderr := c.run("--json", "rm", middle); !strings.Contains(stderr, "has 2 child(ren)") {
		t.Errorf("the children refusal must stay exact:\n%s", stderr)
	}

	// A preview is a read, so it is allowed where a write is not: an agent inside a sandbox can ask
	// what dropping its own node would take with it, and the real removal stays refused there.
	if code, _, stderr := c.runAt(sandbox, "--json", "rm", "--dry-run", root); code != exitOK {
		t.Errorf("wp rm --dry-run from a sandbox = %d\n%s", code, stderr)
	}
	if code, _, stderr := c.runAt(sandbox, "--json", "rm", root); code != exitUser ||
		!strings.Contains(stderr, "node sandbox") {
		t.Errorf("the real wp rm must stay refused in a sandbox: %d\n%s", code, stderr)
	}
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("the previews above appended %d record(s), want 0", after-before)
	}

	// A leaf with nothing waiting for it previews as a plain removal: no force, no cascade.
	quiet := c.json("rm", "--json", "--dry-run", leaf)
	if quiet["requires_force"] != false || quiet["descendant_count"] != float64(0) ||
		quiet["next_command"] != "wp rm "+leaf {
		t.Errorf("preview of a leaf node = %v", quiet)
	}
	if got := handleOrder(t, quiet["would_remove"].([]any)); len(got) != 1 || got[0] != leaf {
		t.Errorf("would_remove of a leaf = %v, want only itself", got)
	}
}

// The preview must reuse the applied/staged detection of the real removal, not a guess of it: the
// question an operator asks before --force is "does this drop work that only the index holds?".
func TestScenarioRmDryRunReportsAppliedAndStagedWork(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	done := handleOf(t, c, addNode(t, c, "add the data file", "test -f a.txt"))
	child := handleOf(t, c, addNode(t, c, "use the data file", "test -f a.txt", done))
	buildNode(t, c, done, "a.txt", "hello\n")

	partial := c.json("--json", "merge", "--partial")
	if partial["partial"] != true {
		t.Fatalf("merge = %v, want a partial assembly", partial)
	}
	before := c.journalLineCount("main")

	doc := c.json("rm", "--json", "--dry-run", done)
	if doc["requires_force"] != true {
		t.Error("a VERIFIED node needs --force, the preview must say so")
	}
	if doc["destroys_staged"] != true {
		t.Errorf("destroys_staged = %v, want true: a.txt is staged and only this node produces it", doc)
	}
	applied := []string{}
	for _, item := range doc["applied"].([]any) {
		applied = append(applied, item.(string))
	}
	if strings.Join(applied, ",") != done {
		t.Errorf("applied = %v, want %s", applied, done)
	}
	if got := handleOrder(t, doc["would_remove"].([]any)); strings.Join(got, ",") != child+","+done {
		t.Errorf("would_remove = %v, want the child and the target", got)
	}
	human := c.ok("rm", "--dry-run", done)
	for _, want := range []string{"staged work destroyed: 1 file(s) (a.txt)", "applied"} {
		if !strings.Contains(human, want) {
			t.Errorf("the preview must state the loss: %q\n%s", want, human)
		}
	}

	// Nothing was written and nothing was staged away.
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("wp rm --dry-run appended %d record(s), want 0", after-before)
	}
	if got := strings.TrimSpace(gitOut(t, c, "diff", "--cached", "--name-only")); got != "a.txt" {
		t.Errorf("the preview changed the index, it holds %q, want a.txt", got)
	}
	if _, err := os.Stat(filepath.Join(c.dir, "a.txt")); err != nil {
		t.Errorf("the preview deleted staged work: %v", err)
	}
	for _, h := range []string{done, child} {
		if nodeFor(t, c, h) == nil {
			t.Errorf("node %s left the graph", h)
		}
	}
}
