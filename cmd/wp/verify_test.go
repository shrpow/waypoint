package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
)

// M3: verification and self-healing. The flagship test drives a real `go test` invariant
// inside a sandbox, because that is the contract agents depend on: a node carries ordinary
// unit tests in the codebase, and its invariant runs exactly those tests.

// newGoProject is a repository with a Go module whose parser is deliberately broken, so the
// first check fails and the healing loop has something to fix.
func newGoProject(t *testing.T) *harness {
	t.Helper()
	c := newInProcHarness(t)
	write := func(rel, content string) {
		path := filepath.Join(c.dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("go.mod", "module demo\n\ngo 1.27\n")
	write("auth/parse.go", "package auth\n\n// Parse returns the token header.\nfunc Parse(token string) string {\n\treturn \"\"\n}\n")
	write("auth/parse_test.go", "package auth\n\nimport \"testing\"\n\nfunc TestParse(t *testing.T) {\n\tif got := Parse(\"abc.def\"); got != \"abc\" {\n\t\tt.Fatalf(\"Parse = %q, want %q\", got, \"abc\")\n\t}\n}\n")
	write("auth/expiry_test.go", "package auth\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestExpiry(t *testing.T) {\n\tif !strings.Contains(Parse(\"abc.def.ghi\"), \"abc\") {\n\t\tt.Fatal(\"expiry check needs a working parser\")\n\t}\n}\n")
	gitIn(t, c.dir, "add", "-A")
	gitIn(t, c.dir, "commit", "-qm", "broken parser and its tests")
	return c
}

// verifyJSON runs 'wp verify --json' and accepts either outcome: exit 0 when the invariant
// passed, exit 2 when it failed. The document on stdout is the contract either way.
func verifyJSON(t *testing.T, c *harness, args ...string) map[string]any {
	t.Helper()
	code, stdout, stderr := c.run(append([]string{"--json", "verify"}, args...)...)
	if code != exitOK && code != exitCheck {
		t.Fatalf("wp verify --json %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
	}
	return decode(t, stdout)
}

func TestScenarioVerifyHealsAndUnblocksChild(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	node := addNode(t, c, "make Parse return the token header", "go test ./auth -run TestParse -count=1")
	sandbox := strings.TrimSpace(c.ok("start", node))

	// The invariant is the project's own unit test, and it fails: the node is not done.
	code, stdout, stderr := c.run("verify", node)
	if code != exitCheck {
		t.Fatalf("a failing invariant must exit %d, got %d\nstdout:\n%s\nstderr:\n%s", exitCheck, code, stdout, stderr)
	}
	if !strings.Contains(stderr, "--- FAIL: TestParse") {
		t.Errorf("the check output must reach the watcher:\n%s", stderr)
	}
	if !strings.Contains(stdout, "HEALING") {
		t.Errorf("stdout = %q, want the new status", stdout)
	}

	doc := nodeFor(t, c, node)
	if doc["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want 1", doc["attempts"])
	}
	if doc["commit"] == "" {
		t.Error("the snapshot commit must be recorded before the check ran")
	}

	// The failing output is stored in the journal, so healing survives a lost sandbox.
	logged := c.json("inspect", node, "--json")["node"].(map[string]any)["log"].(string)
	if !strings.Contains(logged, "Parse =") || !strings.Contains(logged, "want") {
		t.Errorf("the stored log must contain the assertion failure:\n%s", logged)
	}

	// Fix the code in the sandbox, never in the developer tree.
	if err := os.WriteFile(filepath.Join(sandbox, "auth", "parse.go"),
		[]byte("package auth\n\nimport \"strings\"\n\nfunc Parse(token string) string {\n\treturn strings.Split(token, \".\")[0]\n}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fixCode, fixStdout, fixStderr := c.run("verify", node)
	if fixCode != exitOK {
		t.Fatalf("after the fix the invariant must pass: exit %d\nstdout:\n%s\nstderr:\n%s", fixCode, fixStdout, fixStderr)
	}
	if !strings.Contains(fixStdout, "VERIFIED") {
		t.Fatalf("after the fix the node must verify:\n%s", fixStdout)
	}

	// A healing retry amends the snapshot: the node branch stays base + one commit.
	base := nodeFor(t, c, node)["base_commit"].(string)
	if count := strings.TrimSpace(gitIn(t, sandbox, "rev-list", "--count", base+"..HEAD")); count != "1" {
		t.Errorf("the node branch is %s commits ahead of its base, want 1 (retries must amend)", count)
	}

	// No implicit commits: the developer branch still holds the broken parser.
	if branchFile := gitIn(t, c.dir, "show", "HEAD:auth/parse.go"); !strings.Contains(branchFile, `return ""`) {
		t.Error("wp wrote a node change into the developer branch")
	}
	if content, err := os.ReadFile(filepath.Join(c.dir, "auth", "parse.go")); err == nil &&
		strings.Contains(string(content), "strings.Split") {
		t.Error("the fix leaked into the developer working tree")
	}

	// The dependent node becomes workable, and its sandbox already carries the fix.
	child := addNode(t, c, "check expiry against the parser", "go test ./auth -run TestExpiry -count=1", node)
	next := c.json("next", "--json")["nodes"].([]any)
	if len(next) != 1 || next[0].(map[string]any)["short"] != handleOf(t, c, child) {
		t.Fatalf("wp next after a verified parent = %v, want only the child", next)
	}
	childSandbox := strings.TrimSpace(c.ok("start", child))
	content, err := os.ReadFile(filepath.Join(childSandbox, "auth", "parse.go"))
	if err != nil || !strings.Contains(string(content), "strings.Split") {
		t.Errorf("the child sandbox does not inherit the verified parent snapshot: %v\n%s", err, content)
	}
	childCode, childOut, childErr := c.run("verify", child)
	if childCode != exitOK {
		t.Errorf("the child invariant depends on the parent change and must pass in its sandbox: exit %d\nstdout:\n%s\nstderr:\n%s",
			childCode, childOut, childErr)
	}
	if done := nodeFor(t, c, child); done["status"] != "VERIFIED" {
		t.Errorf("child status = %v", done["status"])
	}
	if text := c.ok("status"); !strings.Contains(text, "4 VERIFIED") && !strings.Contains(text, "verified") {
		t.Errorf("status should report the verified nodes:\n%s", text)
	}
}

func TestScenarioVerifyBlockedAfterThreeAttempts(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "write the flaky check", "go test ./auth -run TestParse -count=1 || exit 1")
	c.ok("start", node)

	for attempt := 1; attempt <= 3; attempt++ {
		code, _, _ := c.run("verify", node)
		if code != exitCheck {
			t.Fatalf("attempt %d exited %d, want %d", attempt, code, exitCheck)
		}
		doc := nodeFor(t, c, node)
		if doc["attempts"] != float64(attempt) {
			t.Errorf("attempt %d recorded %v", attempt, doc["attempts"])
		}
		want := "HEALING"
		if attempt == 3 {
			want = "BLOCKED"
		}
		if doc["status"] != want {
			t.Fatalf("after attempt %d status = %v, want %s", attempt, doc["status"], want)
		}
	}

	if len(c.json("next", "--json")["nodes"].([]any)) != 0 {
		t.Error("a BLOCKED node must not be offered to an agent")
	}
	human := c.json("status", "--json")["needs_human"].([]any)
	if len(human) != 1 {
		t.Errorf("needs_human = %v, want the blocked node", human)
	}
	text := c.ok("status")
	if !strings.Contains(text, "tries 3/3") || !strings.Contains(text, "BLOCKED") {
		t.Errorf("status text:\n%s", text)
	}

	// The journal holds every attempt, which is the audit trail of the healing.
	records := c.json("inspect", node, "--json")["node"].(map[string]any)["history"].([]any)
	failures := 0
	for _, r := range records {
		if r.(map[string]any)["type"] == "CHECK_FAILED" {
			failures++
		}
	}
	if failures != 3 {
		t.Errorf("the journal has %d CHECK_FAILED records, want 3", failures)
	}
}

func TestScenarioVerifyReviewThenApprove(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gatedRow := strings.Fields(strings.SplitN(c.ok("add", "change the public API",
		"--invariant", "test -f auth/parse.go && go vet ./auth", "--review"), "\n", 2)[0])[0]
	gated := graphIDs(t, c)[gatedRow] // the uuid behind the handle, because a command takes an id
	child := addNode(t, c, "wire it up", "test -f auth/parse.go", gated)
	c.ok("start", gated)

	code, stdout, stderr := c.run("verify", gated)
	if code != exitOK {
		t.Fatalf("a passing --review invariant must exit 0: %d\n%s\n%s", code, stdout, stderr)
	}
	fix := stdout
	if !strings.Contains(fix, "REVIEW") {
		t.Fatalf("a passing --review node = %q, want REVIEW", fix)
	}
	// A REVIEW node is not workable, and re-verifying it is refused.
	if code, _, stderr := c.run("--json", "verify", gated); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Errorf("re-verifying a REVIEW node must be refused: %d\n%s", code, stderr)
	}
	if len(c.json("next", "--json")["nodes"].([]any)) != 0 {
		t.Error("a node in REVIEW must not be offered as work")
	}
	if len(c.json("next", "--json")["needs_human"].([]any)) != 1 {
		t.Error("REVIEW must be listed as needing a human")
	}
	if code, _, stderr := c.run("--json", "approve", child); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Errorf("approving an unverified node must be refused: %d %s", code, stderr)
	}

	approved := c.json("approve", "--json", gated)
	if approved["status"] != "VERIFIED" {
		t.Fatalf("after approve status = %v", approved["status"])
	}
	if unblocked := approved["unblocked"].([]any); len(unblocked) != 1 ||
		unblocked[0] != handleOf(t, c, child) {
		t.Errorf("unblocked = %v, want the child", unblocked)
	}
	if code, _, stderr := c.run("--json", "approve", gated); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Errorf("approving twice must be refused: %d %s", code, stderr)
	}
	if len(c.json("next", "--json")["nodes"].([]any)) != 1 {
		t.Error("the child must be workable once the gate is approved")
	}
}

func TestScenarioVerifyGuardsAndMachineOutput(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "needs a sandbox", "test -f auth/parse.go")

	// No sandbox yet.
	if code, _, stderr := c.run("--json", "verify", node); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) || !strings.Contains(stderr, "wp start") {
		t.Errorf("verify before start: %d\n%s", code, stderr)
	}

	c.ok("start", node)
	// The sandbox directory is named by the handle, which is a printed name and not an argument.
	sandbox := filepath.Join(c.dir, ".waypoint", "worktrees", "main", handleOf(t, c, node))
	if _, err := os.Stat(sandbox); err != nil {
		t.Fatalf("start did not create the sandbox: %v", err)
	}
	// A deleted sandbox is reported instead of being silently rebuilt.
	if err := os.RemoveAll(sandbox); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if code, _, stderr := c.run("--json", "verify", node); code != exitUser ||
		!strings.Contains(stderr, "missing") || !strings.Contains(stderr, "wp start") {
		t.Errorf("verify with a deleted sandbox: %d\n%s", code, stderr)
	}

	c.ok("start", node)
	if code, _, stderr := c.run("--json", "verify", node, "extra"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("two ids must be refused: %d %s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "verify", "deadbeef"); code != exitUser ||
		!strings.Contains(stderr, string(CodeUnknownNode)) {
		t.Errorf("unknown id: %d %s", code, stderr)
	}
}

func TestScenarioVerifyJSONAndEmptyOutput(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	quiet := addNode(t, c, "a check that says nothing", "exit 7")
	c.ok("start", quiet)

	doc := verifyJSON(t, c, quiet)
	if doc["passed"] != false {
		t.Errorf("passed = %v, want false", doc["passed"])
	}
	check := doc["check"].(map[string]any)
	if check["class"] != "failed" || check["exit_code"] != float64(7) {
		t.Errorf("check = %v", check)
	}
	if !strings.Contains(check["log"].(string), "no output; exit code 7") {
		t.Errorf("a silent failure still needs an explanation: %v", check["log"])
	}
	if doc["status"] != "HEALING" || doc["attempts"].(float64) != 1 {
		t.Errorf("status/attempts = %v/%v", doc["status"], doc["attempts"])
	}
	if doc["attempts_left"].(float64) != 2 {
		t.Errorf("attempts_left = %v, want 2", doc["attempts_left"])
	}
	if !strings.Contains(doc["next_command"].(string), "wp inspect") {
		t.Errorf("next_command = %v", doc["next_command"])
	}

	// The passing case keeps the same shape and reports no log.
	c.ok("add", "a green check", "--invariant", "test -f auth/parse.go")
	green := ""
	for _, n := range statusNodes(t, c.json("status", "--json")) {
		if n["id"] != quiet && n["status"] == "READY" {
			green = n["id"].(string)
		}
	}
	if green == "" {
		t.Fatal("the second node is not workable")
	}
	c.ok("start", green)
	passed := verifyJSON(t, c, green)
	if passed["passed"] != true || passed["status"] != "VERIFIED" {
		t.Errorf("passing verify = %v/%v", passed["passed"], passed["status"])
	}
	if passed["check"].(map[string]any)["log"] != "" {
		t.Error("a passing check stores no failure log")
	}
	if passed["snapshot"].(string) == "" {
		t.Error("the snapshot commit is missing from the JSON document")
	}
}

func TestScenarioVerifyTimeout(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	hang := addNode(t, c, "run a check that never ends", "sleep 30")
	c.ok("start", hang)

	started := time.Now()
	doc := verifyJSON(t, c, hang, "--timeout", "400ms")
	if time.Since(started) > 10*time.Second {
		t.Errorf("the timeout did not bound the run: %v", time.Since(started))
	}
	check := doc["check"].(map[string]any)
	if check["timed_out"] != true || check["class"] != "timed_out" {
		t.Errorf("check = %v, want a timeout", check)
	}
	if !strings.Contains(check["log"].(string), "deadline") {
		t.Errorf("the log must explain the deadline:\n%v", check["log"])
	}
	if doc["status"] != "HEALING" {
		t.Errorf("status = %v, want HEALING", doc["status"])
	}
}

// TestVerifyTimeoutReachesTheVerifier tests the timeout through the real chain the command runs:
// the verify command's own FlagSet, then the Duration accessor cmdVerify hands to the verifier.
// The default stays verifier.DefaultTimeout (decision 7 of the plan), an explicit value overrides
// it, and a value that cannot parse falls back to the default instead of failing the run.
func TestVerifyTimeoutReachesTheVerifier(t *testing.T) {
	a := &app{stdout: io.Discard, stderr: io.Discard}
	newIn := func(argv ...string) *invocation {
		t.Helper()
		// The registration mirrors invoke: the command's own bools and values on the app FlagSet.
		fs := a.newFlagSet(commands["verify"].name, false)
		for _, name := range commands["verify"].bools {
			fs.Bool(name, false, "")
		}
		for _, name := range commands["verify"].values {
			fs.String(name, "", "")
		}
		if err := fs.Parse(argv); err != nil {
			t.Fatalf("parse %v: %v", argv, err)
		}
		return &invocation{cmd: commands["verify"], fs: fs, app: a}
	}
	if got := newIn("--timeout", "3s").Duration("timeout", verifier.DefaultTimeout); got != 3*time.Second {
		t.Errorf("explicit timeout = %v, want 3s", got)
	}
	if got := newIn().Duration("timeout", verifier.DefaultTimeout); got != verifier.DefaultTimeout {
		t.Errorf("absent timeout = %v, want the default %v", got, verifier.DefaultTimeout)
	}
	if got := newIn("--timeout", "nonsense").Duration("timeout", verifier.DefaultTimeout); got != verifier.DefaultTimeout {
		t.Errorf("unparsable timeout = %v, want the default %v", got, verifier.DefaultTimeout)
	}
}

func TestScenarioInspectHandsTheFailureToAnAgent(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "fix the parser", "go test ./auth -run TestParse -count=1")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "auth", "extra.go"),
		[]byte("package auth\n\nconst Marker = 1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.run("verify", node) // fails, as the parser is still broken

	text := c.ok("inspect", node)
	for _, want := range []string{
		"HEALING", "fix the parser", "go test ./auth -run TestParse",
		"diff vs base", "auth/extra.go", "last failing output", "--- FAIL: TestParse",
		"history:", "NODE_ADDED", "NODE_STARTED", "NODE_COMMITTED", "CHECK_FAILED",
		"next:", "attempts 1/3",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wp inspect text is missing %q:\n%s", want, text)
		}
	}

	doc := c.json("inspect", node, "--json")
	view := doc["node"].(map[string]any)
	if view["status"] != "HEALING" || view["worktree"] == "" || view["commit"] == "" {
		t.Errorf("node view = %v", view)
	}
	if view["diff"] != "" {
		t.Error("the default JSON view must not ship the patch")
	}
	if !strings.Contains(c.json("inspect", node, "--json", "--diff")["node"].(map[string]any)["diff"].(string), "+const Marker = 1") {
		t.Error("--diff must hand the patch over")
	}
	if len(view["files"].([]any)) == 0 {
		t.Error("changed files must be listed")
	}
	history := view["history"].([]any)
	if len(history) != 4 {
		t.Errorf("history has %d records, want the four the node produced", len(history))
	}
	first := history[0].(map[string]any)
	if first["type"] != "NODE_ADDED" || first["seq"].(float64) < 1 {
		t.Errorf("history entry = %v", first)
	}
	if doc["records"].(float64) < 5 {
		t.Errorf("record count = %v", doc["records"])
	}
	// Inspecting a node without a sandbox still reports its state.
	other := addNode(t, c, "not started yet", "true")
	out := c.ok("inspect", other)
	if !strings.Contains(out, "READY") || strings.Contains(out, "diff unavailable") {
		t.Errorf("inspect of an untouched node:\n%s", out)
	}
	if code, _, stderr := c.run("--json", "inspect"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("inspect without an id: %d %s", code, stderr)
	}
}

func TestOutputCapsMatch(t *testing.T) {
	// Two packages that must not import each other both bound the stored failure size. If
	// they drift, an agent gets less than the journal holds or the journal grows unbounded.
	if ledger.MaxLogBytes != verifier.MaxOutputBytes {
		t.Errorf("ledger keeps %d bytes, verifier captures %d", ledger.MaxLogBytes, verifier.MaxOutputBytes)
	}
}

func TestScenarioVerifyStdoutStaysClean(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "noisy check", "echo noise-on-stderr >&2; exit 1")
	c.ok("start", node)

	code, stdout, stderr := c.run("verify", node)
	if code != exitCheck {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout, handleOf(t, c, node)) ||
		strings.Count(strings.TrimSpace(stdout), "\n") > 1 {
		t.Errorf("stdout should stay a short status line: %q", stdout)
	}
	if !strings.Contains(stderr, "noise-on-stderr") {
		t.Errorf("a human must still see the streamed output: %s", stderr)
	}
	// --json keeps stdout machine readable even when the check floods its output.
	doc := verifyJSON(t, c, node)
	if doc["passed"] != false {
		t.Error("the document must report the failure")
	}
}

// TestScenarioReverifyVerifiedNode pins the semantics of checking a node again after it
// went green: the snapshot amends rather than stacking commits, a still-passing invariant
// leaves the node VERIFIED, and a regression takes it back to HEALING.
func TestScenarioReverifyVerifiedNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "add a helper", "test -f helper.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "helper.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if code, _, _ := c.run("verify", node); code != exitOK {
		t.Fatalf("first verify must pass, exit %d", code)
	}
	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Fatalf("status = %v", got)
	}
	firstCommit := nodeFor(t, c, node)["commit"].(string)
	base := nodeFor(t, c, node)["base_commit"].(string)

	// Re-verify with a new change: still green, one commit over the base.
	if err := os.WriteFile(filepath.Join(sandbox, "helper.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if code, _, _ := c.run("verify", node); code != exitOK {
		t.Fatalf("re-verify must stay green, exit %d", code)
	}
	after := nodeFor(t, c, node)
	if after["status"] != "VERIFIED" {
		t.Errorf("status after re-verify = %v", after["status"])
	}
	if after["commit"] == firstCommit {
		t.Error("the snapshot must move when the sandbox changed")
	}
	if count := strings.TrimSpace(gitIn(t, sandbox, "rev-list", "--count", base+"..HEAD")); count != "1" {
		t.Errorf("the node branch holds %s commits, want 1", count)
	}

	// Breaking the invariant again takes the node out of VERIFIED.
	if err := os.Remove(filepath.Join(sandbox, "helper.txt")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	code, _, _ := c.run("verify", node)
	if code != exitCheck {
		t.Errorf("a regression must exit %d, got %d", exitCheck, code)
	}
	regressed := nodeFor(t, c, node)
	if regressed["status"] != "HEALING" {
		t.Errorf("status after a regression = %v, want HEALING", regressed["status"])
	}
	// A verified node with a failing re-check is workable again: the agent must fix it.
	if len(c.json("next", "--json")["nodes"].([]any)) != 1 {
		t.Error("the regressed node must be offered again")
	}
	// No implicit commits on the developer branch, only snapshot commits on the node branch.
	if log := strings.TrimSpace(gitIn(t, c.dir, "log", "--oneline")); strings.Contains(log, "wp(") {
		t.Errorf("a technical commit reached the developer branch:\n%s", log)
	}
}
