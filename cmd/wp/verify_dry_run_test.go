package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

// 'wp verify --dry-run' is the run an agent makes while it is still thinking. It proves the sandbox as it
// stands and accepts the consequence of nothing: no snapshot, no status move, no spent attempt -
// and still one record, so a later reader can see that the node was proved at a given state.

// checkFixedParse is the working parser the node is asked to write.
const checkFixedParse = "package auth\n\nimport \"strings\"\n\n// Parse returns the token header.\nfunc Parse(token string) string {\n\treturn strings.Split(token, \".\")[0]\n}\n"

func TestScenarioVerifyDryRunRunsInvariantWithoutSnapshot(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "fix the parser", "go test ./auth -run TestParse -count=1")
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, filepath.Join(sandbox, "auth/parse.go"), checkFixedParse)

	before := nodeFor(t, c, node)
	if before["status"] != "RUNNING" {
		t.Fatalf("status = %v, want RUNNING", before["status"])
	}
	if got := before["commit"]; got != "" {
		t.Fatalf("commit = %v, want no snapshot before the first verify", got)
	}
	lines := c.journalLineCount("main")

	code, out, errout := c.run("verify", "--dry-run", node)
	if code != exitOK {
		t.Fatalf("check exited %d\n%s\n%s", code, out, errout)
	}
	if !strings.Contains(strings.ToLower(out), "pass") {
		t.Fatalf("check output:\n%s\n---\n%s", out, errout)
	}

	after := nodeFor(t, c, node)
	if after["status"] != "RUNNING" {
		t.Errorf("status = %v, want the node left where it was", after["status"])
	}
	if got := after["commit"]; got != "" {
		t.Errorf("commit = %v, want no snapshot: 'wp verify --dry-run' proves, it does not record", got)
	}
	if got := after["attempts"]; got != float64(0) {
		t.Errorf("attempts = %v, want none spent", got)
	}

	// The branch is untouched: the work is still uncommitted in the sandbox.
	branchHead := strings.TrimSpace(gitIn(t, c.dir, "rev-list", "--count", before["branch"].(string)))
	if count := strings.TrimSpace(gitIn(t, sandbox, "rev-list", "--count", "HEAD")); count != branchHead {
		t.Errorf("the node branch moved: %s commits, want the base at %s", count, branchHead)
	}

	// The run is in the journal, and only that run.
	kinds := map[string]int{}
	for _, item := range c.json("inspect", node, "--json")["node"].(map[string]any)["history"].([]any) {
		kinds[item.(map[string]any)["type"].(string)]++
	}
	if kinds["CHECK_RAN"] != 1 {
		t.Errorf("history = %v, want one CHECK_RAN", kinds)
	}
	if kinds["CHECK_PASSED"] != 0 || kinds["NODE_COMMITTED"] != 0 {
		t.Errorf("a check must not record proof: %v", kinds)
	}
	if got := c.journalLineCount("main"); got != lines+1 {
		t.Errorf("the journal grew by %d records, want the single audit line", got-lines)
	}

	// And the proof still has to be earned with 'wp verify'.
	c.ok("verify", node)
	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Errorf("status = %v, want VERIFIED after the real run", got)
	}
}

func TestScenarioVerifyDryRunLeavesStatusAndBudget(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "guard the endpoint", "grep -q GATE api.go")
	sandbox := strings.TrimSpace(c.ok("start", node))

	// Spend one attempt honestly: a failing invariant, then the fix.
	writeFile(t, filepath.Join(sandbox, "api.go"), "// not yet\n")
	c.run("verify", node)
	once := nodeFor(t, c, node)
	if once["status"] != "HEALING" || once["attempts"] != float64(1) {
		t.Fatalf("precondition: %v %v, want HEALING after one spent attempt",
			once["status"], once["attempts"])
	}
	writeFile(t, filepath.Join(sandbox, "api.go"), "// GATE\n")

	// Iterating is free. Ten checks change nothing but the audit trail.
	for i := 1; i <= 10; i++ {
		if code, _, stderr := c.run("verify", "--dry-run", node); code != exitOK {
			t.Fatalf("check %d failed: %d\n%s", i, code, stderr)
		}
	}
	after := nodeFor(t, c, node)
	if after["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want the one honest failure still counted", after["attempts"])
	}
	if after["status"] != "HEALING" {
		t.Errorf("status = %v, want the node still healing: only 'wp verify' proves it", after["status"])
	}
	if got := c.json("verify", "--dry-run", node, "--json")["attempts_left"]; got != float64(2) {
		t.Errorf("attempts_left = %v, want 2", got)
	}

	// A failing check costs nothing either: it is a question, not an attempt.
	writeFile(t, filepath.Join(sandbox, "api.go"), "// GATE\n// but the build is broken\n")
	os.Remove(filepath.Join(sandbox, "api.go"))
	if code, _, _ := c.run("verify", "--dry-run", node); code != exitCheck {
		t.Errorf("a failing check must exit %d, got %d", exitCheck, code)
	}
	if got := nodeFor(t, c, node)["attempts"]; got != float64(1) {
		t.Errorf("attempts = %v, want a failed check to spend nothing", got)
	}

	// The advertised workflow: it runs from inside the sandbox, on the stream the sandbox belongs
	// to, and writes to the journal at the repository root - never beside the work.
	read := runIn(sandbox, nil, binary(t), "status").exec(t)
	if read.code != exitOK || !strings.Contains(read.stdout+read.stderr, "stream "+streamOf(t, c, node)) {
		t.Errorf("reading the graph from inside the sandbox must name its stream: %d\n%s\n%s",
			read.code, read.stdout, read.stderr)
	}
	before := c.journalLineCount("main")
	ran := runIn(sandbox, nil, binary(t), "--json", "verify", "--dry-run", node).exec(t)
	if ran.code != exitOK && ran.code != exitCheck {
		t.Fatalf("wp verify --dry-run from inside the sandbox exited %d\n%s", ran.code, ran.stderr)
	}
	if got := c.journalLineCount("main"); got != before+1 {
		t.Errorf("the sandbox run wrote %d records to the root journal, want 1", got-before)
	}
	if entries, err := os.ReadDir(filepath.Join(sandbox, ".waypoint")); err == nil {
		t.Errorf("the sandbox grew a .waypoint of its own: %v", entries)
	}
}

func TestScenarioVerifyDryRunReportsFailureWithExitTwo(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "write the endpoint", "test -f endpoint.go && grep -q FUNC endpoint.go")
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, filepath.Join(sandbox, "endpoint.go"), "package main\n\n// no function yet\n")

	code, stdout, stderr := c.run("--json", "verify", "--dry-run", node)
	if code != exitCheck {
		t.Fatalf("a failing invariant must exit %d, got %d\n%s", exitCheck, code, stderr)
	}
	doc := decode(t, stdout)
	if doc["passed"] != false {
		t.Errorf("passed = %v, want false", doc["passed"])
	}
	if doc["status"] != "RUNNING" {
		t.Errorf("status = %v, want the node unmoved", doc["status"])
	}
	if doc["attempts"] != float64(0) {
		t.Errorf("attempts = %v, want nothing spent", doc["attempts"])
	}
	check := doc["check"].(map[string]any)
	if check["exit_code"] != float64(1) {
		t.Errorf("check.exit_code = %v, want the invariant's own code", check["exit_code"])
	}
	if !strings.Contains(check["log"].(string), "no function yet") &&
		!strings.Contains(check["log"].(string), "endpoint.go") {
		t.Errorf("check.log must carry the failure an agent reads: %v", check["log"])
	}
	if !strings.Contains(stderr, "wp verify "+handleOf(t, c, node)+" is what records proof") {
		t.Errorf("the hint must point at the command that records: %s", stderr)
	}

	// The record carries the failure too, so 'wp inspect' can show it later.
	history := c.json("inspect", node, "--json")["node"].(map[string]any)["history"].([]any)
	ran := false
	for _, item := range history {
		if item.(map[string]any)["type"] == "CHECK_RAN" {
			ran = true
		}
	}
	if !ran {
		t.Error("a failed check must still be in the journal")
	}

	// A node with no sandbox has nothing to check.
	plain := newGoProject(t)
	plain.ok("init")
	unstarted := addNode(t, plain, "later", "true")
	if code, _, stderr := plain.run("verify", "--dry-run", unstarted); code == exitOK ||
		!strings.Contains(stderr, "no sandbox") {
		t.Errorf("checking an unstarted node must be refused: %d\n%s", code, stderr)
	}
}

// streamOf reads the feature a node belongs to, so the test does not hardcode "main".
func streamOf(t *testing.T, c *harness, node string) string {
	t.Helper()
	doc := c.json("status", "--json")
	if feature, ok := doc["stream"].(string); ok {
		return feature
	}
	t.Fatalf("status --json has no stream: %v", doc)
	return ""
}

// TestCheckCommandIsGone pins the cut. Two verbs for "run the invariant" meant two flag tables, two
// help rows and two sets of edge cases for one distinction that belongs to a flag: whether the run
// takes a snapshot. The record it writes stays CHECK_RAN, because journals from 0.3.x and 0.4.0 must
// replay without a migration.
func TestCheckCommandIsGone(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "one step", "test -f a.txt")

	if code, _, stderr := c.run("--json", "check", node); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownCmd)) {
		t.Fatalf("wp check must be an unknown command, not a hidden alias: %d\n%s", code, stderr)
	}
	if _, ok := commands["check"]; ok {
		t.Error("wp check is still registered")
	}
	for _, topic := range docsTopics {
		if strings.Contains(topic.body, "wp check <id>") {
			t.Errorf("%s still documents the removed verb", topic.name)
		}
	}

	// The mode that replaced it works, and proves the property the old verb existed for: nothing moves.
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "a.txt"), []byte("here\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	before := nodeFor(t, c, node)
	out := c.json("--json", "verify", node, "--dry-run")
	if out["dry_run"] != true {
		t.Errorf("the dry run must say what it was: %v", out)
	}
	if out["passed"] != true {
		t.Errorf("the invariant should have passed: %v", out["check"])
	}
	after := nodeFor(t, c, node)
	if after["status"] != before["status"] || after["attempts"] != before["attempts"] {
		t.Errorf("a dry run moved the node: %v/%v -> %v/%v",
			before["status"], before["attempts"], after["status"], after["attempts"])
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindCheckRan] != 1 {
		t.Errorf("the dry run wrote %d CHECK_RAN, want exactly one: %v", kinds[ledger.KindCheckRan], kinds)
	}
	if kinds[ledger.KindNodeCommitted] != 0 {
		t.Errorf("a dry run must not snapshot: %v", kinds)
	}
}

// TestScenarioDryRunRunsTheProjectEnvFile pins the parity of the two proof paths. The store's
// env_file overlay reaches 'wp verify', and it has to reach 'wp verify --dry-run' by the same
// right: the paths look at the same sandbox, and an invariant that reads configuration from the
// environment must not come out green in one and red in the other - an agent iterating through
// --dry-run would otherwise heal a failure that belongs to the tool, not to the node. The .env
// lives only in the main checkout, so the sandbox can only see the token through the overlay.
func TestScenarioDryRunRunsTheProjectEnvFile(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	writeFile(t, filepath.Join(c.dir, dirName, "config.json"), "{\"env_file\": \".env\"}\n")
	writeFile(t, filepath.Join(c.dir, ".env"), "WP_FIXTURE_TOKEN=s3cret\n")

	node := addNode(t, c, "read the token from the environment", "test \"$WP_FIXTURE_TOKEN\" = \"s3cret\"")
	c.ok("start", node)

	doc := c.json("verify", "--json", "--dry-run", node)
	if doc["passed"] != true {
		t.Fatalf("the dry run must see the env overlay: %v", doc["check"])
	}
	if doc["dry_run"] != true || doc["attempts_left"] != float64(graph.MaxAttempts) {
		t.Errorf("the dry run must stay a dry run: %v/%v", doc["dry_run"], doc["attempts_left"])
	}

	// The recorded path agrees: the same invariant, the same sandbox, the same environment.
	if real := c.json("verify", "--json", node); real["passed"] != true {
		t.Errorf("wp verify disagrees with its own dry run: %v", real["check"])
	}
}
