package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stream is chosen once and used on every command after it. Deriving it from the branch name
// alone means that after a merge, every 'wp add' without -s lands in the finished stream and is
// refused - and the tool never gave the working copy a way to say "I am working on this one now".

func TestScenarioStreamClaimSelectsTheWorkingCopy(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	pointer := filepath.Join(c.dir, ".waypoint", "active")
	contents := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(raw)
	}

	// A stream created for the work is the active one straight away: no -s on every command.
	fresh := c.json("--json", "stream", "new", "parse-jwt")
	if fresh["stream"] != "parse-jwt" || fresh["selected"] != true {
		t.Errorf("stream new = %v, want the new stream selected", fresh)
	}
	// The retired verb is refused where it used to write; help must not advertise it back.
	if help := c.ok("stream", "new", "--help"); strings.Contains(help, " use ") {
		t.Errorf("wp stream help must not advertise the retired use verb:\n%s", help)
	}
	added := c.json("--json", "add", "parse the header", "--invariant", "test -f go.mod")
	if added["stream"] != "parse-jwt" {
		t.Errorf("wp add without -s went to %v, want the selected stream", added["stream"])
	}
	status := c.json("--json", "status")
	if status["stream"] != "parse-jwt" || status["stream_source"] != "claim" {
		t.Errorf("status = %v / %v, want parse-jwt by its own claim", status["stream"], status["stream_source"])
	}
	if !strings.Contains(c.ok("status"), "stream parse-jwt (the branch this stream claims)") {
		t.Errorf("the header must say where the stream came from:\n%s", c.ok("status"))
	}

	// The claim is a record in the stream's own journal, and it is wp's state: never a file outside
	// the journal, and never something a checkout can quietly disagree with.
	journal := contents(filepath.Join(c.dir, ".waypoint", "streams", "parse-jwt.jsonl"))
	if !strings.Contains(journal, `"branch":"main"`) {
		t.Errorf("the journal must state the branch it answers for:\n%s", journal)
	}
	if _, err := os.Stat(pointer); err == nil {
		t.Error("wp must not write a selection file any more")
	}
	if out := gitOut(t, c, "status", "--porcelain"); strings.Contains(out, ".waypoint/active") {
		t.Errorf("wp must not leave its own bookkeeping for git to track:\n%s", out)
	}
	// The selection is wp's local state: one rule over the directory covers it, and git is the
	// authority on whether that rule reaches this path.
	if out := gitIn(t, c.dir, "check-ignore", "-v", ".waypoint/active"); out == "" {
		t.Error(".waypoint/active must be ignored by the block wp writes")
	}

	// Switching is one command. The branch's own stream has no journal here, so selecting it is
	// refused rather than inventing an empty stream the user never created.
	if code, _, stderr := c.run("--json", "stream", "claim", "main"); code != exitUser ||
		!strings.Contains(stderr, string(CodeNoStream)) {
		t.Errorf("a stream with no journal must not be selectable: %d\n%s", code, stderr)
	}
	c.ok("--json", "stream", "new", "sign-tokens")
	if got := c.json("--json", "status")["stream"]; got != "sign-tokens" {
		t.Errorf("stream new must select its stream, got %v", got)
	}
	switchDoc := c.json("--json", "stream", "claim", "parse-jwt")
	if switchDoc["stream"] != "parse-jwt" || switchDoc["claimed"] != true {
		t.Errorf("stream claim = %v", switchDoc)
	}
	if got := c.json("--json", "status")["stream"]; got != "parse-jwt" {
		t.Errorf("wp status must follow the selection, got %v", got)
	}
	if !strings.Contains(c.ok("stream", "claim", "sign-tokens"), "active stream: sign-tokens (claims branch main)") {
		t.Errorf("the switch must name the stream and the branch:\n%s", c.ok("stream", "claim", "sign-tokens"))
	}
	c.ok("--json", "stream", "claim", "parse-jwt")

	// --stream still outranks the selection for one command, and does not move the pointer.
	other := c.json("--json", "-s", "side-experiment", "status")
	if other["stream"] != "side-experiment" || other["stream_source"] != "flag" {
		t.Errorf("-s = %v / %v", other["stream"], other["stream_source"])
	}
	if _, err := os.Stat(pointer); err == nil {
		t.Error("a one-off --stream must not write a selection anywhere")
	}
	if c.json("--json", "status")["stream"] != "parse-jwt" {
		t.Error("the selection must survive a --stream override")
	}

	// Handing the choice back to the branch: 'wp stream claim' with no name. It is the same state a
	// fresh working copy is in, which is why the rule needs no second spelling for it.
	c.ok("stream", "claim", "--release")
	back := c.json("--json", "status")
	if back["stream"] != "main" || back["stream_source"] != "branch" {
		t.Errorf("after an empty use: %v / %v, want main from the branch", back["stream"], back["stream_source"])
	}
	if _, err := os.Stat(pointer); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pointer file must be gone, got %v", err)
	}
	// The old second spelling is refused, and the refusal states the rule.
	if code, _, stderr := c.run("--json", "stream", "claim", "--branch"); code != exitUser ||
		!strings.Contains(stderr, "fallback") {
		t.Errorf("--branch must be refused with the rule: %d\n%s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "stream", "claim", "one", "two"); code != exitUser ||
		!strings.Contains(stderr, "one feature name") {
		t.Errorf("two names = %d\n%s", code, stderr)
	}
}

// A selection belongs to the branch it was made on. Checking out a different branch must not leave
// nodes landing in the previous feature's journal.
func TestScenarioStreamClaimIsScopedToTheBranch(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	contents := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(raw)
	}
	c.ok("stream", "new", "plan-a")
	c.ok("add", "a node on the plan", "--invariant", "test -f go.mod")

	gitOut(t, c, "checkout", "-qb", "feature/other")
	status := c.json("--json", "status")
	if status["stream"] != "feature-other" {
		t.Errorf("on another branch the stream is %v, want it derived from the branch again", status["stream"])
	}
	if status["stream_source"] != "branch" {
		t.Errorf("stream_source = %v, want branch", status["stream_source"])
	}
	// A claim belongs to the branch it names: the other branch's journal still holds its own, and a
	// checkout touches neither. That is the whole reason the claim lives in the journal.
	if !strings.Contains(contents(filepath.Join(c.dir, ".waypoint", "streams", "plan-a.jsonl")),
		`"branch":"main"`) {
		t.Error("the claim of the branch we came from must still be written down")
	}
	if code, _, stderr := c.run("--json", "stream", "claim", "nowhere"); code != exitUser ||
		!strings.Contains(stderr, string(CodeNoStream)) || !strings.Contains(stderr, "wp stream new") {
		t.Errorf("selecting an unknown stream = %d\n%s", code, stderr)
	}
	c.ok("stream", "claim", "plan-a")
	if got := c.json("--json", "status")["stream"]; got != "plan-a" {
		t.Errorf("an explicit use works on any branch: %v", got)
	}

	// The selection belongs to the branch it was last made on, so returning to main re-derives it
	// from the branch name - and says that it ignored the file rather than applying it quietly.
	gitOut(t, c, "checkout", "-q", "main")
	back := c.json("--json", "status")
	if back["stream"] != "main" || back["stream_source"] != "branch" {
		t.Errorf("after returning: %v / %v, want main derived from the branch", back["stream"], back["stream_source"])
	}
	// Nothing had to be "ignored here": the claim feature/other made belongs to that branch and is
	// written in its own journal, so this branch was never asked. What must hold is that the claim
	// survived the switch, and that no note about a foreign selection is printed.
	if note, _ := back["stream_note"].(string); strings.Contains(note, "ignored") {
		t.Errorf("there is no foreign selection to ignore any more: %q", note)
	}
	// On the branch the claim was moved to, that stream is the answer: it is written in its journal,
	// not remembered by a file in one working copy.
	gitOut(t, c, "checkout", "-q", "feature/other")
	there := c.json("--json", "status")
	if there["stream"] != "plan-a" || there["stream_source"] != "claim" {
		t.Errorf("on feature/other: %v / %v, want plan-a answering by its claim", there["stream"], there["stream_source"])
	}
	gitOut(t, c, "checkout", "-q", "main")
}

// The trap this whole feature exists for: the branch's own stream is finished, and every
// 'wp add' without -s is refused forever. A selection ends that, and the refusal says so.
func TestScenarioStreamClaimEscapesAMergedStream(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "the only step", "test -f go.mod")
	buildNode(t, c, node, "step.txt", "done\n")
	c.ok("merge")

	_, _, stderr := c.run("add", "one more thing", "--invariant", "test -f go.mod")
	if !strings.Contains(stderr, "already merged") {
		t.Fatalf("the merged guard must stay:\n%s", stderr)
	}
	if !strings.Contains(stderr, "wp stream claim") || !strings.Contains(stderr, "wp stream new") {
		t.Errorf("the refusal must offer both ways out:\n%s", stderr)
	}
	c.ok("stream", "new", "follow-up")
	added := c.json("--json", "add", "one more thing", "--invariant", "test -f go.mod")
	if added["stream"] != "follow-up" {
		t.Errorf("wp add went to %v after the new stream was created", added["stream"])
	}
	if c.json("--json", "status")["stream"] != "follow-up" {
		t.Error("the follow-up work is invisible in status")
	}
}

// TestScenarioStreamSelectionSingleRule pins the shape of the answer rather than its wording in
// three places: one order, one spelling per step, and every document saying where the choice came
// from. It exists because one release described the rule four ways — "per working copy", "the
// branch name for neither", "--branch hands it back" — and an agent that has to guess which stream
// it is about to write into guesses wrong quietly.
func TestScenarioStreamSelectionSingleRule(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "rule-alpha")
	addNode(t, c, "the alpha node", "true")

	// 1. the flag outranks everything, for one command only.
	flagged := c.json("--json", "--stream", "main", "status")
	if flagged["stream"] != "main" || flagged["stream_source"] != "flag" {
		t.Fatalf("with --stream: %v / %v, want main from the flag", flagged["stream"], flagged["stream_source"])
	}
	here := c.json("--json", "status")
	if here["stream"] != "rule-alpha" || here["stream_source"] != "claim" {
		t.Fatalf("after a one-off override: %v / %v, want the claim back", here["stream"], here["stream_source"])
	}

	// 2. an explicit selection, then the way back to the branch.
	c.ok("stream", "new", "rule-beta")
	doc := c.json("--json", "stream", "claim", "rule-beta")
	if doc["stream"] != "rule-beta" || doc["claimed"] != true {
		t.Fatalf("stream claim document = %v", doc)
	}
	back := c.json("--json", "stream", "claim", "--release")
	if back["stream"] != "main" || back["claimed"] != false {
		t.Errorf("claim --release = %v, want the branch to choose again", back)
	}
	if got := c.json("--json", "status")["stream_source"]; got != "branch" {
		t.Errorf("stream_source = %v, want branch once nothing is selected", got)
	}

	// 3. the retired second spelling is refused, and the refusal states the rule.
	code, _, stderr := c.run("--json", "stream", "claim", "--branch")
	if code == exitOK || !strings.Contains(stderr, "--stream") ||
		!strings.Contains(stderr, "is not a thing") || !strings.Contains(stderr, "branch name") {
		t.Errorf("the refusal must say the rule instead of the flag: %d\n%s", code, stderr)
	}

	// 4. the same three forms are what a human header reports, so a reader of prose and a reader of
	// JSON cannot be told different stories.
	c.ok("stream", "claim", "rule-alpha")
	header := c.ok("status")
	if !strings.Contains(header, "rule-alpha (the branch this stream claims)") {
		t.Errorf("the header must name the source:\n%s", header)
	}
	if listing := c.ok("stream", "list"); !strings.Contains(listing, "active stream: rule-alpha") {
		t.Errorf("wp stream list must name the active stream:\n%s", listing)
	}

	// 5. a claim belongs to the branch that wrote it. On a fresh branch there is nothing to ignore:
	// the answer comes from the branch name, and the claim made back on main stands untouched in
	// main's journal. That is the whole point of moving the state into the journals - the old working
	// copy could not be honest about this, because it held one selection for the whole repository.
	gitIn(t, c.dir, "checkout", "-q", "-b", "other-branch")
	derived := c.json("--json", "status")
	if derived["stream"] != "other-branch" || derived["stream_source"] != "branch" {
		t.Errorf("on a fresh branch: %v / %v, want other-branch derived from its name",
			derived["stream"], derived["stream_source"])
	}
	if note, _ := derived["stream_note"].(string); strings.Contains(note, "ignored") {
		t.Errorf("there is no foreign selection to ignore any more: %q", note)
	}
	if text := c.ok("status"); !strings.Contains(text, "other-branch") {
		t.Errorf("the human header must name the stream it is reporting:\n%s", text)
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(c.dir, dirName, "streams", "rule-alpha.jsonl"))),
		`"branch":"main"`) {
		t.Error("the claim rule-alpha made on main must still be there")
	}
}

// TestStreamUseIsGone pins the cut. The old verb described a selection that lived in this working
// copy; the model that stored it is gone, so keeping the word as an alias would document a thing
// that no longer exists and only postpone the confusion.
func TestStreamUseIsGone(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	code, _, stderr := c.run("--json", "stream", "use", "elsewhere")
	if code != exitUser || !strings.Contains(stderr, "wp stream use is gone") {
		t.Fatalf("'wp stream use' must refuse with the reason, not run: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "wp stream claim") || !strings.Contains(stderr, "--release") {
		t.Errorf("the refusal must teach the new verb and both of its forms:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "streams", "elsewhere.jsonl")); err == nil {
		t.Error("a refused subcommand created a journal")
	}

	// The new verb is what the reference, the help and the registry agree on.
	if !strings.Contains(c.ok("help", "stream"), "claim") {
		t.Errorf("wp help stream must show claim:\n%s", c.ok("help", "stream"))
	}
	for _, topic := range docsTopics {
		if strings.Contains(topic.body, "wp stream use <feature>") {
			t.Errorf("%s still documents the old verb", topic.name)
		}
	}
}
