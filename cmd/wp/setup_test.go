package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Sandbox preparation. A node sandbox is a clean git worktree, so everything a project keeps out of
// git - node_modules, a .venv, a .env - is missing there, and the first 'wp verify' fails for a
// reason that has nothing to do with the node. These scenarios pin the answer: .waypoint/config.json
// says how to prepare a sandbox, 'wp start' runs the hook once per sandbox, and the env file reaches
// every process wp runs inside it.

// setupConfig writes the preparation file of the store by hand, which is legal: unlike the journal
// it is a project file a human edits.
func setupConfig(t *testing.T, c *harness, setup, envFile, timeout string) {
	t.Helper()
	raw, err := json.Marshal(streamConfig{Setup: setup, EnvFile: envFile, SetupTimeout: timeout})
	if err != nil {
		t.Fatalf("render the config: %v", err)
	}
	write(t, c.dir, filepath.Join(dirName, "config.json"), string(raw))
}

// setupView reads the setup object out of a wp start document.
func setupView(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	view, ok := doc["setup"].(map[string]any)
	if !ok {
		t.Fatalf("the start document carries no setup object: %v", doc)
	}
	for _, key := range []string{"ran", "skipped", "exit_code", "duration_ms", "log"} {
		if _, ok := view[key]; !ok {
			t.Errorf("setup.%s is missing: %v", key, view)
		}
	}
	return view
}

// fileText is the content of a file the hook wrote, or "" when it never got that far.
func fileText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestScenarioSetupHookRunsOnceOnStart(t *testing.T) {
	c := newInProcHarness(t)
	counter := filepath.Join(c.dir, "hooks.txt")
	hook := "printf x >> " + counter + "; echo dependencies installed"

	out := c.ok("init", "--setup", hook, "--env-file", ".env")
	if !strings.Contains(out, "config.json written") {
		t.Fatalf("init must report the config it wrote:\n%s", out)
	}
	node := addNode(t, c, "install the tools the checkout does not carry", "test -f a.go")

	// stdout stays the directory alone, because a caller writes cd "$(wp start id)".
	code, stdout, stderr := c.run("start", node)
	if code != exitOK {
		t.Fatalf("a passing hook must not fail the start: %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	path := strings.TrimSpace(stdout)
	if path == "" || strings.Contains(strings.TrimSuffix(stdout, "\n"), "\n") {
		t.Fatalf("wp start must print only the sandbox directory, got %q", stdout)
	}
	if !strings.Contains(stderr, "dependencies installed") {
		t.Errorf("everything the hook printed must reach stderr:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(path, "a.go")); err != nil {
		t.Errorf("the sandbox was not prepared in place: %v", err)
	}
	if got := fileText(t, counter); got != "x" {
		t.Errorf("the hook ran %d time(s) on the first start, want once", len(got))
	}

	// Reusing the sandbox does not re-run it: the environment is either still there or the agent
	// changed it on purpose, and a second 'npm ci' would throw that away.
	doc := c.json("start", node, "--json")
	view := setupView(t, doc)
	if view["ran"] != false || view["skipped"] != true {
		t.Errorf("a reused sandbox must skip the hook: %v", view)
	}
	if got := fileText(t, counter); got != "x" {
		t.Errorf("reusing a sandbox re-ran the hook: %q", got)
	}

	// A second node is a second sandbox, so the hook runs once for it too.
	other := addNode(t, c, "wire the tools", "test -f a.go")
	doc = c.json("start", other, "--json")
	view = setupView(t, doc)
	if view["ran"] != true || view["skipped"] != false {
		t.Errorf("a fresh sandbox must run the hook: %v", view)
	}
	if code, ok := view["exit_code"].(float64); !ok || code != 0 {
		t.Errorf("exit_code = %v, want 0 for a passing hook", view["exit_code"])
	}
	if _, ok := view["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms = %v, want a number", view["duration_ms"])
	}
	if !strings.Contains(view["log"].(string), "dependencies installed") {
		t.Errorf("the hook output belongs in the document, got %q", view["log"])
	}
	if got := fileText(t, counter); got != "xx" {
		t.Errorf("the hook ran %q over two sandboxes, want one run each", got)
	}
	for _, handle := range []string{node, other} {
		if status := nodeFor(t, c, handle)["status"]; status != "RUNNING" {
			t.Errorf("node %s is %v after a prepared start, want RUNNING", handle, status)
		}
	}
}

func TestScenarioSetupShellsOutWithTimeout(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	// A background child that keeps writing proves two things at once: the line ran through a shell,
	// and the kill reached the process group rather than only the shell.
	hook := "i=0; while [ $i -lt 60 ]; do printf x >> pulse.txt; sleep 0.2; i=$((i+1)); done & sleep 120"
	setupConfig(t, c, hook, "", "1s")
	node := addNode(t, c, "a hook that never returns", "true")

	started := time.Now()
	code, stdout, stderr := c.run("start", node, "--json")
	spent := time.Since(started)
	if code != exitUser {
		t.Fatalf("a failed setup hook must exit %d, got %d\nstdout:\n%s\nstderr:\n%s", exitUser, code, stdout, stderr)
	}
	if spent > 20*time.Second {
		t.Fatalf("the timeout did not stop the hook: it took %s", spent)
	}
	doc := decode(t, stdout)
	view := setupView(t, doc)
	if view["ran"] != true {
		t.Fatalf("the hook did not run: %v", view)
	}
	if ms := view["duration_ms"].(float64); ms < 500 || ms > 10000 {
		t.Errorf("duration_ms = %v, want the 1s bound to have stopped the run", ms)
	}
	if !strings.Contains(view["log"].(string), "sleep 120") {
		t.Errorf("a silent hook must still say what ran: %q", view["log"])
	}
	if !strings.Contains(stderr, string(CodeSetup)) {
		t.Errorf("the failure object must carry the setup code:\n%s", stderr)
	}

	// The sandbox survives, and so does the node's claim on it: the agent can fix the environment.
	path := doc["sandbox"].(map[string]any)["path"].(string)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("a failing setup must not lose the sandbox: %v", err)
	}
	if status := nodeFor(t, c, node)["status"]; status != "RUNNING" {
		t.Errorf("node = %v, want RUNNING: the node stays usable", status)
	}
	if len(doc["warnings"].([]any)) == 0 ||
		!strings.Contains(doc["warnings"].([]any)[len(doc["warnings"].([]any))-1].(string), "setup hook") {
		t.Errorf("the warnings list must name the failed hook: %v", doc["warnings"])
	}

	// Nothing may keep running after the deadline: the pulse of the background loop must stop.
	pulse := filepath.Join(path, "pulse.txt")
	before := fileText(t, pulse)
	if before == "" {
		t.Fatal("the hook never reached its background loop, the scenario proved nothing")
	}
	time.Sleep(700 * time.Millisecond)
	if after := fileText(t, pulse); after != before {
		t.Errorf("the setup hook's process group survived the timeout: the pulse grew from %d to %d bytes",
			len(before), len(after))
	}

	// In text mode the same failure says how to retry it, and still prints the directory.
	other := addNode(t, c, "the same hook again", "true")
	code, stdout, stderr = c.run("start", other)
	if code != exitUser {
		t.Fatalf("exit = %d, want %d\n%s", code, exitUser, stderr)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Errorf("the sandbox directory must still reach stdout:\n%s", stderr)
	}
	for _, want := range []string{"warning: the setup hook", "retry: cd", "sleep 120", "output tail"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the report is missing %q:\n%s", want, stderr)
		}
	}
	if _, err := os.Stat(strings.TrimSpace(stdout)); err != nil {
		t.Errorf("the sandbox of %s is gone: %v", other, err)
	}
}

func TestScenarioNoSetupFlagSkipsHook(t *testing.T) {
	c := newInProcHarness(t)
	counter := filepath.Join(c.dir, "hooks.txt")
	c.ok("init", "--setup", "printf x >> "+counter)
	node := addNode(t, c, "work without the hook", "true")

	doc := c.json("start", node, "--no-setup", "--json")
	view := setupView(t, doc)
	if view["ran"] != false || view["skipped"] != true {
		t.Errorf("--no-setup must skip the hook: %v", view)
	}
	if got := fileText(t, counter); got != "" {
		t.Errorf("--no-setup still ran the hook: %q", got)
	}
	if doc["sandbox"].(map[string]any)["created"] != true {
		t.Errorf("the sandbox must still be created: %v", doc["sandbox"])
	}
	if status := nodeFor(t, c, node)["status"]; status != "RUNNING" {
		t.Errorf("node = %v, want RUNNING", status)
	}

	// Text mode says so instead of being silently different.
	other := addNode(t, c, "the same, in prose", "true")
	code, stdout, stderr := c.run("start", other, "--no-setup")
	if code != exitOK {
		t.Fatalf("--no-setup must not fail the start: %d\n%s", code, stderr)
	}
	if strings.TrimSpace(stdout) == "" {
		t.Error("the directory must still be printed")
	}
	if !strings.Contains(stderr, "setup: skipped (--no-setup)") {
		t.Errorf("skipping must be said out loud:\n%s", stderr)
	}
	if got := fileText(t, counter); got != "" {
		t.Errorf("the hook ran despite --no-setup: %q", got)
	}

	// The node is worked on normally afterwards: the hook is a preparation, not a gate.
	if doc := verifyJSON(t, c, other); doc["passed"] != true {
		t.Errorf("verify after --no-setup: %v", doc)
	}
}

func TestScenarioEnvFileReachesTheInvariant(t *testing.T) {
	c := newInProcHarness(t)
	key := "WP_SETUP_DEMO_URL"
	write(t, c.dir, ".env", "# the project's own environment\n"+key+"=from-file\nexport "+key+"_TOKEN=\"a b c\"\nnot an assignment\n")
	setupConfig(t, c, "", ".env", "")
	node := addNode(t, c, "read the config from the environment",
		"test \"$"+key+"\" = from-file && test \"$"+key+"_TOKEN\" = \"a b c\" && test -n \"$PATH\"")

	c.ok("start", node)
	if doc := verifyJSON(t, c, node); doc["passed"] != true {
		t.Fatalf("the env file must reach the invariant: %v", doc["check"])
	}

	// The real environment wins over the file, and a hook sees the same overlay.
	hook := "printf '%s' \"$" + key + "\" > from-hook.txt"
	setupConfig(t, c, hook, ".env", "")
	hooked := addNode(t, c, "prepare with the environment at hand", "test -f from-hook.txt")
	c.ok("start", hooked)
	got := fileText(t, filepath.Join(strings.TrimSpace(c.ok("start", hooked)), "from-hook.txt"))
	if got != "from-file" {
		t.Errorf("the hook saw %q, want the value from the env file", got)
	}

	t.Setenv(key, "from-env")
	wins := addNode(t, c, "keep the exported value", "test \"$"+key+"\" = from-env")
	c.ok("start", wins)
	if doc := verifyJSON(t, c, wins); doc["passed"] != true {
		t.Errorf("a variable the caller exported must beat the file: %v", doc["check"])
	}

	// A missing env file is a warning, never an error.
	setupConfig(t, c, "", "absent.env", "")
	loose := addNode(t, c, "check without an env file", "true")
	code, _, stderr := c.run("start", loose)
	if code != exitOK {
		t.Fatalf("a missing env file must not fail the start: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "warning: env_file") || !strings.Contains(stderr, "absent.env") {
		t.Errorf("a missing env file must be reported:\n%s", stderr)
	}
	if doc := verifyJSON(t, c, loose); doc["passed"] != true {
		t.Errorf("a missing env file must not fail the invariant: %v", doc)
	}
}

func TestScenarioStartWithoutSetupIsUnchanged(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wp init without --setup must create no configuration file: %v", err)
	}

	node := addNode(t, c, "parse the header", "true")
	code, stdout, stderr := c.run("start", node)
	if code != exitOK {
		t.Fatalf("start exited %d\n%s\n%s", code, stdout, stderr)
	}
	path := strings.TrimSpace(stdout)
	if path == "" || strings.Contains(strings.TrimSuffix(stdout, "\n"), "\n") {
		t.Errorf("stdout must stay the directory alone: %q", stdout)
	}
	for _, unwanted := range []string{"setup", "env_file", "hook"} {
		if strings.Contains(stderr, unwanted) {
			t.Errorf("an unconfigured store must stay silent about %q:\n%s", unwanted, stderr)
		}
	}

	// The journal still records one start and no more, and reusing the sandbox changes nothing.
	before := c.journalLineCount("main")
	doc := c.json("start", node, "--json")
	view := setupView(t, doc)
	if view["ran"] != false || view["skipped"] != true {
		t.Errorf("with no hook configured the run must be reported as skipped: %v", view)
	}
	if ms, ok := view["duration_ms"].(float64); !ok || ms != 0 {
		t.Errorf("duration_ms = %v, want 0 for a run that did not happen", view["duration_ms"])
	}
	if view["log"] != "" {
		t.Errorf("log = %v, want nothing printed", view["log"])
	}
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("the journal grew from %d to %d lines: preparation must not add state", before, after)
	}
	if strings.TrimSpace(c.ok("start", node)) != path {
		t.Error("the second start must hand back the same directory")
	}
	if !strings.Contains(c.ok("status"), "RUNNING") {
		t.Error("the node is not running")
	}
}

// TestScenarioInitRecordsTheSandboxConfig pins the writing side: the two new options of 'wp init',
// the three fields of the file, and the report that keeps a re-run from clobbering silently.
func TestScenarioInitRecordsTheSandboxConfig(t *testing.T) {
	c := newInProcHarness(t)
	out := c.ok("init", "--setup", "npm ci && ln -s ../../shared node_modules", "--env-file", ".env")
	if !strings.Contains(out, "config.json written") {
		t.Fatalf("init must say it wrote the config:\n%s", out)
	}
	path := filepath.Join(c.dir, dirName, "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the config: %v", err)
	}
	var cfg streamConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("the config must be valid JSON: %v\n%s", err, raw)
	}
	if cfg.Setup != "npm ci && ln -s ../../shared node_modules" || cfg.EnvFile != ".env" {
		t.Errorf("config = %+v, want both fields as given", cfg)
	}
	if cfg.SetupTimeout != "120s" {
		t.Errorf("setup_timeout = %q, want the stated default 120s", cfg.SetupTimeout)
	}
	if strings.Contains(string(raw), `\u003e`) {
		t.Errorf("a config a human edits must not escape shell metacharacters:\n%s", raw)
	}

	// A second init asks for nothing and changes nothing, and says so.
	quiet := c.ok("init")
	if !strings.Contains(quiet, "Already initialized") || !strings.Contains(quiet, "Nothing changed") {
		t.Errorf("re-running init must report no work:\n%s", quiet)
	}
	if again, _ := os.ReadFile(path); string(again) != string(raw) {
		t.Error("wp init without the options rewrote the config")
	}

	// One field at a time, with the other kept: a partial request is not a reset.
	half := c.ok("init", "--setup", "pnpm install")
	if !strings.Contains(half, `updated (setup -> "pnpm install")`) {
		t.Errorf("init must report the field it replaced:\n%s", half)
	}
	doc := c.json("init", "--env-file", "env/local", "--json")
	if state, _ := doc["config"].(string); !strings.HasPrefix(state, "updated") {
		t.Errorf("init --json config = %v, want an update", doc["config"])
	}
	if err := json.Unmarshal(mustRead(t, path), &cfg); err != nil {
		t.Fatalf("read the config back: %v", err)
	}
	if cfg.Setup != "pnpm install" || cfg.EnvFile != "env/local" {
		t.Errorf("config = %+v, want both the new env_file and the setup kept", cfg)
	}

	// 'wp stream new' may carry the same options, and reports them the same way.
	stream := c.json("stream", "new", "next-feature", "--setup", "make generate", "--json")
	if state, _ := stream["config"].(string); !strings.HasPrefix(state, "updated") {
		t.Errorf("stream new --json config = %v, want an update", stream["config"])
	}

	// An option a subcommand would only ignore is refused instead.
	if code, _, stderr := c.run("stream", "list", "--setup", "npm ci"); code != exitUser ||
		!strings.Contains(stderr, "does not take") {
		t.Errorf("a preparation option on 'stream list' must be refused: %d\n%s", code, stderr)
	}

	// A file the tool cannot read is refused rather than replaced quietly.
	write(t, c.dir, filepath.Join(dirName, "config.json"), "{not json")
	if code, _, stderr := c.run("init", "--setup", "npm ci"); code != exitUser ||
		!strings.Contains(stderr, "not valid JSON") {
		t.Errorf("a corrupt config must stop a write, not be overwritten:\n%s", stderr)
	}
	// Reading it stays a warning: a typo in the file must not cost an agent its sandbox.
	sandboxed := addNode(t, c, "start over a broken config", "true")
	code, stdout, stderr := c.run("start", sandboxed, "--json")
	if code != exitOK {
		t.Fatalf("a corrupt config must not fail the start: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "warning") || !strings.Contains(stderr, "not valid JSON") {
		t.Errorf("a corrupt config must be reported as a warning:\n%s", stderr)
	}
	if view := setupView(t, decode(t, stdout)); view["skipped"] != true {
		t.Errorf("an unreadable config means no preparation: %v", view)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

// TestStreamConfigTimeout pins the reading of the bound: an empty field means the default, and a
// value that is not a duration means the default plus a warning, never an unbounded run.
func TestStreamConfigTimeout(t *testing.T) {
	cases := []struct {
		raw    string
		want   time.Duration
		usable bool
	}{
		{"", defaultSetupTimeout, true},
		{"45s", 45 * time.Second, true},
		{"2m", 2 * time.Minute, true},
		{"nope", defaultSetupTimeout, false},
		{"0s", defaultSetupTimeout, false},
		{"-5s", defaultSetupTimeout, false},
	}
	for _, tc := range cases {
		got, ok := streamConfig{SetupTimeout: tc.raw}.timeout()
		if got != tc.want || ok != tc.usable {
			t.Errorf("setup_timeout %q = %v, usable %v; want %v, usable %v", tc.raw, got, ok, tc.want, tc.usable)
		}
	}
}

// TestReadEnvFilePairs states what a dotenv line means to wp: assignments, an export prefix,
// comments and quotes - and nothing else.
func TestReadEnvFilePairs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "PLAIN=one\n" +
		"export EXPORTED=two\n" +
		"  # comment\n" +
		"\n" +
		"QUOTED=\"three words\"\n" +
		"SINGLE='four'\n" +
		"ESCAPED=\"a\\nb\"\n" +
		"TRAILING=five # and a comment\n" +
		"CRLF=six\r\n" +
		"twice=first\ntwice=second\n" +
		"not an assignment\n" +
		"9BAD=nope\n" +
		"exported=still-a-name\n" +
		"EMPTY=\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	pairs, err := readEnvFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := map[string]string{}
	for _, pair := range pairs {
		key, value, _ := strings.Cut(pair, "=")
		got[key] = value
	}
	want := map[string]string{
		"PLAIN": "one", "EXPORTED": "two", "QUOTED": "three words", "SINGLE": "four",
		"ESCAPED": "a\nb", "TRAILING": "five", "CRLF": "six", "twice": "second",
		"exported": "still-a-name", "EMPTY": "",
	}
	if len(got) != len(want) {
		t.Errorf("pairs = %v, want %d entries", got, len(want))
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
	if _, bad := got["9BAD"]; bad {
		t.Error("an invalid name must not become a variable")
	}
	if _, bad := got["not an assignment"]; bad {
		t.Error("a line without an equals sign is not an assignment")
	}
	if strings.Contains(pairs[0], "\r") {
		t.Errorf("a carriage return leaked into %q", pairs[0])
	}
	if _, err := readEnvFile(filepath.Join(dir, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing env file must report ErrNotExist, got %v", err)
	}
}

// TestSandboxEnvKeepsTheRealEnvironment is the precedence rule at the unit level: the file fills
// what the caller did not set, and never overrides it.
func TestSandboxEnvKeepsTheRealEnvironment(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "WP_KEEP=from-file\nWP_WINS=from-file\n")
	t.Setenv("WP_WINS", "from-env")
	a := &app{stdout: io.Discard, stderr: io.Discard, root: dir}
	pairs := a.sandboxEnv(streamConfig{EnvFile: ".env"})

	have := map[string]string{}
	for _, pair := range pairs {
		key, value, _ := strings.Cut(pair, "=")
		have[key] = value
	}
	if have["WP_KEEP"] != "from-file" {
		t.Errorf("overlay = %v, want the file's value for a variable nobody exported", pairs)
	}
	if _, set := have["WP_WINS"]; set {
		t.Errorf("the file must not override the exported environment: %v", pairs)
	}
	if a.sandboxEnv(streamConfig{}) != nil {
		t.Error("an empty env_file means no overlay at all")
	}
	if got := a.sandboxEnv(streamConfig{EnvFile: "elsewhere.env"}); got != nil {
		t.Errorf("a missing file must add nothing: %v", got)
	}
}

// TestStreamConfigEnvPath states where the file lives: with the repository, not in the sandbox.
func TestStreamConfigEnvPath(t *testing.T) {
	if got := (streamConfig{}).envPath("/repo"); got != "" {
		t.Errorf("an empty field resolves to %q, want nothing to read", got)
	}
	if got := (streamConfig{EnvFile: ".env"}).envPath("/repo"); got != filepath.Join("/repo", ".env") {
		t.Errorf("a relative field = %q, want it under the repository root", got)
	}
	if got := (streamConfig{EnvFile: "/tmp/secrets.env"}).envPath("/repo"); got != "/tmp/secrets.env" {
		t.Errorf("an absolute field = %q, want it taken as given", got)
	}
	if got := (streamConfig{EnvFile: "cfg/prod.env"}).envPath("/repo"); got != filepath.Join("/repo", "cfg", "prod.env") {
		t.Errorf("a nested field = %q, want it under the repository root", got)
	}
}

// TestScenarioSandboxSetupIsNotASecondGate keeps the boundary honest: a hook that cannot even start
// is still a warning about the environment, and an invariant stays the only thing that verifies a
// node.
func TestScenarioSandboxSetupIsNotASecondGate(t *testing.T) {
	c := newInProcHarness(t)
	c.ok("init")
	setupConfig(t, c, "exit 7", "", "")
	node := addNode(t, c, "a hook that gives up", "true")

	code, stdout, stderr := c.run("start", node, "--json")
	if code != exitUser {
		t.Fatalf("a failing hook exits %d, want %d\n%s", code, exitUser, stderr)
	}
	doc := decode(t, stdout)
	view := setupView(t, doc)
	if view["ran"] != true || view["exit_code"].(float64) != 7 {
		t.Errorf("the hook's own exit code must be reported: %v", view)
	}
	// The node is not BLOCKED, not HEALING, and not failed: it is running, with no attempt spent.
	if view2 := doc["node"].(map[string]any); view2["status"] != "RUNNING" || view2["attempts"] != float64(0) {
		t.Errorf("node = %v/%v, want RUNNING with no attempt spent", view2["status"], view2["attempts"])
	}
	// The invariant is still the gate: it passes, and the node verifies.
	if doc := verifyJSON(t, c, node); doc["passed"] != true || doc["status"] != "VERIFIED" {
		t.Errorf("a prepared node must still verify on its invariant: %v", doc)
	}
}
