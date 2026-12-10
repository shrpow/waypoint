package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

func TestScenarioInitThenPlanAGraph(t *testing.T) {
	c := newInProcHarness(t)

	out := c.ok("init")
	if !strings.Contains(out, "AGENTS.md  written") {
		t.Fatalf("unexpected init output:\n%s", out)
	}
	added := c.ok("add", "parse the header", "--invariant", "go test ./auth -run TestParse")
	handle := strings.Fields(strings.SplitN(added, "\n", 2)[0])[0]

	doc := c.json("status", "--json")
	nodes := doc["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("status shows %d nodes, want 1", len(nodes))
	}
	node := nodes[0].(map[string]any)
	if node["short"] != handle || node["status"] != "READY" || node["workable"] != true {
		t.Errorf("unexpected node view: %v", node)
	}
	if node["id"] == nil || len(node["id"].(string)) != 36 {
		t.Errorf("--json must give full uuids, got %v", node["id"])
	}
	if node["max_attempts"] != float64(3) {
		t.Errorf("max_attempts = %v, want 3", node["max_attempts"])
	}
	if doc["next_command"] != "wp start "+handle {
		t.Errorf("next_command = %v", doc["next_command"])
	}

	// A dependency given by the full uuid, plus a second parent given the same way: the printed
	// handle is a label, only an alias or a uuid addresses a node.
	c.ok("add", "check expiry", "--invariant", "go test ./auth -run TestExpiry", "--after", node["id"].(string))
	expiry := c.json("status", "--json")["nodes"].([]any)[1].(map[string]any)
	c.ok("add", "wire it", "--invariant", "go test ./api -run TestWire",
		"--after", node["id"].(string), "--after", expiry["id"].(string))
	doc = c.json("status", "--json")
	if len(doc["nodes"].([]any)) != 3 {
		t.Fatalf("want 3 nodes, got %v", doc["graph"])
	}
	last := doc["nodes"].([]any)[len(doc["nodes"].([]any))-1].(map[string]any)
	if len(last["parents"].([]any)) != 2 {
		t.Errorf("the integration node has %d parents, want 2", len(last["parents"].([]any)))
	}
	if last["status"] != "PENDING" || last["workable"] != false {
		t.Errorf("integration node = %v, want PENDING and not workable", last["status"])
	}
	if len(doc["unfinished"].([]any)) != 3 {
		t.Errorf("unfinished = %v, want the three non-verified nodes", doc["unfinished"])
	}
}

func TestScenarioStatusRendersLifecycleStates(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	added := c.ok("add", "implement the parser", "--invariant", "go test ./auth -run TestParse")
	handle := strings.Fields(strings.SplitN(added, "\n", 2)[0])[0]

	doc := c.json("status", "--json")
	id := uuid.MustParse(doc["nodes"].([]any)[0].(map[string]any)["id"].(string))
	other := uuid.NewV7()

	// Write the lifecycle the CLI cannot produce until M2 and M3, then read it back.
	l := c.journal("main")
	mustRecord(t, l, ledger.KindNodeAdded, other, ledger.NodeAdded{Intent: "cache keys", Invariant: "go test ./auth -run TestCache"})
	mustRecord(t, l, ledger.KindNodeStarted, id, ledger.NodeStarted{
		Worktree:   filepath.Join(c.dir, ".waypoint", "worktrees", "main", handle),
		BaseCommit: "base1234", Branch: "wp/main/" + handle})
	mustRecord(t, l, ledger.KindNodeCommitted, id, ledger.NodeCommitted{Commit: "snap1"})
	mustRecord(t, l, ledger.KindCheckFailed, id, ledger.CheckFailed{Cmd: "go test", Attempt: 1, Log: "FAIL: expected token, got nil\nexit status 1"})
	mustRecord(t, l, ledger.KindCheckFailed, id, ledger.CheckFailed{Cmd: "go test", Attempt: 2, Log: "still failing"})
	mustRecord(t, l, ledger.KindCheckFailed, id, ledger.CheckFailed{Cmd: "go test", Attempt: 3, Log: "third failure, giving up"})

	text := c.ok("status")
	// The canvas says what state the node is in and what it costs; the log, the sandbox path and the
	// snapshot hash are reported by the commands that act on them.
	for _, want := range []string{"BLOCKED", "tries 3/3"} {
		if !strings.Contains(text, want) {
			t.Errorf("status text is missing %q:\n%s", want, text)
		}
	}
	if !strings.Contains(c.ok("logs", id.String()), "third failure") {
		t.Errorf("wp logs must show the last failing output:\n%s", c.ok("logs", id.String()))
	}
	view := nodeFor(t, c, handle)
	if view["worktree"] == "" || view["commit"] != "snap1" {
		t.Errorf("the document lost the sandbox and the snapshot: %v / %v", view["worktree"], view["commit"])
	}
	doc = c.json("status", "--json")
	human := doc["needs_human"].([]any)
	if len(human) != 1 {
		t.Fatalf("needs_human = %v, want the blocked node", human)
	}
	entry := doc["nodes"].([]any)[0].(map[string]any)
	if entry["status"] != "BLOCKED" || entry["attempts"] != float64(3) {
		t.Errorf("node view = %v %v", entry["status"], entry["attempts"])
	}
	if !strings.Contains(entry["log"].(string), "third failure") {
		t.Errorf("the failing output must reach the agent: %v", entry["log"])
	}
	if entry["attempts"] != float64(3) || entry["attempts_left"] != float64(0) {
		t.Errorf("a spent budget = %v spent / %v left, want 3 and 0 - never a negative number",
			entry["attempts"], entry["attempts_left"])
	}
	// Only the untouched node is work, and it is work as a node object with the budget it still has.
	if open := workableEntries(t, doc["workable"]); len(open) != 1 ||
		open[0]["id"] != other.String() || open[0]["attempts_left"] != float64(graph.MaxAttempts) {
		t.Errorf("workable = %v, want only the untouched node", doc["workable"])
	}
	if fmt.Sprint(doc["workable_handles"]) != fmt.Sprint([]any{graph.Short(other)}) {
		t.Errorf("workable_handles = %v, want the handle of the untouched node", doc["workable_handles"])
	}
	if !strings.Contains(c.ok("status"), "needs a human") {
		t.Error("a blocked node must be surfaced as needing a human")
	}
}

func TestScenarioReviewGate(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	added := c.ok("add", "touch the public API", "--invariant", "go test ./api -run TestAPI", "--review")
	handle := strings.Fields(strings.SplitN(added, "\n", 2)[0])[0]
	id := uuid.MustParse(c.json("status", "--json")["nodes"].([]any)[0].(map[string]any)["id"].(string))

	l := c.journal("main")
	mustRecord(t, l, ledger.KindCheckPassed, id, ledger.CheckPassed{Cmd: "go test ./api", DurationMS: 20})
	doc := c.json("status", "--json")
	node := doc["nodes"].([]any)[0].(map[string]any)
	if node["status"] != "REVIEW" {
		t.Fatalf("status = %v, want REVIEW after a passing check with --review", node["status"])
	}
	if len(doc["needs_human"].([]any)) != 1 {
		t.Error("REVIEW must be listed as needing a human")
	}
	if !strings.Contains(c.ok("status"), "wp approve "+handle) {
		t.Error("the hint should name wp approve")
	}
}

func TestScenarioErrorPaths(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	first := c.json("--json", "add", "first node", "--invariant", "true")["node"].(map[string]any)
	second := c.json("--json", "add", "second node", "--invariant", "true")["node"].(map[string]any)
	// The head these two ids share (uuidv7 stamps it from one clock) and the tail the CLI prints.
	shared := strings.ReplaceAll(first["id"].(string), "-", "")[:8]
	handle := second["short"].(string)

	tests := []struct {
		name string
		args []string
		want string
		code int
	}{
		{"unknown command", []string{"frobnicate"}, string(CodeUnknownCmd), exitUser},
		{"missing intent", []string{"add"}, string(CodeBadArgs), exitUser},
		{"missing invariant", []string{"add", "intent"}, string(CodeInvariant), exitUser},
		{"hex prefix", []string{"add", "x", "--invariant", "true", "--after", shared}, string(CodeUnknownNode), exitUser},
		{"dashed prefix", []string{"add", "x", "--invariant", "true", "--after", handle[:4]}, string(CodeUnknownNode), exitUser},
		{"unknown parent", []string{"add", "x", "--invariant", "true", "--after", "ffffffff"}, string(CodeUnknownNode), exitUser},
		{"bad stream name", []string{"--json", "stream", "new", ".."}, string(CodeBadArgs), exitUser},
		{"stream exists", []string{"--json", "stream", "new", "main"}, string(CodeStreamExists), exitUser},
		{"merge with nothing verified", []string{"merge"}, string(CodeState), exitUser},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Codes are part of the contract, so they are asserted through --json.
			code, _, stderr := c.run(append([]string{"--json"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("exit code %d, want %d\n%s", code, tc.code, stderr)
			}
			got := ""
			for _, line := range strings.Split(stderr, "\n") {
				if strings.HasPrefix(line, "{") {
					var doc map[string]any
					if err := json.Unmarshal([]byte(line), &doc); err == nil {
						if e, ok := doc["error"].(map[string]any); ok {
							got, _ = e["code"].(string)
						}
					}
				}
			}
			if got != tc.want {
				t.Errorf("error code = %q, want %q\n%s", got, tc.want, stderr)
			}
		})
	}
}

func TestScenarioVersionAndUsage(t *testing.T) {
	c := newInProcHarness(t)
	if out := c.ok("version"); !strings.Contains(out, version) {
		t.Errorf("wp version = %q", out)
	}
	doc := c.json("--json", "version")
	if doc["wp_version"] != version {
		t.Errorf("json version = %v", doc["wp_version"])
	}
	if out := c.ok("--help"); !strings.Contains(out, "wp add") {
		t.Error("usage must list the commands")
	}
	if _, _, stderr := c.run(); !strings.Contains(stderr, "no command given") && !strings.Contains(stderr, "wp 0") {
		t.Logf("bare wp printed: %s", stderr)
	}
}

func TestScenarioStreamListingCoversBrokenJournals(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	c.ok("add", "healthy", "--invariant", "true")

	broken := filepath.Join(c.dir, ".waypoint", "streams", "broken.jsonl")
	if err := os.WriteFile(broken, []byte("{oops}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	rows := c.json("stream", "list", "--json")["streams"].([]any)
	if len(rows) != 2 {
		t.Fatalf("stream list rows = %d, want 2", len(rows))
	}
	found := false
	for _, row := range rows {
		m := row.(map[string]any)
		if m["feature"] == "broken" {
			found = true
			if m["error"] == nil || m["error"] == "" {
				t.Errorf("the unreadable stream must report an error: %v", m)
			}
		}
	}
	if !found {
		t.Error("the damaged journal is missing from the listing")
	}
	// A damaged stream must not hide the healthy one.
	if !strings.Contains(c.ok("stream", "list"), "main") {
		t.Error("listing should still show the healthy stream")
	}
	// Selecting the broken stream fails with the journal code.
	code, _, stderr := c.run("--json", "status", "-s", "broken")
	if code != exitInternal || !strings.Contains(stderr, string(CodeJournal)) {
		t.Errorf("broken stream: code %d, stderr %s", code, stderr)
	}
}

// journalLineCount counts the records of a stream file.
func (c *harness) journalLineCount(feature string) int {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.dir, ".waypoint", "streams", feature+".jsonl"))
	if err != nil {
		c.t.Fatalf("read journal: %v", err)
	}
	return len(strings.Split(strings.TrimRight(string(raw), "\n"), "\n"))
}

// mustFailExit asserts the exit code of a shell-level run used through the helpers.
func (o outcome) mustFailExit(t *testing.T, want int) {
	t.Helper()
	if o.code != want {
		t.Fatalf("exit code %d, want %d\nstderr:\n%s", o.code, want, o.stderr)
	}
}

func shortCommitsForTest(commits []string) []string {
	out := make([]string, 0, len(commits))
	for _, c := range commits {
		if len(c) > 8 {
			c = c[:8]
		}
		out = append(out, c)
	}
	return out
}

func mustRecord(t *testing.T, l *ledger.Ledger, kind ledger.Kind, node uuid.UUID, data any) {
	t.Helper()
	if _, err := l.Record(kind, node, data); err != nil {
		t.Fatalf("record %s: %v", kind, err)
	}
}
