package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// needs_rebase is only worth having if the journal tells the truth about the base a sandbox stands
// on. wp start reuses a worktree without moving its branch, so recording the newly computed
// combination of parent snapshots would erase the drift the node has - and the operator would
// learn about it from a merge conflict instead of from a warning that names wp replay.

func TestScenarioStartKeepsAFalsyBaseOut(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	parent := addNode(t, c, "fix the parser", "go test ./auth -run TestParse -count=1")
	child := addNode(t, c, "test the expiry", "go test ./auth -run TestExpiry -count=1", parent)

	// Both nodes go green, the child standing on the parent's first snapshot.
	ps := strings.TrimSpace(c.ok("start", parent))
	writeFile(t, filepath.Join(ps, "auth", "parse.go"),
		"package auth\n\nimport \"strings\"\n\n// Parse returns the token header.\nfunc Parse(token string) string {\n\treturn strings.Split(token, \".\")[0]\n}\n")
	if out := c.ok("verify", parent); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("the parent did not verify:\n%s", out)
	}
	cs := strings.TrimSpace(c.ok("start", child))
	// The child owns a change of its own, which is what a later replay has to carry over.
	writeFile(t, filepath.Join(cs, "auth", "header_test.go"),
		"package auth\n\nimport \"testing\"\n\nfunc TestExpiryHeader(t *testing.T) {\n\tif got := Parse(\"x.y.z\"); got != \"x\" {\n\t\tt.Fatalf(\"Parse = %q\", got)\n\t}\n}\n")
	c.ok("verify", child)
	builtOn := nodeFor(t, c, child)["base_commit"].(string)
	if builtOn == "" {
		t.Fatal("the child must record the base its sandbox was cut from")
	}

	// The parent moves twice over: its requirement is re-described, which invalidates the child,
	// and its snapshot is re-taken, which is the case 0.2.0 reported as plain VERIFIED work.
	writeFile(t, filepath.Join(ps, "auth", "clock.go"),
		"package auth\n\n// Skew is the tolerated clock difference.\nfunc Skew() int { return 30 }\n")
	c.ok("edit", parent, "fix the parser and state the clock skew")
	if got := nodeFor(t, c, child)["status"]; got != "STALE" {
		t.Fatalf("child status = %v, want STALE", got)
	}
	c.ok("verify", parent)
	movedTo := nodeFor(t, c, parent)["commit"].(string)
	if movedTo == "" {
		t.Fatal("the parent must hold a snapshot after re-verifying")
	}

	// The operator opens the child sandbox again instead of replaying. Reusing it must not claim a
	// base the branch was never moved onto.
	code, _, stderr := c.run("start", child)
	if code != exitOK {
		t.Fatalf("wp start on a stale node exited %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp replay "+handleOf(t, c, child)) {
		t.Errorf("wp start must point a sandbox whose parents moved at wp replay:\n%s", stderr)
	}
	after := nodeFor(t, c, child)
	if got := after["base_commit"].(string); got == movedTo {
		t.Errorf("the journal recorded the moved parent as the base of a sandbox that never moved")
	}
	if got := after["base_commit"].(string); got != builtOn {
		t.Errorf("base_commit = %q, want the recorded base %q until a replay moves it", got, builtOn)
	}
	if got := after["status"]; got != "RUNNING" {
		t.Errorf("status = %v, want the claim recorded", got)
	}

	// The replay is the operation that moves the sandbox, and only it may record the new base.
	c.ok("replay", child)
	replayed := nodeFor(t, c, child)
	if got := replayed["base_commit"].(string); got == builtOn || got == "" {
		t.Errorf("base_commit = %q, want the parents' new combination after a replay", got)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Fatalf("the journal disappeared: %v", err)
	}
}
