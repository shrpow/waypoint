package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A node that says which files it may change turns "the snapshot carried a stray lock file" into an
// error at the node that made it. The refusal costs an attempt - it is a failed attempt, not a
// question - and never takes a snapshot, so nothing outside the scope can reach a merge.

func TestScenarioTouchesBlocksExtraFileHeals(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := strings.Fields(strings.SplitN(c.ok("add", "fix the parser",
		"--invariant", "test -f auth/parse.go", "--touches", "auth/**"), "\n", 2)[0])[0]
	sandbox := strings.TrimSpace(c.ok("start", node))

	writeFile(t, filepath.Join(sandbox, "auth/parse.go"), "package auth\n")
	// The noise a real run collects: a formatter's side effect and an ignored-looking artefact.
	writeFile(t, filepath.Join(sandbox, "coverage.out"), "noise\n")

	code, stdout, stderr := c.run("--json", "verify", node)
	if code != exitCheck {
		t.Fatalf("a change outside the scope must exit %d, got %d\n%s\n%s", exitCheck, code, stdout, stderr)
	}
	doc := decode(t, stdout)
	if doc["passed"] != false {
		t.Errorf("passed = %v, want false", doc["passed"])
	}
	if doc["status"] != "HEALING" {
		t.Errorf("status = %v, want HEALING so the agent gets the chance to clean up", doc["status"])
	}
	if got := doc["outside_scope"]; fmt.Sprint(got) != "[coverage.out]" {
		t.Errorf("outside_scope = %v, want the one stray path", got)
	}
	if doc["snapshot"] != "" {
		t.Errorf("snapshot = %v, want no snapshot taken for an out-of-scope change", doc["snapshot"])
	}
	if !strings.Contains(stderr, "outside its scope") || !strings.Contains(stderr, "coverage.out") {
		t.Errorf("the failure must name the paths: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp verify "+node+" again") &&
		!strings.Contains(stderr, "wp inspect") {
		t.Errorf("the hint must say how to heal: %s", stderr)
	}

	// Nothing was committed on the node branch: the snapshot stays where it was (absent).
	if got := nodeFor(t, c, node)["commit"]; got != "" {
		t.Errorf("commit = %v, want the branch untouched", got)
	}

	// The record says what happened, so 'wp inspect' is enough to heal without re-running anything.
	history := c.json("inspect", node, "--json")["node"].(map[string]any)["history"].([]any)
	found := ""
	for _, item := range history {
		if item.(map[string]any)["type"] == "CHECK_FAILED" {
			found = item.(map[string]any)["detail"].(string)
		}
	}
	if !strings.Contains(found, "coverage.out") {
		t.Errorf("CHECK_FAILED must carry the offending path, got %q", found)
	}
}

func TestScenarioTouchesSpendsOneAttempt(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := strings.Fields(strings.SplitN(c.ok("add", "guard the endpoint",
		"--invariant", "test -f api.go", "--touches", "api.go"), "\n", 2)[0])[0]
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, filepath.Join(sandbox, "api.go"), "package main\n")
	writeFile(t, filepath.Join(sandbox, "scratch.md"), "notes\n")

	c.run("verify", node)
	once := nodeFor(t, c, node)
	if once["attempts"] != float64(1) {
		t.Fatalf("attempts = %v, want the violation to cost one", once["attempts"])
	}
	if once["status"] != "HEALING" {
		t.Fatalf("status = %v, want HEALING", once["status"])
	}

	// The agent removes the stray file. The mask is now satisfied, the invariant runs, and the
	// attempt already spent is not handed back: the scope break was a real failure.
	if err := os.Remove(filepath.Join(sandbox, "scratch.md")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	out := c.ok("verify", node)
	if !strings.Contains(out, "VERIFIED") {
		t.Fatalf("cleaning up must be enough to pass:\n%s", out)
	}
	after := nodeFor(t, c, node)
	if after["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want the spent attempt kept", after["attempts"])
	}
	if got := after["commit"]; got == "" {
		t.Error("the verified node must hold a snapshot")
	}
	// And the snapshot is only the declared file.
	patch := gitIn(t, sandbox, "diff", "--name-only", after["base_commit"].(string)+"..HEAD")
	if strings.TrimSpace(patch) != "api.go" {
		t.Errorf("the snapshot holds %q, want api.go alone", patch)
	}
}

func TestScenarioTouchesAllowsDeclaredPaths(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := strings.Fields(strings.SplitN(c.ok("add", "wire the docs and the parser",
		"--invariant", "test -f auth/parse.go && test -f docs/api.md",
		"--touches", "auth/**", "--touches", "docs/**", "--as", "scoped"), "\n", 2)[0])[0]

	view := nodeFor(t, c, node)
	if got := fmt.Sprint(view["touches"]); got != "[auth/** docs/**]" {
		t.Errorf("touches = %v, want both patterns back in the document", view["touches"])
	}
	if !strings.Contains(c.ok("status"), "touches auth/** docs/**") {
		t.Errorf("wp status must show the declared scope:\n%s", c.ok("status"))
	}

	sandbox := strings.TrimSpace(c.ok("start", "scoped"))
	if err := os.MkdirAll(filepath.Join(sandbox, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeFile(t, filepath.Join(sandbox, "auth/parse.go"), "package auth\n")
	writeFile(t, filepath.Join(sandbox, "docs/api.md"), "# api\n")
	if out := c.ok("verify", "scoped"); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("a change inside the scope must pass:\n%s", out)
	}
}

func TestScenarioTouchesExhaustIntoBlocked(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := strings.Fields(strings.SplitN(c.ok("add", "touch what it must not",
		"--invariant", "test -f only.go", "--touches", "only.go"), "\n", 2)[0])[0]
	sandbox := strings.TrimSpace(c.ok("start", node))
	writeFile(t, filepath.Join(sandbox, "only.go"), "package main\n")
	writeFile(t, filepath.Join(sandbox, "elsewhere.go"), "package main\n")

	for attempt := 1; attempt <= 3; attempt++ {
		code, _, stderr := c.run("verify", node)
		if code != exitCheck {
			t.Fatalf("attempt %d exited %d\n%s", attempt, code, stderr)
		}
		want := "HEALING"
		if attempt == 3 {
			want = "BLOCKED"
		}
		if got := nodeFor(t, c, node)["status"]; got != want {
			t.Fatalf("attempt %d: status = %v, want %s", attempt, got, want)
		}
	}

	// A BLOCKED node is a human's decision: the budget is gone and no further check is offered.
	if got := nodeFor(t, c, node)["attempts"]; got != float64(3) {
		t.Errorf("attempts = %v, want the budget spent on scope violations", got)
	}
	if nodes := c.json("next", "--json")["nodes"].([]any); len(nodes) != 0 {
		t.Errorf("a BLOCKED node must not be offered as work: %v", nodes)
	}
	if human := c.json("status", "--json")["needs_human"].([]any); len(human) != 1 {
		t.Errorf("needs_human = %v, want the blocked node", human)
	}
	// Three refusals, and still no snapshot of the stray file.
	if got := nodeFor(t, c, node)["commit"]; got != "" {
		t.Errorf("commit = %v, want nothing snapshotted while the scope was broken", got)
	}
}
