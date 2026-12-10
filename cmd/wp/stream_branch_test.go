package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A branch and a stream are the same decision seen from two sides, so the decision lives in the
// stream's own journal: STREAM_CREATED names the branch it was planned on, STREAM_BOUND moves the
// claim, STREAM_UNBOUND gives one back. What used to hold it was .waypoint/active - a file a clone
// did not carry, that a second worktree contradicted, and that one 'rm' could rewrite without
// leaving any record that the meaning of a branch had changed.

func TestScenarioStreamFollowsBranch(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "parse the header", "test -f go.mod")

	// The stream the branch names is found without being selected anywhere.
	status := c.json("--json", "status")
	if status["stream"] != "main" {
		t.Fatalf("stream = %v, want main", status["stream"])
	}
	if status["stream_source"] != "branch" && status["stream_source"] != "claim" {
		t.Errorf("stream_source = %v, want the journal or the branch to have answered", status["stream_source"])
	}

	// A second branch gets its own stream, and the two never meet: switching branches used to be the
	// moment an agent added nodes to a graph it had not chosen here.
	gitOut(t, c, "checkout", "-qb", "feat/auth")
	second := addNode(t, c, "sign the token", "test -f sign.go")
	onFeat := c.json("--json", "status")
	if onFeat["stream"] != "feat-auth" {
		t.Fatalf("on feat/auth the stream = %v, want feat-auth", onFeat["stream"])
	}
	if handles := nodeHandlesOf(onFeat["nodes"]); len(handles) != 1 || handles[0] != handleOf(t, c, second) {
		t.Errorf("the new stream holds %v, want only the node added on this branch", handles)
	}

	gitOut(t, c, "checkout", "-q", "main")
	back := c.json("--json", "status")
	if back["stream"] != "main" {
		t.Fatalf("back on main the stream = %v, want main", back["stream"])
	}
	if handles := nodeHandlesOf(back["nodes"]); len(handles) != 1 || handles[0] != handleOf(t, c, first) {
		t.Errorf("main holds %v, want the node planned here", handles)
	}

	// The claim is a record: the journal says it out loud, and no file outside the journal does.
	body := string(mustRead(t, filepath.Join(c.dir, dirName, "streams", "feat-auth.jsonl")))
	if !strings.Contains(body, `"branch":"feat/auth"`) {
		t.Errorf("STREAM_CREATED must state the branch it was planned on:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "active")); err == nil {
		t.Error("wp must not write a selection file any more")
	}
}

func TestScenarioTwoStreamsOneBranchRefuses(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "parse the header", "test -f go.mod")

	// Planning a second stream on a branch that already has one is normal: a release is often planned
	// before the previous one is put away. It takes the claim, and says that it did - in the note
	// channel, where state the operator did not ask for is always reported.
	code, created, noted := c.run("stream", "new", "second")
	if code != exitOK {
		t.Fatalf("planning a second stream on a claimed branch is allowed: %d\n%s\n%s", code, created, noted)
	}
	if !strings.Contains(noted, "belonged to stream") {
		t.Errorf("taking a branch from another stream must be said out loud:\n%s\n%s", created, noted)
	}
	if got := c.json("--json", "status"); got["stream"] != "second" || got["stream_source"] != "claim" {
		t.Errorf("after the new stream: %v / %v, want second answering by its claim", got["stream"], got["stream_source"])
	}

	// The case that is refused: content from a half-finished assembly sits on this branch, and a new
	// stream would take the branch away from work the operator has not committed yet.
	open := addNode(t, c, "one proved step", "test -f done.txt")
	buildNode(t, c, open, "done.txt", "done\n")
	addNode(t, c, "a step still open", "test -f later.txt")
	c.ok("merge", "--partial")

	code, _, stderr := c.run("--json", "stream", "new", "third")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("a branch sitting on a partial assembly must refuse a new stream: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "partially merged") {
		t.Errorf("the refusal must name the state it objects to:\n%s", stderr)
	}
	for _, want := range []string{"wp merge --continue", "wp merge --abort", "-s third"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the refusal must offer the ways through it (%q):\n%s", want, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "streams", "third.jsonl")); err == nil {
		t.Error("a refused stream creation left a journal behind")
	}

	// Releasing the claims is the way back, and it is a record too: after 'wp stream claim' with no
	// name the branch answers by its own name again.
	c.ok("stream", "claim", "--release")
	if got := c.json("--json", "status"); got["stream"] != "main" || got["stream_source"] != "branch" {
		t.Errorf("after giving the claims back: %v / %v, want main by branch", got["stream"], got["stream_source"])
	}
}

// TestFsckIgnoresARetiredSelectionFile pins the cut: .waypoint/active was the state a working copy
// kept outside its journals. Nothing reads it now, so a leftover cannot select a stream, produce a
// finding, or get "migrated" into a journal by --fix.
func TestFsckIgnoresARetiredSelectionFile(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "parse the header", "test -f go.mod")
	if err := os.WriteFile(filepath.Join(c.dir, dirName, "active"), []byte("ghost-plan\tmain\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Resolution comes from the branch and the journals, never from the file.
	if got := c.json("--json", "status")["stream"]; got != "main" {
		t.Errorf("stream = %v, want main: a retired file selects nothing", got)
	}
	_, report, _ := c.run("fsck")
	if strings.Contains(report, "ghost-plan") || strings.Contains(report, "selection") {
		t.Errorf("the audit still hunts the retired selection file:\n%s", report)
	}

	// --fix leaves it on disk untouched: deleting a stranger's file is not what an audit is for, and
	// the gitignore keeps it out of history either way.
	c.ok("fsck", "--fix")
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "active")); err != nil {
		t.Error("'wp fsck --fix' deleted a file wp no longer understands")
	}
	if out := gitOut(t, c, "status", "--porcelain"); strings.Contains(out, ".waypoint/active") {
		t.Errorf("the leftover became tracked work:\n%s", out)
	}
}
