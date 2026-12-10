package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
)

// The observable half of the release: telemetry for a node somebody is holding open, the way
// back out of a wedged attempt, and the limits a caller can move with flags.

func TestScenarioNextReportsRunningTelemetry(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f shared.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	handle := handleOf(t, c, node) // next and status name the node by its handle

	doc := c.json("next", "--json")
	if len(doc["nodes"].([]any)) != 0 {
		t.Errorf("a running node must not be offered as work: %v", doc["nodes"])
	}
	running := doc["running"].([]any)
	if len(running) != 1 {
		t.Fatalf("running = %v, want the one node that holds a sandbox", doc["running"])
	}
	if doc["running_count"] != float64(1) {
		t.Errorf("running_count = %v", doc["running_count"])
	}
	held := running[0].(map[string]any)
	if held["status"] != "RUNNING" || held["short"] != handle {
		t.Errorf("running entry = %v", held)
	}
	if held["sandbox"] == "" || !strings.Contains(held["sandbox"].(string), "worktrees") {
		t.Errorf("sandbox = %v, want the worktree path", held["sandbox"])
	}
	if held["started_at"] == "" || held["started_at"] == "1970-01-01T00:00:00Z" {
		t.Errorf("started_at = %v, want the timestamp of NODE_STARTED", held["started_at"])
	}
	if held["elapsed"] == "" {
		t.Error("elapsed must be reported, even when the attempt is a second old")
	}
	if held["command"] != "wp replay "+handle {
		t.Errorf("the release command = %v", held["command"])
	}

	human := c.ok("next")
	for _, want := range []string{"held open by a running attempt", handle, "wp replay " + handle} {
		if !strings.Contains(human, want) {
			t.Errorf("wp next does not name the held sandbox (%s):\n%s", want, human)
		}
	}
	if !strings.Contains(human, filepath.Base(sandbox)) {
		t.Errorf("the human output should show the sandbox handle:\n%s", human)
	}

	// status says the same thing instead of "already started".
	status := c.json("status", "--json")
	unfinished, _ := status["unfinished"].([]any)
	if len(unfinished) != 1 {
		t.Fatalf("unfinished = %v", status["unfinished"])
	}
	reason := unfinished[0].(map[string]any)["reason"].(string)
	if !strings.Contains(reason, "running for") || !strings.Contains(reason, "wp replay") {
		t.Errorf("the RUNNING reason must be honest telemetry: %q", reason)
	}
}

func TestScenarioReplayReleasesAWedgedNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	kept := addNode(t, c, "parse the header", "test -f shared.txt")
	sandbox := strings.TrimSpace(c.ok("start", kept))
	branch := nodeFor(t, c, kept)["branch"].(string)

	// The worker started the sandbox and never produced a commit: the claim is all there is to
	// release, so replay records that and hands the node back.
	doc := c.json("replay", "--json", kept)
	if doc["released"] != true || doc["status"] != "READY" {
		t.Fatalf("release = %v / %v, want a released node back in READY", doc["released"], doc["status"])
	}
	if _, err := os.Stat(sandbox); err != nil {
		t.Errorf("the sandbox is kept by default for whoever picks the node up: %v", err)
	}
	if out := gitOut(t, c, "branch", "--list", branch); strings.TrimSpace(out) == "" {
		t.Error("the temporary branch must survive a release")
	}
	kinds := journalKinds(t, c, "main")
	if kinds[ledger.KindNodeAborted] != 1 {
		t.Errorf("NODE_ABORTED records = %d, want 1: %v", kinds[ledger.KindNodeAborted], kinds)
	}
	if kinds[ledger.KindWorktreeRemoved] != 0 {
		t.Errorf("nothing was cleaned, so no WORKTREE_REMOVED belongs in the journal: %v", kinds)
	}
	// The node is workable again, and next no longer lists it as held open.
	if len(c.json("next", "--json")["running"].([]any)) != 0 {
		t.Error("a released node must stop showing up as running")
	}
	if !strings.Contains(c.ok("status"), "READY") {
		t.Errorf("the released node must be workable again:\n%s", c.ok("status"))
	}

	// --clean also drops the sandbox and puts the branch back on the base.
	discarded := addNode(t, c, "sign tokens", "test -f tokens.txt")
	second := strings.TrimSpace(c.ok("start", discarded))
	human := c.ok("replay", discarded, "--clean")
	if !strings.Contains(human, "READY") || !strings.Contains(human, "released") {
		t.Errorf("the human output must state the release:\n%s", human)
	}
	if len(statusNodes(t, c.json("status", "--json"))) != 2 {
		t.Error("a release must not remove the node from the graph")
	}
	wedged := addNode(t, c, "wire handlers", "test -f tokens.txt")
	strings.TrimSpace(c.ok("start", wedged))
	doc = c.json("replay", "--json", wedged, "--clean")
	if doc["clean"] != true || doc["status"] != "READY" {
		t.Fatalf("--clean release = %v", doc)
	}
	if _, err := os.Stat(second); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sandbox is still there after --clean: %v", err)
	}
	tip := strings.TrimSpace(gitOut(t, c, "rev-parse", doc["node"].(map[string]any)["branch"].(string)))
	base := doc["node"].(map[string]any)["base_commit"].(string)
	if tip != base {
		t.Errorf("the branch is at %.12s, --clean must put it back on the base %.12s", tip, base)
	}
	// The document names what was cleaned and the node no longer claims the sandbox or the
	// snapshot it left behind.
	view := doc["node"].(map[string]any)
	if view["worktree"] != "" || view["commit"] != "" {
		t.Errorf("a --clean release must drop the claim on the sandbox and the snapshot: %v / %v",
			view["worktree"], view["commit"])
	}
	if len(doc["cleaned"].([]any)) != 2 {
		t.Errorf("cleaned = %v, want the sandbox path and the branch line", doc["cleaned"])
	}
	kinds = journalKinds(t, c, "main")
	if kinds[ledger.KindWorktreeRemoved] != 2 {
		t.Errorf("both cleaned sandboxes must be recorded: %v", kinds)
	}
	if kinds[ledger.KindNodeAborted] != 3 {
		t.Errorf("every release is its own record: %v", kinds)
	}

	// --clean is a statement about a running claim, not about a stale patch.
	stale := addNode(t, c, "wire handlers", "test -f shared.txt", kept)
	buildNode(t, c, kept, "shared.txt", "helper v1\n")
	// The node has to hold a patch for 'wp edit' above it to invalidate anything: an unstarted node
	// starts from whatever its parents are now, so it stays PENDING and has no claim to release.
	buildNode(t, c, stale, "handlers.go", "package handlers\n")
	c.ok("edit", kept, "parse the header again", "--invariant", "test -f shared.txt")
	if statuses(t, c)[stale] != "STALE" {
		t.Fatalf("precondition: %v", statuses(t, c))
	}
	if code, _, stderr := c.run("--json", "replay", stale, "--clean"); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Errorf("--clean on a STALE node = %d\n%s", code, stderr)
	}
}

func TestScenarioReplayReleaseKeepsTheAttemptBudget(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f shared.txt")
	c.ok("start", node)
	// One failed check, then the worker is restarted and never comes back.
	verifyJSON(t, c, node)
	c.ok("start", node)
	if statuses(t, c)[node] != "RUNNING" {
		t.Fatalf("precondition: %v", statuses(t, c))
	}

	doc := c.json("replay", "--json", node)
	if doc["status"] != "HEALING" {
		t.Errorf("status = %v, want HEALING: the node already spent an attempt", doc["status"])
	}
	if doc["node"].(map[string]any)["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want the spent attempt kept", doc["node"].(map[string]any)["attempts"])
	}
}

func TestScenarioEditGateAndBudget(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f shared.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))

	// Burn the healing budget, then hand it back.
	for range graph.MaxAttempts {
		verifyJSON(t, c, node)
	}
	if statuses(t, c)[node] != "BLOCKED" {
		t.Fatalf("precondition: %v", statuses(t, c))
	}
	if code, _, stderr := c.run("--json", "edit", node, "--reset-attempts", "--review", "--no-review"); code != exitUser ||
		!strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("--review and --no-review together = %d\n%s", code, stderr)
	}
	doc := c.json("edit", "--json", node, "--reset-attempts")
	if !hasChange(doc, "attempts") || doc["attempts_reset"] != float64(graph.MaxAttempts) {
		t.Errorf("changed = %v, attempts_reset = %v", doc["changed"], doc["attempts_reset"])
	}
	if doc["node"].(map[string]any)["status"] != "HEALING" {
		t.Errorf("a reset budget must unblock the node: %v", doc["node"].(map[string]any)["status"])
	}
	if doc["invalidated"] != nil && len(doc["invalidated"].([]any)) != 0 {
		t.Errorf("a budget decision must not invalidate descendants: %v", doc["invalidated"])
	}
	if kinds := journalKinds(t, c, "main"); kinds[ledger.KindAttemptsReset] != 1 {
		t.Errorf("ATTEMPTS_RESET records = %d, want 1: %v", kinds[ledger.KindAttemptsReset], kinds)
	}
	// A second reset has nothing to do: the node is not blocked any more.
	if code, _, stderr := c.run("--json", "edit", node, "--reset-attempts"); code != exitUser ||
		!strings.Contains(stderr, string(CodeState)) {
		t.Errorf("resetting an unblocked node = %d\n%s", code, stderr)
	}

	// The gate opens, a passing check stops at REVIEW, and closing it does not silently verify.
	c.json("edit", "--json", node, "--review")
	if !hasChange(c.json("edit", "--json", node, "--review"), "review") {
		t.Error("the gate must be reported as changed")
	}
	if err := os.WriteFile(filepath.Join(sandbox, "shared.txt"), []byte("now\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if doc := c.json("verify", "--json", node); doc["status"] != "REVIEW" {
		t.Fatalf("a gated node that passed = %v, want REVIEW", doc["status"])
	}
	closed := c.json("edit", "--json", node, "--no-review")
	if !hasChange(closed, "review") {
		t.Error("--no-review must report the gate as changed")
	}
	warnings, _ := closed["warnings"].([]any)
	mentioned := false
	for _, item := range warnings {
		if strings.Contains(item.(string), "wp approve") {
			mentioned = true
		}
	}
	if !mentioned {
		t.Errorf("closing a gate the node already passed must point at wp approve: %v", closed["warnings"])
	}
	if statuses(t, c)[node] != "REVIEW" {
		t.Errorf("wp edit must not verify a node by itself: %v", statuses(t, c)[node])
	}
	if doc := c.json("approve", "--json", node); doc["status"] != "VERIFIED" {
		t.Errorf("approve after closing the gate = %v", doc["status"])
	}
}

func TestScenarioInspectSizesAndBounds(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "parse the header", "test -f shared.txt && test -f vendor/big.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	write := func(rel string, lines int) {
		t.Helper()
		var b strings.Builder
		for i := range lines {
			fmt.Fprintf(&b, "line %d of %s\n", i, rel)
		}
		path := filepath.Join(sandbox, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("shared.txt", 3)
	write("vendor/big.txt", 40)
	c.ok("verify", node)

	doc := c.json("inspect", "--json", node)
	view := doc["node"].(map[string]any)
	summary := view["diff_summary"].(map[string]any)
	if summary["files"] != float64(2) {
		t.Errorf("diff_summary = %v, want both changed paths", summary)
	}
	if view["config"].(map[string]any)["verify_timeout"] != verifier.DefaultTimeout.String() {
		t.Errorf("inspect must state the verifier bound: %v", view["config"])
	}
	if view["config"].(map[string]any)["max_attempts"] != float64(graph.MaxAttempts) {
		t.Errorf("inspect must state the healing budget: %v", view["config"])
	}
	if !strings.Contains(c.json("inspect", "--json", node, "--diff")["node"].(map[string]any)["diff"].(string), "vendor/big.txt") {
		t.Error("--diff must contain the vendored change")
	}
	if view["diff"] != "" {
		t.Error("the unfiltered default view must not hand the patch over")
	}

	filtered := c.json("inspect", "--json", node, "--diff", "--exclude", "vendor")
	fview := filtered["node"].(map[string]any)
	if fview["diff_summary"].(map[string]any)["files"] != float64(1) {
		t.Errorf("--exclude must narrow the counts too: %v", fview["diff_summary"])
	}
	if strings.Contains(fview["diff"].(string), "vendor/big.txt") {
		t.Error("--exclude must keep the path out of the patch")
	}
	if excluded, _ := fview["excluded"].([]any); len(excluded) != 1 || excluded[0] != "vendor" {
		t.Errorf("excluded = %v, want the pattern the caller passed", fview["excluded"])
	}

	statOnly := c.json("inspect", "--json", node, "--stat")["node"].(map[string]any)
	if statOnly["diff"] != "" {
		t.Error("--stat must not ship the whole patch")
	}
	if len(statOnly["diff_numstat"].([]any)) != 2 {
		t.Errorf("--stat must report per-file numbers: %v", statOnly["diff_numstat"])
	}
	if !strings.Contains(c.ok("inspect", node, "--stat"), "change size:") {
		t.Error("the human output must show the counted change")
	}

	// Nothing clips the patch: --diff returns it whole, --stat and the default return none of it,
	// and diff_bytes says how much either way - so a caller can price the patch before asking.
	full := c.json("inspect", "--json", node)["node"].(map[string]any)
	if full["diff_bytes"] == float64(0) || full["diff"] != "" {
		t.Errorf("the default view = %v bytes of patch withheld with %q shown", full["diff_bytes"], full["diff"])
	}
	shipped := c.json("inspect", "--json", node, "--diff")["node"].(map[string]any)
	if shipped["diff_bytes"] != float64(len(shipped["diff"].(string))) || shipped["diff_bytes"] == float64(0) {
		t.Errorf("diff_bytes = %v, want the size of the whole patch", shipped["diff_bytes"])
	}
	for _, removed := range []string{"max_bytes", "truncated"} {
		if _, present := full[removed]; present {
			t.Errorf("inspect still reports %q, a bound that no longer exists", removed)
		}
	}
	// An unknown flag is refused by the argument parser, so --max-bytes cannot come back quietly.
	if code, _, stderr := c.run("--json", "inspect", node, "--max-bytes", "200"); code != exitUser ||
		!strings.Contains(stderr, "flag provided but not defined") {
		t.Errorf("--max-bytes must be gone: %d\n%s", code, stderr)
	}
}

func TestScenarioMergeGuardIsFlagged(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "generate the wire code", "test -f gen/index.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	for i := range 60 {
		path := filepath.Join(sandbox, fmt.Sprintf("gen/part%02d.txt", i))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("generated\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(sandbox, "gen", "index.txt"), []byte("60 parts\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	c.ok("verify", node)

	// The default guard refuses: 61 files is more than the default 50.
	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeMergeTooLarge)) {
		t.Fatalf("an oversized change must be refused: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "61 files") {
		t.Errorf("the message must state the measured size:\n%s", stderr)
	}

	// A dry run only warns, and reports the guard it would have applied.
	dry := c.json("merge", "--json", "--dry-run")
	if dry["guard"].(map[string]any)["exceeded"] != true {
		t.Errorf("dry-run must report the breach without acting: %v", dry["guard"])
	}
	if dry["staged"] != false {
		t.Error("--dry-run changes nothing")
	}

	// Excluding generated paths narrows the measurement, and says so in the document.
	quiet := c.json("merge", "--json", "--dry-run", "--exclude", "gen")
	if quiet["size"].(map[string]any)["files"] != float64(0) {
		t.Errorf("--exclude must narrow the counted change: %v", quiet["size"])
	}
	if quiet["guard"].(map[string]any)["exceeded"] != false {
		t.Error("within the guard after excluding the generated tree")
	}
	if quiet["excluded"].([]any)[0] != "gen" {
		t.Errorf("the report must name the filter: %v", quiet["excluded"])
	}

	// The axes are flags: moving them up lets the merge through without --yes.
	doc := c.json("merge", "--json", "--max-files", "100", "--max-lines", "5000")
	if doc["staged"] != true {
		t.Fatalf("the guard must be movable: %v", doc["guard"])
	}
	if doc["guard"].(map[string]any)["max_files"] != float64(100) {
		t.Errorf("guard = %v, want the bounds that were used", doc["guard"])
	}
	if len(gitOut(t, c, "status", "--porcelain")) == 0 {
		t.Error("the assembled change must be staged")
	}
}

func TestGuardFlagsParseOnceAndDefault(t *testing.T) {
	// The numeric flags share one reader, so a bad value is refused the same way everywhere and
	// zero means "this axis is off".
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	fs.String("max-files", "", "")
	fs.String("max-lines", "", "")
	fs.String("max-bytes", "", "")
	fs.String("limit", "", "")
	in := &invocation{fs: fs, app: &app{}}

	for _, name := range []string{"max-files", "max-lines", "max-bytes", "limit"} {
		if _, err := in.Int(name, 7); err != nil {
			t.Errorf("an absent %s must fall back to the default: %v", name, err)
		}
	}
	if got, err := in.Int("max-files", 50); err != nil || got != 50 {
		t.Errorf("Int(max-files) = %v, %v", got, err)
	}

	if err := fs.Parse([]string{"--max-files", "abc"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := in.Int("max-files", 50); err == nil || !strings.Contains(err.Error(), "wants a number") {
		t.Errorf("a non-numeric bound = %v, want a user error", err)
	}
	if err := fs.Parse([]string{"--max-lines", "-5"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := in.Int("max-lines", 3000); err == nil || !strings.Contains(err.Error(), "cannot be negative") {
		t.Errorf("a negative bound = %v, want a user error", err)
	}

	// Zero turns an axis off, and both axes off means the guard never speaks.
	off := mergeGuard{}
	if got := off.exceeded(map[string]any{"measured": true, "files": 10000, "lines": 100000}); got != "" {
		t.Errorf("a disabled guard said %q", got)
	}
	onlyFiles := mergeGuard{Files: 50}
	if got := onlyFiles.exceeded(map[string]any{"measured": true, "files": 51, "lines": 1 << 30}); got != "51 files" {
		t.Errorf("single axis = %q, want only the file axis", got)
	}
	if onlyFiles.text() != "50 files" {
		t.Errorf("text = %q", onlyFiles.text())
	}
	if unmeasured := (mergeGuard{Files: 1}).exceeded(map[string]any{"measured": false}); unmeasured != "" {
		t.Error("a change git could not measure must not be blamed for its size")
	}
}
