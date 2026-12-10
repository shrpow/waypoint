package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sandbox is wp's scratch directory for one node: its journal is the repository's, its branch is
// temporary and its content is disposable. State changes typed from there are the one mistake an
// agent can make silently - `wp add` in a sandbox would write a second .waypoint nobody merges -
// so the CLI refuses them, and reads must survive it: an agent works inside a sandbox and has to be
// able to see the graph it is working for.

// runAt runs the CLI with the process working directory somewhere else than the test repository -
// which is the whole point of a sandbox: the same binary, typed from the wrong place.
func (c *harness) runAt(dir string, args ...string) (int, string, string) {
	c.t.Helper()
	var stdout, stderr strings.Builder
	code := run(args, &stdout, &stderr, dir)
	return code, stdout.String(), stderr.String()
}

// jsonAt runs a command that must succeed and decodes its stdout.
func (c *harness) jsonAt(dir string, args ...string) map[string]any {
	c.t.Helper()
	code, stdout, stderr := c.runAt(dir, args...)
	if code != exitOK {
		c.t.Fatalf("wp %v in %s exited %d\nstdout:\n%s\nstderr:\n%s", args, dir, code, stdout, stderr)
	}
	return decode(c.t, stdout)
}

// okAt is cli.ok for a command typed somewhere else.
func (c *harness) okAt(dir string, args ...string) string {
	c.t.Helper()
	code, stdout, stderr := c.runAt(dir, args...)
	if code != exitOK {
		c.t.Fatalf("wp %v in %s exited %d\nstdout:\n%s\nstderr:\n%s", args, dir, code, stdout, stderr)
	}
	return stdout
}

// errCode reads the code of the JSON failure object wp writes on stderr with --json.
func errCode(t *testing.T, stderr string) string {
	t.Helper()
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			continue
		}
		if e, ok := doc["error"].(map[string]any); ok {
			code, _ := e["code"].(string)
			return code
		}
	}
	t.Fatalf("no JSON error object on stderr:\n%s", stderr)
	return ""
}

// hintLine is the hint wp printed for a human, isolated from the reason above it, so a test can
// say what the hint must and must not name.
func hintLine(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "hint: ") {
			return line
		}
	}
	return ""
}

// mutationCases is one plausible invocation of every state-changing command. The arguments would
// all succeed from the repository root of these tests, so a refusal can only come from the rule.
func mutationCases(handle string) [][]string {
	return [][]string{
		{"init"},
		{"stream", "new", "sandbox-spike"},
		{"stream", "claim", "main"},
		{"fsck", "--fix"},
		{"add", "a node planned in a sandbox", "--invariant", "true"},
		{"rm", handle},
		{"edit", handle, "a node re-described in a sandbox"},
		{"link", handle, "--after", handle},
		{"fork", handle, "an alternative hypothesis"},
		{"pick", handle},
		{"start", handle},
		{"verify", handle},
		{"replay", handle},
		{"approve", handle},
		{"merge"},
		{"merge", "--dry-run"},
	}
}

// assertRefused checks the shape of one refusal: exit 1, the rule named, the root pointed at, and
// no result printed as if the change had happened.
func assertRefused(t *testing.T, label string, code int, stdout, stderr string) {
	t.Helper()
	if code != exitUser {
		t.Errorf("%s: exit code %d, want %d\nstderr:\n%s", label, code, exitUser, stderr)
	}
	if !strings.Contains(stderr, "node sandbox") {
		t.Errorf("%s: the message must name the rule:\n%s", label, stderr)
	}
	if !strings.Contains(stderr, "hint:") || !strings.Contains(stderr, "repository root") {
		t.Errorf("%s: the hint must say where to run wp:\n%s", label, stderr)
	}
	if !strings.HasPrefix(stderr, "wp: ") {
		t.Errorf("%s: a refusal is a wp failure line, got:\n%s", label, stderr)
	}
	if strings.Contains(stdout, `"ok": true`) || strings.Contains(stdout, "created stream") {
		t.Errorf("%s: a refused command must not report a change:\n%s", label, stdout)
	}
}

// fixFlagSet builds the parsed options of one 'wp fsck' invocation, so the table can ask what the
// command claims it changes without running it.
func fixFlagSet(t *testing.T, fix bool) *flag.FlagSet {
	t.Helper()
	fs := flag.NewFlagSet("fsck", flag.ContinueOnError)
	fs.Bool("fix", fix, "")
	return fs
}

func TestScenarioMutateRefusedInSandbox(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	id := addNode(t, c, "parse the header", "go test ./auth -run TestParse")
	sandbox := strings.TrimSpace(c.ok("start", id))
	if !insideWorktrees(sandbox) {
		t.Fatalf("precondition: %s is not under %s/worktrees", sandbox, dirName)
	}

	// Detach the sandbox HEAD so the directory is the only thing that can identify it. If the
	// branch rule were doing the work here, these refusals would prove nothing about rule one.
	gitIn(t, sandbox, "checkout", "-q", "--detach")
	if out := strings.TrimSpace(gitIn(t, sandbox, "rev-parse", "--abbrev-ref", "HEAD")); out != "HEAD" {
		t.Fatalf("precondition: the sandbox HEAD is %q, want detached", out)
	}

	records := c.journalLineCount("main")
	for _, args := range mutationCases(id) {
		// -s main keeps the stream resolvable from the sandbox, so the refusal cannot be a
		// side effect of an unusable branch name.
		code, stdout, stderr := c.runAt(sandbox, append([]string{"--json", "-s", "main"}, args...)...)
		assertRefused(t, "wp "+strings.Join(args, " "), code, stdout, stderr)
		if got := errCode(t, stderr); got != string(CodeSandbox) {
			t.Errorf("wp %v: error code %q, want %q", args, got, CodeSandbox)
		}
	}

	if after := c.journalLineCount("main"); after != records {
		t.Errorf("a refusal wrote %d journal records, want 0", after-records)
	}
	if _, err := os.Stat(filepath.Join(sandbox, dirName)); !os.IsNotExist(err) {
		t.Errorf("a refused wp init created %s inside the sandbox: %v", dirName, err)
	}

	// The same rule as prose: reason first, then the hint, in the shape every failure uses.
	_, _, stderr := c.runAt(sandbox, "add", "one more node", "--invariant", "true")
	if !strings.Contains(stderr, sandbox) {
		t.Errorf("the refusal must name the sandbox it refused in:\n%s", stderr)
	}
	hint := hintLine(stderr)
	if want := sandboxRoot(sandbox); want == "" || !strings.Contains(hint, want) {
		t.Errorf("the hint must name the repository root to run from (%q):\n%s", want, hint)
	}
	if strings.Contains(hint, filepath.Join(dirName, "worktrees")) {
		t.Errorf("the hint must not send the user back into a sandbox:\n%s", hint)
	}

	// And the same binary from the repository root still writes: the rule is about the directory.
	c.ok("add", "planned at the repository root", "--invariant", "true")
	if got := c.journalLineCount("main"); got != records+1 {
		t.Errorf("journal records after the root write = %d, want %d", got, records+1)
	}

	// Through the real process, so the exit status the CLI returns is the one an agent sees.
	out := runIn(sandbox, nil, binary(t), "merge").exec(t)
	if out.code != exitUser || !strings.Contains(out.stderr, "node sandbox") {
		t.Errorf("the binary refused with code %d:\n%s", out.code, out.stderr)
	}
}

func TestScenarioMutateRefusedOnWpBranch(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	id := addNode(t, c, "read the branch rule", "go test ./auth -run TestParse")
	// The temporary branch carries the handle, which is what it is printed by and not what a
	// command is addressed by.
	handle := handleOf(t, c, id)

	// A node branch checked out at the repository root: nothing about the path says sandbox, so
	// only HEAD can trigger the rule.
	gitIn(t, c.dir, "checkout", "-q", "-b", "wp/main/"+handle)
	if insideWorktrees(c.dir) {
		t.Fatalf("precondition: %s must not be a sandbox path", c.dir)
	}

	records := c.journalLineCount("main")
	for _, args := range mutationCases(id) {
		code, stdout, stderr := c.runAt(c.dir, append([]string{"--json", "-s", "main"}, args...)...)
		assertRefused(t, "wp "+strings.Join(args, " "), code, stdout, stderr)
		if got := errCode(t, stderr); got != string(CodeSandbox) {
			t.Errorf("wp %v: error code %q, want %q", args, got, CodeSandbox)
		}
	}
	_, _, stderr := c.runAt(c.dir, "add", "x", "--invariant", "true")
	if !strings.Contains(stderr, "wp/main/"+handle) {
		t.Errorf("the refusal must name the branch that made it one:\n%s", stderr)
	}
	if got := c.journalLineCount("main"); got != records {
		t.Errorf("a refusal wrote %d journal records, want 0", got-records)
	}

	// Reads are not the branch's business either way.
	c.okAt(c.dir, "-s", "main", "status")
	c.okAt(c.dir, "-s", "main", "next")
	c.okAt(c.dir, "-s", "main", "graph")

	// Back on a developer branch the very same commands run.
	gitIn(t, c.dir, "checkout", "-q", "main")
	c.ok("add", "written on a developer branch", "--invariant", "true")
	c.ok("stream", "new", "planned-after-the-branch")
}

func TestScenarioReadsStillWorkFromSandbox(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	id := addNode(t, c, "write the notes", "test -f notes.txt")
	sandbox := strings.TrimSpace(c.ok("start", id))
	if err := os.WriteFile(filepath.Join(sandbox, "notes.txt"), []byte("from the sandbox\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The work of the node, as wp verify would snapshot it: inspect reads the committed diff of the
	// sandbox against the base it was built on.
	gitIn(t, sandbox, "add", "notes.txt")
	gitIn(t, sandbox, "commit", "-qm", "node work")

	for _, args := range [][]string{
		{"version"}, {"--json", "version"},
		{"status"}, {"--json", "status", "-s", "main"},
		{"next"}, {"--json", "next", "-s", "main"},
		{"graph"}, {"--json", "graph", "-s", "main"},
		{"history"}, {"--json", "history", "-s", "main"}, {"history", "-s", "main", id},
		{"inspect", "-s", "main", id}, {"--json", "inspect", "-s", "main", id},
		{"inspect", "--diff", "-s", "main", id}, {"--json", "inspect", "--diff", "-s", "main", id},
		{"stream", "list"}, {"--json", "stream", "list"},
		// The audit is the read that looks at the whole store, including the sandbox it is typed in.
		{"fsck"}, {"--json", "fsck"},
	} {
		code, stdout, stderr := c.runAt(sandbox, args...)
		if code != exitOK {
			t.Errorf("wp %v from the sandbox exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
		}
		if strings.Contains(stderr, "node sandbox") {
			t.Errorf("wp %v from the sandbox was refused as a write:\n%s", args, stderr)
		}
	}

	// "keep working" means they read the repository, not an empty directory: the sandbox carries no
	// .waypoint of its own, so the graph, the running claim and the diff have to come from the root.
	doc := c.jsonAt(sandbox, "--json", "status", "-s", "main")
	nodes := statusNodes(t, doc)
	if len(nodes) != 1 || nodes[0]["short"] != handleOf(t, c, id) {
		t.Errorf("status from the sandbox = %v, want the one node of the stream", doc["summary"])
	}
	if nodes[0]["status"] != "RUNNING" {
		t.Errorf("status = %v, want the node still held open", nodes[0]["status"])
	}
	next := c.jsonAt(sandbox, "--json", "next", "-s", "main")
	running := next["running"].([]any)
	if len(running) != 1 || running[0].(map[string]any)["sandbox"] == "" {
		t.Errorf("next from the sandbox lost the running claim: %v", running)
	}
	view := c.jsonAt(sandbox, "--json", "inspect", "-s", "main", id)["node"].(map[string]any)
	if view["diff_source"] != "worktree" {
		t.Errorf("diff_source = %v, want the live sandbox", view["diff_source"])
	}
	if view["diff"] != "" {
		t.Error("the default sandbox view must not ship the patch")
	}
	if shipped := c.jsonAt(sandbox, "--json", "inspect", "--diff", "-s", "main", id)["node"].(map[string]any); !strings.Contains(shipped["diff"].(string), "notes.txt") {
		t.Error("the sandbox diff must be readable from inside the sandbox")
	}
	listed := c.jsonAt(sandbox, "--json", "stream", "list")["streams"].([]any)
	if len(listed) == 0 {
		t.Error("stream list from a sandbox must still find the journals of the repository")
	}

	// stream is the command whose rule depends on the argument: list reads, new writes.
	if _, _, stderr := c.runAt(sandbox, "stream", "list"); strings.Contains(stderr, string(CodeSandbox)) {
		t.Errorf("wp stream list is a read and must not be refused:\n%s", stderr)
	}
	for _, args := range [][]string{{"stream", "new", "from-sandbox"}, {"stream", "claim", "main"}} {
		code, _, stderr := c.runAt(sandbox, args...)
		if code != exitUser || !strings.Contains(stderr, "node sandbox") {
			t.Errorf("wp %v from the sandbox: code %d, stderr:\n%s", args, code, stderr)
		}
	}

	// A mutation refused in the sandbox is still allowed at the root.
	c.ok("verify", id)
}

// TestScenarioSandboxRuleCoversTheCommandTable pins which commands are state-changing, because the
// guard is a property of the table rather than of each scenario: a verb added without a mark would
// silently accept writes from a sandbox.
func TestScenarioSandboxRuleCoversTheCommandTable(t *testing.T) {
	mutating := []string{"init", "stream", "add", "rm", "edit", "link", "fork", "pick", "start", "verify", "replay", "approve", "merge", "fsck"}
	readOnly := []string{"version", "next", "status", "graph", "inspect"}
	want := map[string]bool{}
	for _, name := range mutating {
		want[name] = true
	}
	for _, name := range append(append([]string{}, mutating...), readOnly...) {
		cmd, ok := commands[name]
		if !ok {
			t.Errorf("wp %s is not registered", name)
			continue
		}
		if cmd.mutates != want[name] {
			t.Errorf("wp %s mutates = %v, want %v", name, cmd.mutates, want[name])
		}
	}
	// And the sandbox scenarios must actually try them: a state-changing verb no test ran from a
	// sandbox is a rule nobody checked.
	covered := map[string]bool{}
	for _, args := range mutationCases("a1b2c3d4") {
		covered[args[0]] = true
	}
	for name, cmd := range commands {
		if cmd.mutates && !covered[name] {
			t.Errorf("wp %s changes state but no sandbox scenario runs it", name)
		}
	}
	// wp stream list must stay readable from a sandbox; new and claim must not. The retired verb
	// "use" labels nothing, because it refuses before it writes.
	stream := commands["stream"]
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list"}, ""},
		{nil, ""},
		{[]string{"bogus"}, ""},
		{[]string{"new", "x"}, "stream new"},
		{[]string{"use", "x"}, ""},
	} {
		in := &invocation{cmd: stream, app: &app{}, args: tc.args}
		if got := stream.mutationLabel(in); got != tc.want {
			t.Errorf("wp stream %v labels the change %q, want %q", tc.args, got, tc.want)
		}
	}
	// wp fsck is the same shape of rule with the other flag: the audit reads the store, and --fix is
	// the invocation that deletes from it. A plain 'wp fsck' therefore stays typed in a sandbox.
	fsck := commands["fsck"]
	for _, tc := range []struct {
		args []string
		fix  bool
		want string
	}{
		{nil, false, ""},
		{[]string{"main"}, false, ""},
		{[]string{"main"}, true, "fsck --fix"},
		{nil, true, "fsck --fix"},
	} {
		in := &invocation{cmd: fsck, app: &app{}, args: tc.args, fs: fixFlagSet(t, tc.fix)}
		if got := fsck.mutationLabel(in); got != tc.want {
			t.Errorf("wp fsck %v --fix=%v labels the change %q, want %q", tc.args, tc.fix, got, tc.want)
		}
	}
	// An unmarked command never reaches the guard.
	if commands["status"].mutationLabel(&invocation{cmd: commands["status"], app: &app{}}) != "" {
		t.Error("wp status must not be treated as a write")
	}
}

func TestSandboxPathsAndRoots(t *testing.T) {
	for _, tc := range []struct {
		path    string
		inside  bool
		sandbox string
		journal string
	}{
		{path: "/home/dev/proj/.waypoint/worktrees/main/a1b2c3d4", inside: true, sandbox: "/home/dev/proj"},
		{path: "/home/dev/proj/.waypoint/worktrees/main/a1b2c3d4/deep/er", inside: true, sandbox: "/home/dev/proj"},
		{path: "/home/dev/proj/.waypoint/worktrees", inside: true, sandbox: "/home/dev/proj"},
		{path: "/home/dev/proj/.waypoint/streams/main.jsonl", inside: false},
		{path: "/home/dev/proj/.waypoint", inside: false},
		{path: "/home/dev/proj", inside: false},
		{path: "/home/dev/worktrees/main/a1b2", inside: false},
		{path: ".waypoint/worktrees/main/a1b2", inside: true},
		{path: "", inside: false},
	} {
		if got := insideWorktrees(tc.path); got != tc.inside {
			t.Errorf("insideWorktrees(%q) = %v, want %v", tc.path, got, tc.inside)
		}
		if got := sandboxRoot(tc.path); got != tc.sandbox {
			t.Errorf("sandboxRoot(%q) = %q, want %q", tc.path, got, tc.sandbox)
		}
	}

	// journalRoot moves a sandbox to the store it belongs to, and only when that store is there: a
	// path that merely looks like a sandbox keeps its own root, because wp does not invent a
	// repository to read.
	root := t.TempDir()
	sandbox := filepath.Join(root, dirName, "worktrees", "main", "a1b2c3d4")
	if err := os.MkdirAll(sandbox, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if got := journalRoot(sandbox); got != root {
		t.Errorf("journalRoot = %q, want the repository root %q", got, root)
	}
	lookalike := filepath.Join(t.TempDir(), dirName, "worktrees", "main", "a1b2c3d4")
	if got := journalRoot(lookalike); got != lookalike {
		t.Errorf("journalRoot of a directory with no store = %q, want it unchanged", got)
	}
	if got := journalRoot(root); got != root {
		t.Errorf("journalRoot of a repository root = %q, want it unchanged", got)
	}
}
