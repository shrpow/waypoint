package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// keysOf names the fields of a document for a failure message that tells the reader what was there.
func keysOf(doc map[string]any) []string {
	out := make([]string, 0, len(doc))
	for k := range doc {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// A VERIFIED node whose parent moved is green and unmergeable at the same time. The whole point of
// the drift axis is that the operator meets it in the three places they already look: the graph,
// the work queue, and the merge preview.

const fixedParser = "package auth\n\nimport \"strings\"\n\n// Parse returns the token header.\nfunc Parse(token string) string {\n\treturn strings.Split(token, \".\")[0]\n}\n"

// driftedStream verifies a parent and its child, then re-verifies the parent onto a new snapshot.
// The child keeps VERIFIED - nothing about its requirement changed - and gains a base that no
// longer exists in the graph.
func driftedStream(t *testing.T) (*harness, string, string) {
	t.Helper()
	c := newGoProject(t)
	c.ok("init")
	parent := addNode(t, c, "fix the parser", "go test ./auth -run TestParse -count=1")
	child := addNode(t, c, "test the header", "go test ./auth -run TestExpiry -count=1", parent)

	ps := strings.TrimSpace(c.ok("start", parent))
	writeFile(t, ps+"/auth/parse.go", fixedParser)
	c.ok("verify", parent)
	c.ok("start", child)
	c.ok("verify", child)
	first := nodeFor(t, c, parent)["commit"].(string)

	writeFile(t, ps+"/auth/clock.go",
		"package auth\n\n// Skew is the tolerated clock difference in seconds.\nfunc Skew() int { return 30 }\n")
	c.ok("verify", parent)
	if nodeFor(t, c, parent)["commit"] == first {
		t.Fatal("precondition: re-verifying the parent must move its snapshot")
	}
	if got := nodeFor(t, c, child)["status"]; got != "VERIFIED" {
		t.Fatalf("child status = %v, want VERIFIED: a moved parent does not unprove a child", got)
	}
	return c, parent, child
}

func TestScenarioStatusWarnsAboutDrift(t *testing.T) {
	c, parent, child := driftedStream(t)
	parentHandle, childHandle := handleOf(t, c, parent), handleOf(t, c, child)

	text := c.ok("status")
	if !strings.Contains(text, "base drifted: "+childHandle+" (VERIFIED) from "+parentHandle) {
		t.Errorf("wp status must name the drifted node and the parent that moved:\n%s", text)
	}
	if !strings.Contains(text, "next: wp replay "+childHandle) {
		t.Errorf("wp status must offer the command that fixes it:\n%s", text)
	}
	if strings.Contains(text, "base drifted: "+parentHandle) {
		t.Errorf("the parent itself has nothing to rebase:\n%s", text)
	}

	drifted := nodeFor(t, c, child)
	if drifted["needs_rebase"] != true {
		t.Errorf("needs_rebase = %v, want true", drifted["needs_rebase"])
	}
	if from, _ := drifted["drifted_from"].([]any); len(from) != 1 || from[0] != parentHandle {
		t.Errorf("drifted_from = %v, want the parent by the handle a reader recognises", drifted["drifted_from"])
	}
	if got := drifted["status"]; got != "VERIFIED" {
		t.Errorf("status = %v, want the lifecycle axis untouched", got)
	}
	if got := nodeFor(t, c, parent)["needs_rebase"]; got != nil {
		t.Errorf("a node with no drift must not carry the field at all, got %v", got)
	}
}

func TestScenarioNextListsNeedsRebase(t *testing.T) {
	c, parent, child := driftedStream(t)
	parentHandle, childHandle := handleOf(t, c, parent), handleOf(t, c, child)

	// Everything is verified, so 'wp next' has no work to offer - and that is exactly the moment
	// the drift must not be silent.
	code, stdout, stderr := c.run("--json", "next")
	if code != exitOK {
		t.Fatalf("wp next --json exited %d\n%s", code, stderr)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, stdout)
	}
	list, ok := doc["needs_rebase"].([]any)
	if !ok {
		t.Fatalf("next --json has no needs_rebase section: %v", keysOf(doc))
	}
	if len(list) != 1 {
		t.Fatalf("needs_rebase holds %d nodes, want the one drifted child: %v", len(list), list)
	}
	node := list[0].(map[string]any)
	for _, field := range []string{"id", "short", "alias", "status", "commit", "drifted_from", "command"} {
		if node[field] == nil {
			t.Errorf("needs_rebase[0] is missing %q: %v", field, node)
		}
	}
	if node["handle"] != childHandle || node["status"] != "VERIFIED" {
		t.Errorf("needs_rebase[0] = %v/%v, want the child and VERIFIED", node["handle"], node["status"])
	}
	if node["command"] != "wp replay "+childHandle {
		t.Errorf("command = %v, want the one command that clears the drift", node["command"])
	}
	if got := node["drifted_from"].([]any)[0]; got != parentHandle {
		t.Errorf("drifted_from = %v, want the parent handle %s", got, parentHandle)
	}

	// In text the section is a stop, not a line in the work table.
	if _, _, stderr := c.run("next"); !strings.Contains(stderr, "needs a rebase (1)") {
		t.Errorf("wp next must state the rebase work:\n%s", stderr)
	}

	// A stream with nothing drifted says nothing about it.
	quiet := newGoProject(t)
	quiet.ok("init")
	addNode(t, quiet, "fix the parser", "go test ./auth -run TestParse -count=1")
	if list := quiet.json("next", "--json")["needs_rebase"].([]any); len(list) != 0 {
		t.Errorf("a stream with no drift lists %v, want none", list)
	}
}

func TestScenarioMergeDryRunReportsDrift(t *testing.T) {
	c, parent, child := driftedStream(t)
	parentHandle, childHandle := handleOf(t, c, parent), handleOf(t, c, child)

	doc := c.json("merge", "--dry-run", "--json")
	list, ok := doc["drifted"].([]any)
	if !ok {
		t.Fatalf("merge --dry-run --json has no drifted section: %v", keysOf(doc))
	}
	if len(list) != 1 || list[0].(map[string]any)["handle"] != childHandle {
		t.Errorf("drifted = %v, want the one child that stands on a moved base", list)
	}

	// The preview keeps its exit code: drift is a warning about a merge that may still succeed.
	code, stdout, stderr := c.run("merge", "--dry-run")
	if code != exitOK {
		t.Fatalf("a drifted graph must still preview, exited %d\n%s\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "stand on parent snapshots that moved") ||
		!strings.Contains(stderr, childHandle) {
		t.Errorf("the preview must warn about drift:\n%s", stderr)
	}
	if !strings.Contains(stderr, "wp replay") {
		t.Errorf("the warning must name the fix:\n%s", stderr)
	}
	// The parent is the reason, so it must be readable from the warning path too.
	if !strings.Contains(c.ok("inspect", child), parentHandle) {
		t.Errorf("wp inspect of a drifted node should show the parent it waits on")
	}
}
