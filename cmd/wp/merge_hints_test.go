package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A hint is a promise about a command that exists. The merge refusals used to break that promise
// in the worst way: "resolve the overlap with wp edit or wp fork" told a person to re-describe
// nodes that were already VERIFIED - work that is not re-described, it is resolved - and the node
// that heard the advice had no such way out. Every hint of every merge refusal names a command
// that runs, and none of them sends a person back to work that is already done.

// TestScenarioMergeConflictHintsAreRunnable pins the rule across the whole surface: the preview
// conflict, the real chain conflict and the branch conflict all point at the session, the commands
// they name run, and no refusal tells a VERIFIED node to be re-described.
func TestScenarioMergeConflictHintsAreRunnable(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "the shared config", "test -f config.txt")
	sb := strings.TrimSpace(c.ok("start", root))
	writeFile(t, filepath.Join(sb, "config.txt"), "shared\n")
	c.ok("verify", root)
	left := addNode(t, c, "rewrite the shared config", "test -f config.txt", root)
	right := addNode(t, c, "rewrite the config too", "test -f config.txt", root)
	sbl := strings.TrimSpace(c.ok("start", left))
	writeFile(t, filepath.Join(sbl, "config.txt"), "from the left node\n")
	c.ok("verify", left)
	sbr := strings.TrimSpace(c.ok("start", right))
	writeFile(t, filepath.Join(sbr, "config.txt"), "from the right node\n")
	c.ok("verify", right)

	// The preview refuses with the same promise it keeps: nothing was changed, and the way out is
	// the session the real merge leaves.
	code, _, stderr := c.run("merge", "--dry-run")
	if code != exitUser {
		t.Fatalf("the preview conflict must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	assertRunnableHint(t, stderr)

	// The real conflict: the markers and the session are the answer, and the hint names them.
	code, _, stderr = c.run("merge")
	if code != exitUser {
		t.Fatalf("the conflict must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	assertRunnableHint(t, stderr)

	// The branch conflict carries the same promise.
	c2 := newGoProject(t)
	c2.ok("init")
	node := addNode(t, c2, "rewrite the shared config", "test -f config.txt")
	sb2 := strings.TrimSpace(c2.ok("start", node))
	writeFile(t, filepath.Join(sb2, "config.txt"), "from the node\n")
	c2.ok("verify", node)
	writeFile(t, filepath.Join(c2.dir, "config.txt"), "from the branch\n")
	gitIn(t, c2.dir, "add", "config.txt")
	gitIn(t, c2.dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid",
		"commit", "-qm", "branch changed the same line")
	code, _, stderr = c2.run("merge")
	if code != exitUser {
		t.Fatalf("the branch conflict must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	assertRunnableHint(t, stderr)

	// The commands the hints name run: on a repository with no session, --continue and --abort
	// refuse with the reason, not with "unknown flag". The probe runs where no session exists -
	// the conflicted repositories above are the evidence the session works, not the place to
	// test its absence.
	c3 := newGoProject(t)
	c3.ok("init")
	addNode(t, c3, "a planned node", "test -f x.txt")
	for _, args := range [][]string{{"merge", "--continue"}, {"merge", "--abort"}} {
		code, _, stderr = c3.run(args...)
		if code != exitUser || !strings.Contains(stderr, "no merge session") {
			t.Errorf("wp %v without a session must refuse by name: code %d\n%s", args, code, stderr)
		}
	}

	// The exit code is stable and named: the document carries the code, not just the prose. The
	// error document is written to stderr, the same stream the prose travels on.
	docCode, _, docErr := c.run("--json", "merge", "--dry-run")
	if docCode != exitUser {
		t.Fatalf("the preview conflict must exit %d, got %d", exitUser, docCode)
	}
	if !strings.Contains(docErr, string(CodeConflict)) {
		t.Errorf("the document must carry the conflict code:\n%s", docErr)
	}
}

// assertRunnableHint checks the shape of a refusal hint: it names the session verbs, and it never
// sends a person back to work that is already done.
func assertRunnableHint(t *testing.T, stderr string) {
	t.Helper()
	if !strings.Contains(stderr, "--continue") || !strings.Contains(stderr, "--abort") {
		t.Errorf("the hint must name the session verbs:\n%s", stderr)
	}
	for _, banned := range []string{"wp edit", "wp fork"} {
		if strings.Contains(stderr, banned) {
			t.Errorf("a merge refusal must not tell a person to %s work that is VERIFIED:\n%s", banned, stderr)
		}
	}
}
