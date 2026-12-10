package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M4 (part two): assembly. wp merge turns the verified nodes into staged changes without
// committing, and it must be atomic: either everything happened, or the developer tree is
// exactly as it was.

func stagedFiles(t *testing.T, c *harness) []string {
	t.Helper()
	return stagedFilesIn(t, c.dir)
}

func worktreeCount(t *testing.T, c *harness) int {
	t.Helper()
	return worktreeEntriesIn(t, c.dir)
}

func wpBranches(t *testing.T, c *harness) []string {
	t.Helper()
	out := strings.TrimSpace(gitIn(t, c.dir, "branch", "--list", "wp/*", "--format=%(refname:lstrip=2)"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// threeNodeGraph is A and B independent, C joining them: the shape a merge has to linearise.
func threeNodeGraph(t *testing.T, c *harness) (string, string, string) {
	t.Helper()
	c.ok("init")
	a := addNode(t, c, "add the parser", "test -f parser.go")
	b := addNode(t, c, "add the keystore", "test -f keystore.go")
	cc := addNode(t, c, "wire parser to keystore", "test -f parser.go && test -f keystore.go && test -f wire.go", a, b)
	buildNode(t, c, a, "parser.go", "package parser\n")
	buildNode(t, c, b, "keystore.go", "package keystore\n")
	buildNode(t, c, cc, "wire.go", "package wire\n")
	return a, b, cc
}

func TestScenarioMergeStagesWithoutCommitting(t *testing.T) {
	c := newGoProject(t)
	a, _, _ := threeNodeGraph(t, c)

	headBefore := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD"))
	worktrees := worktreeCount(t, c)
	if worktrees != 4 { // the repository plus three sandboxes
		t.Fatalf("worktrees = %d, want the sandbox of every node", worktrees)
	}

	dry := c.ok("merge", "--dry-run")
	for _, want := range []string{"parser.go", "keystore.go", "wire.go", "dry run", "nothing was changed"} {
		if !strings.Contains(dry, want) {
			t.Errorf("dry run output is missing %q:\n%s", want, dry)
		}
	}
	// A dry run changes nothing at all.
	if got := len(stagedFiles(t, c)); got != 0 {
		t.Errorf("--dry-run staged %d file(s), want none", got)
	}
	if worktreeCount(t, c) != worktrees {
		t.Error("--dry-run removed sandboxes")
	}
	if strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD")) != headBefore {
		t.Error("--dry-run moved HEAD")
	}

	out := c.ok("merge")
	for _, want := range []string{"merged 3 node(s)", "staged, nothing was committed", "git diff --cached"} {
		if !strings.Contains(out, want) {
			t.Errorf("merge output is missing %q:\n%s", want, out)
		}
	}

	// The whole graph landed in the working tree, staged, as one coherent change.
	staged := strings.Join(stagedFiles(t, c), " ")
	for _, want := range []string{"parser.go", "keystore.go", "wire.go"} {
		if !strings.Contains(staged, want) {
			t.Errorf("%s is not staged: %q", want, staged)
		}
	}
	for _, file := range []string{"parser.go", "keystore.go", "wire.go"} {
		if _, err := os.Stat(filepath.Join(c.dir, file)); err != nil {
			t.Errorf("the working tree lacks %s: %v", file, err)
		}
	}
	// No commit was created: SPEC.md section 1, no implicit commits.
	if got := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD")); got != headBefore {
		t.Errorf("HEAD moved from %s to %s: wp merge must leave the commit to the human", got[:8], headBefore[:8])
	}
	if log := gitIn(t, c.dir, "log", "--oneline"); strings.Contains(log, "wp(") {
		t.Errorf("a technical commit reached the branch:\n%s", log)
	}

	// Sandboxes and temporary branches are gone.
	if worktreeCount(t, c) != 1 {
		t.Errorf("worktrees after merge = %d, want only the main one", worktreeCount(t, c))
	}
	if left := wpBranches(t, c); len(left) != 0 {
		t.Errorf("temporary branches survived: %q", left)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "worktrees", "main", a)); !os.IsNotExist(err) {
		t.Error("the sandbox directory of a merged node still exists")
	}

	// The journal moved to the archive, with the merge recorded last.
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); !os.IsNotExist(err) {
		t.Error("the active journal should be gone after a full merge")
	}
	archivedRaw, err := os.ReadFile(filepath.Join(c.dir, ".waypoint", "archive", "main.jsonl"))
	if err != nil {
		t.Fatalf("the archived journal is missing: %v", err)
	}
	if !strings.Contains(string(archivedRaw), "GRAPH_MERGED") {
		t.Errorf("the archived journal must hold the merge record:\n%s", archivedRaw)
	}
	if !strings.Contains(string(archivedRaw), "WORKTREE_REMOVED") {
		t.Error("the cleanup of each sandbox belongs in the journal")
	}
	lastLine := strings.TrimSpace(string(archivedRaw))
	lastLine = lastLine[strings.LastIndex(lastLine, "\n")+1:]
	if !strings.Contains(lastLine, "GRAPH_MERGED") {
		t.Errorf("the merge must be the last record, got: %s", lastLine)
	}

	// Afterwards: the stream reads as finished and refuses further work.
	status := c.ok("status")
	if !strings.Contains(status, "merged into main") || !strings.Contains(status, "archived") {
		t.Errorf("status after merge:\n%s", status)
	}
	if code, _, stderr := c.run("--json", "add", "one more", "--invariant", "true"); code != exitUser ||
		!strings.Contains(stderr, string(CodeMerged)) {
		t.Errorf("adding to a merged stream must be refused: %d %s", code, stderr)
	}
	if code, _, stderr := c.run("--json", "merge"); code != exitUser ||
		!strings.Contains(stderr, string(CodeMerged)) {
		t.Errorf("merging twice must be refused: %d %s", code, stderr)
	}
	rows := c.json("stream", "list", "--json")["streams"].([]any)
	if len(rows) != 1 {
		t.Fatalf("stream list rows = %d, want the archived stream only", len(rows))
	}
	row := rows[0].(map[string]any)
	if row["state"] != "archived" || row["merged"] != true {
		t.Errorf("archived row = %v", row)
	}
}

func TestScenarioMergeRefusesAnUnfinishedGraph(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	a := addNode(t, c, "add the parser", "test -f parser.go")
	b := addNode(t, c, "add the keystore", "test -f keystore.go", a)
	buildNode(t, c, a, "parser.go", "package parser\n")
	c.ok("start", b) // B is started but never verified
	bHandle := handleOf(t, c, b)

	headBefore := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD"))
	indexBefore := strings.TrimSpace(gitIn(t, c.dir, "write-tree"))
	worktrees := worktreeCount(t, c)

	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("merging an unfinished graph must fail: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, bHandle) || !strings.Contains(stderr, "RUNNING") {
		t.Errorf("the error must name the blocking node and its state:\n%s", stderr)
	}
	// Nothing at all was changed.
	if got := strings.TrimSpace(gitIn(t, c.dir, "write-tree")); got != indexBefore {
		t.Error("a refused merge touched the index")
	}
	if got := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD")); got != headBefore {
		t.Error("a refused merge moved HEAD")
	}
	if worktreeCount(t, c) != worktrees {
		t.Error("a refused merge removed sandboxes")
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Error("a refused merge must not archive the journal")
	}
	if _, err := os.Stat(filepath.Join(c.dir, "parser.go")); !os.IsNotExist(err) {
		t.Error("a refused merge applied node content to the working tree")
	}

	// --force assembles what is verified and keeps the stream open.
	out := c.json("--json", "merge", "--partial")
	if out["staged"] != true || out["partial"] != true {
		t.Fatalf("force merge = %v/%v", out["staged"], out["partial"])
	}
	if staged := strings.Join(stagedFiles(t, c), " "); !strings.Contains(staged, "parser.go") {
		t.Errorf("the verified node was not applied: %q", staged)
	}
	if strings.Contains(strings.Join(stagedFiles(t, c), " "), "keystore.go") {
		t.Error("--partial applied an unverified node")
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Errorf("a partial merge must keep the stream active: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "archive", "main.jsonl")); err == nil {
		t.Error("a partial merge must not archive the journal")
	}
	if len(out["warnings"].([]any)) == 0 {
		t.Error("--force should warn about what stayed open")
	}
	// The unverified sandbox survives for the agent to continue in.
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "worktrees", "main", bHandle)); err != nil {
		t.Errorf("the sandbox of the unfinished node was removed: %v", err)
	}
	// The finished node is no longer workable, and the stream is not merged yet.
	if code, _, stderr := c.run("--json", "merge"); code != exitUser || !strings.Contains(stderr, bHandle) {
		t.Errorf("the second merge should still block on %s: %d %s", bHandle, code, stderr)
	}
}

// TestScenarioMergeBranchConflictLeavesTheWorkInPlace is the atomicity test of the session era: a
// conflict against the developer branch used to leave the tree byte for byte untouched and the
// only way forward was to start over. The session leaves the conflict visible - markers in the
// working tree, the session file, the ref - and 'wp merge --abort' is what takes the tree back.
// Nothing is lost either way: HEAD never moves, the journal is not archived, the sandboxes stay,
// and the node keeps its state.
func TestScenarioMergeBranchConflictLeavesTheWorkInPlace(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "rewrite the shared config", "test -f config.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "config.txt"), []byte("from the node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if code, _, _ := c.run("verify", node); code != exitOK {
		t.Fatalf("the node must verify: %d", code)
	}

	// The developer changes the same line on the branch while the node was open.
	if err := os.WriteFile(filepath.Join(c.dir, "config.txt"), []byte("from the branch\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, c.dir, "add", "config.txt")
	gitIn(t, c.dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid",
		"commit", "-qm", "branch changed the same line")

	headBefore := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD"))
	indexBefore := strings.TrimSpace(gitIn(t, c.dir, "write-tree"))
	diskBefore, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	worktrees := worktreeCount(t, c)

	code, _, stderr := c.run("--json", "merge")
	if code != exitUser {
		t.Fatalf("a conflicting merge must fail, got exit %d", code)
	}
	if !strings.Contains(stderr, string(CodeConflict)) {
		t.Errorf("the error code must be %s:\n%s", CodeConflict, stderr)
	}
	if !strings.Contains(stderr, "config.txt") {
		t.Errorf("the conflict must name the file:\n%s", stderr)
	}

	// HEAD never moves: the conflict is staged work, not a commit.
	if got := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD")); got != headBefore {
		t.Error("a conflicted merge moved HEAD")
	}
	if worktreeCount(t, c) != worktrees {
		t.Error("a conflicted merge removed sandboxes")
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Error("a conflicted merge archived the journal")
	}
	// The node keeps its state: the conflict is resolved in the working tree, not by redoing work.
	if got := nodeFor(t, c, node)["status"]; got != "VERIFIED" {
		t.Errorf("the node status = %v, want it untouched by a conflicted assembly", got)
	}
	if len(c.json("next", "--json")["nodes"].([]any)) != 0 {
		t.Error("a verified node must not reappear as work after a conflicted merge")
	}
	// The conflict is where a person can resolve it: markers in the file, the session in its
	// place, the ref that marks the session.
	diskAfter, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil {
		t.Fatalf("config.txt: %v", err)
	}
	if !strings.Contains(string(diskAfter), "<<<<<<<") {
		t.Errorf("the working tree must carry the markers:\n%s", diskAfter)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "merge", "main.json")); err != nil {
		t.Errorf("the merge session file is missing: %v", err)
	}
	if !refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("the merge session ref is missing")
	}

	// --abort is what takes the tree back: byte for byte what it was before the merge.
	if code, _, stderr := c.run("merge", "--abort"); code != exitOK {
		t.Fatalf("--abort must succeed: code %d\n%s", code, stderr)
	}
	if got := strings.TrimSpace(gitIn(t, c.dir, "write-tree")); got != indexBefore {
		t.Error("--abort did not restore the index")
	}
	diskRestored, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil || string(diskRestored) != string(diskBefore) {
		t.Errorf("--abort did not restore the working tree: %v %q", err, diskRestored)
	}
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "merge", "main.json")); !os.IsNotExist(err) {
		t.Error("--abort did not remove the session file")
	}
	if refExists(t, c.dir, "refs/wp/merge/main") {
		t.Error("--abort did not remove the session ref")
	}
}

func TestScenarioMergeKeepsWorkCommittedAfterPlanning(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "add the parser", "test -f parser.go")
	buildNode(t, c, node, "parser.go", "package parser\n")

	// Unrelated human commit on the branch after the node was planned.
	if err := os.WriteFile(filepath.Join(c.dir, "docs.md"), []byte("# docs\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, c.dir, "add", "docs.md")
	gitIn(t, c.dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid", "commit", "-qm", "docs")
	head := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD"))

	c.ok("merge")
	if got := strings.TrimSpace(gitIn(t, c.dir, "rev-parse", "HEAD")); got != head {
		t.Errorf("HEAD moved to %s, want the human commit %s", got[:8], head[:8])
	}
	for _, file := range []string{"docs.md", "parser.go"} {
		if _, err := os.Stat(filepath.Join(c.dir, file)); err != nil {
			t.Errorf("%s is missing after the merge: %v", file, err)
		}
	}
	if staged := strings.Join(stagedFiles(t, c), " "); !strings.Contains(staged, "parser.go") {
		t.Errorf("the node change is not staged: %q", staged)
	}
	// The branch file is not reported as a change: only the node work is staged.
	if staged := strings.Join(stagedFiles(t, c), " "); strings.Contains(staged, "docs.md") {
		t.Errorf("the already committed branch work shows up as a change: %q", staged)
	}
}

func TestScenarioMergeGuards(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "planned but untouched", "true")

	if code, _, stderr := c.run("--json", "merge"); code != exitUser ||
		!strings.Contains(stderr, "no verified nodes") {
		t.Errorf("merging a graph with nothing verified: %d %s", code, stderr)
	}
	if _, _, stderr := c.run("--json", "merge", "extra"); !strings.Contains(stderr, string(CodeBadArgs)) {
		t.Errorf("wp merge takes no arguments: %s", stderr)
	}
	// A stream with an archived twin is refused before anything is applied.
	archive := filepath.Join(c.dir, ".waypoint", "archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(archive, "main.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeStreamExists)) {
		t.Errorf("an archive collision must be refused: %d %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Error("the collision preflight must not touch the active journal")
	}
}

func TestScenarioMergeJSONContract(t *testing.T) {
	c := newGoProject(t)
	threeNodeGraph(t, c)

	doc := c.json("merge", "--json")
	if doc["staged"] != true || doc["dry_run"] != false || doc["partial"] != false {
		t.Fatalf("merge document = %v", doc)
	}
	if doc["stream"] != "main" || doc["branch"] != "main" {
		t.Errorf("stream/branch = %v/%v", doc["stream"], doc["branch"])
	}
	if len(doc["nodes"].([]any)) != 3 {
		t.Errorf("nodes = %v, want the three merged handles", doc["nodes"])
	}
	if len(doc["tree"].(string)) != 40 {
		t.Errorf("tree = %q, want the assembled tree id", doc["tree"])
	}
	changes := doc["changes"].([]any)
	if len(changes) != 3 {
		t.Fatalf("changes = %v, want one entry per file", changes)
	}
	first := changes[0].(map[string]any)
	if first["status"] != "A" || first["path"] == "" {
		t.Errorf("change entry = %v", first)
	}
	if len(doc["removed"].([]any)) != 3 {
		t.Errorf("removed = %v, want the three sandboxes", doc["removed"])
	}
	if !strings.Contains(doc["archived"].(string), "archive/main.jsonl") {
		t.Errorf("archived = %v", doc["archived"])
	}
	if doc["next_command"] != "git diff --cached && git commit" {
		t.Errorf("next_command = %v", doc["next_command"])
	}
}

// TestScenarioMergeRefusesToOverwriteUncommittedWork guards the assembly against destroying
// work that exists only in the working tree: the merge would write the same file.
func TestScenarioMergeRefusesToOverwriteUncommittedWork(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "change the config", "test -f config.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "config.txt"), []byte("from the node\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if code, _, _ := c.run("verify", node); code != exitOK {
		t.Fatalf("the node must verify: %d", code)
	}

	// Uncommitted human edit of the same file, never committed to the branch.
	if err := os.WriteFile(filepath.Join(c.dir, "config.txt"), []byte("unfinished human thought\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	before := strings.TrimSpace(gitIn(t, c.dir, "write-tree"))

	code, _, stderr := c.run("--json", "merge")
	if code != exitUser || !strings.Contains(stderr, string(CodeState)) {
		t.Fatalf("merging over uncommitted work must be refused: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "config.txt") || !strings.Contains(stderr, "uncommitted") {
		t.Errorf("the message must name the file and the reason:\n%s", stderr)
	}
	if !strings.Contains(stderr, "commit or stash") {
		t.Errorf("the hint must say what to do:\n%s", stderr)
	}
	// Nothing changed, and the human work is still there untouched.
	if got := strings.TrimSpace(gitIn(t, c.dir, "write-tree")); got != before {
		t.Error("the refused merge modified the index")
	}
	content, err := os.ReadFile(filepath.Join(c.dir, "config.txt"))
	if err != nil || !strings.Contains(string(content), "unfinished human thought") {
		t.Errorf("the uncommitted work was damaged: %v %q", err, content)
	}
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")); err != nil {
		t.Error("the journal must stay active after a refusal")
	}

	// Once the human commits, the merge proceeds and resolves by conflict or by merge-tree.
	gitIn(t, c.dir, "add", "config.txt")
	gitIn(t, c.dir, "-c", "user.name=human", "-c", "user.email=human@example.invalid",
		"commit", "-qm", "human edit committed")
	mergeCode, _, mergeErr := c.run("--json", "merge")
	if mergeCode == exitOK {
		merged, rerr := os.ReadFile(filepath.Join(c.dir, "config.txt"))
		if rerr != nil {
			t.Fatalf("read: %v", rerr)
		}
		if !strings.Contains(string(merged), "from the node") {
			t.Errorf("the merged content should hold the node version: %q", merged)
		}
	} else if !strings.Contains(mergeErr, string(CodeConflict)) {
		t.Errorf("after the commit the merge must either apply or report a conflict: %d\n%s", mergeCode, mergeErr)
	}
}
