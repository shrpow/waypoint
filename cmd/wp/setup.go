package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
	"waypoint/internal/workspace"
)

// Sandbox preparation.
//
// A node sandbox is a clean git worktree, which is exactly the problem for a project whose tools
// do not live in git: node_modules, a .venv, a .env. Nothing of that is checked out, so the first
// 'wp verify' fails on a reason that has nothing to do with the node - jest cannot find its config
// path, uv raises KeyError on a variable the test reads. Before this file the only answer was to
// hand-craft a symlink or an 'sh -c "set -a; . ../.env"' inside the invariant of every node.
//
// The answer is a project file, .waypoint/config.json:
//
//	{"setup": "npm ci", "env_file": ".env", "setup_timeout": "120s"}
//
// 'wp start' runs the setup line once, in a sandbox it has just created; every process wp runs in
// a sandbox gets the pairs of the env file on top of the real environment. A missing file, or a
// field left empty, means no preparation at all and changes nothing about how wp behaves.

// configName is the project file holding the preparation of the sandboxes. Unlike the journal it
// is meant to be edited by hand and committed: it describes the repository, not a run.
const configName = "config.json"

// defaultSetupTimeout bounds one run of the setup hook when the config does not say. A hook that
// hangs would otherwise hold the sandbox - and the node - open with no way out but a Ctrl-C.
const (
	defaultSetupTimeout     = 120 * time.Second
	defaultSetupTimeoutText = "120s"
)

// setupTailLines is how much of a failing hook wp repeats to a human. The whole output is already
// on the terminal; the tail is what should not have to be scrolled back for.
const setupTailLines = 6

// streamConfig mirrors .waypoint/config.json. Every field is a string so an unset one stays
// distinguishable from a zero: an empty field means "no preparation", and the file as a whole is
// optional.
type streamConfig struct {
	Setup        string `json:"setup"`
	EnvFile      string `json:"env_file"`
	SetupTimeout string `json:"setup_timeout"`
}

// configPath is the file of the current store.
func (l layout) config() string { return filepath.Join(l.base(), configName) }

// timeout is the bound of the setup hook, and whether the configured value was usable.
func (c streamConfig) timeout() (time.Duration, bool) {
	raw := strings.TrimSpace(c.SetupTimeout)
	if raw == "" {
		return defaultSetupTimeout, true
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return defaultSetupTimeout, false
	}
	return d, true
}

// needsSetup reports whether the config asks for anything at all.
func (c streamConfig) needsSetup() bool { return strings.TrimSpace(c.Setup) != "" }

// envPath resolves the env file of the config: an absolute path is taken as given, a relative one
// belongs to the repository root and not to the sandbox - the sandbox is precisely where the file
// is missing, which is why the hook exists.
func (c streamConfig) envPath(root string) string {
	name := strings.TrimSpace(c.EnvFile)
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) || root == "" {
		return filepath.FromSlash(name)
	}
	return filepath.Join(root, filepath.FromSlash(name))
}

// loadConfig reads the preparation of this store for a command that only wants to obey it. A
// missing file is the normal case; a file that does not parse is reported once and treated as
// empty, because a typo in a config line must not cost an agent its sandbox.
func (a *app) loadConfig() streamConfig {
	cfg, _, err := readStreamConfig(a.layout().config())
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: %s is not readable as configuration (%v); wp treats it as empty\n",
			a.rel(a.layout().config()), err)
		return streamConfig{}
	}
	return cfg
}

// readStreamConfig is the strict reader used by the commands that write the file: they must know
// what is already in it before they change it.
func readStreamConfig(path string) (cfg streamConfig, found bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return streamConfig{}, false, nil
	}
	if err != nil {
		return streamConfig{}, true, errf(CodeIO, "cannot read %s: %v", filepath.ToSlash(path), err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return streamConfig{}, true, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return streamConfig{}, true, errf(CodeBadArgs, "%s is not valid JSON: %v", filepath.ToSlash(path), err).
			withHint(`it holds {"setup", "env_file", "setup_timeout"}, for example {"setup": "npm ci", "env_file": ".env"}`)
	}
	return cfg, true, nil
}

// marshalConfig renders the file the way a human would write it: three indented fields, and shell
// metacharacters left as they are, since this file is meant to be read and edited in a repository.
func marshalConfig(cfg streamConfig) ([]byte, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return nil, errf(CodeInternal, "cannot render the sandbox configuration: %v", err)
	}
	return []byte(strings.TrimRight(b.String(), "\n")), nil
}

// configChange names the fields writeStreamConfig touched.
func configChange(before, after streamConfig) []string {
	var out []string
	for _, f := range []struct {
		name          string
		before, after string
	}{
		{"setup", before.Setup, after.Setup},
		{"env_file", before.EnvFile, after.EnvFile},
		{"setup_timeout", before.SetupTimeout, after.SetupTimeout},
	} {
		if f.before != f.after {
			out = append(out, fmt.Sprintf("%s -> %q", f.name, f.after))
		}
	}
	return out
}

// writeStreamConfig applies the --setup and --env-file options of 'wp init' and 'wp stream new' to
// .waypoint/config.json, and says what it did. The file is never written when no option asked for
// it: a re-run of init on a repository that carries a config must leave that config alone and
// report it, not rewrite it from defaults.
func writeStreamConfig(l layout, in *invocation) (string, error) {
	path := l.config()
	given := in.Provided("setup") || in.Provided("env-file")
	before, found, err := readStreamConfig(path)
	if err != nil && given {
		// Refusing to guess is the only safe answer when the caller asked for a change: writing
		// would replace content wp cannot read.
		return "", err
	}
	if !given {
		// Nothing was asked for, so nothing is written - and what is already there is reported.
		switch {
		case !found:
			return "none", nil
		case err != nil:
			return "present, unreadable", nil
		default:
			return "present, unchanged", nil
		}
	}

	after := before
	if in.Provided("setup") {
		after.Setup = strings.TrimSpace(in.String("setup"))
	}
	if in.Provided("env-file") {
		after.EnvFile = strings.TrimSpace(in.String("env-file"))
	}
	if after.SetupTimeout == "" {
		// The bound is stated rather than implied, so a reader of the file sees all three fields.
		after.SetupTimeout = defaultSetupTimeoutText
	}

	changes := configChange(before, after)
	if len(changes) == 0 {
		return "unchanged", nil
	}
	raw, err := marshalConfig(after)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", errf(CodeIO, "cannot create %s: %v", dirName, err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		return "", errf(CodeIO, "cannot write %s: %v", filepath.Base(path), err)
	}
	if !found {
		return "written (" + strings.Join(changes, ", ") + ")", nil
	}
	return "updated (" + strings.Join(changes, ", ") + ")", nil
}

// configChanged reports whether writeStreamConfig touched the file, which is what decides whether
// 'wp init' may say "nothing changed".
func configChanged(state string) bool {
	return strings.HasPrefix(state, "written") || strings.HasPrefix(state, "updated")
}

// refusePreparation keeps an option from being parsed and then dropped on the floor: the
// preparation of sandboxes is written when a stream is created or the store initialised, and naming
// it anywhere else says nothing about what wp would do with it.
func refusePreparation(in *invocation, sub string) error {
	if !in.Provided("setup") && !in.Provided("env-file") {
		return nil
	}
	return errf(CodeBadArgs, "wp stream %s does not take --setup or --env-file", sub).
		withHint("write the preparation with 'wp init --setup <cmd> --env-file <path>' or 'wp stream new <feature> --setup <cmd>'")
}

// setupOutcome is the record of one preparation hook: whether it ran, what it cost, what it said.
// It is reported by 'wp start' in both modes and never changes the state of the node.
type setupOutcome struct {
	ran      bool
	skipped  bool
	reason   string
	code     int
	duration time.Duration
	log      string
	failed   bool
	timedOut bool
	command  string
}

// view is the JSON shape of the outcome: the five fields every reader of 'wp start --json' sees,
// whether or not a hook was configured.
func (o setupOutcome) view() map[string]any {
	return map[string]any{
		"ran":         o.ran,
		"skipped":     o.skipped,
		"exit_code":   o.code,
		"duration_ms": o.duration.Milliseconds(),
		"log":         o.log,
	}
}

// warning is the sentence added to the warnings list of the document, or "" when nothing happened.
func (o setupOutcome) warning(nodeHandle string) string {
	if !o.failed {
		return ""
	}
	return fmt.Sprintf("the setup hook of %s failed (%s) in its sandbox: the node is usable, "+
		"prepare the environment by hand and run the line again", nodeHandle, o.cause())
}

func (o setupOutcome) cause() string {
	if o.timedOut {
		return fmt.Sprintf("killed after %s", o.duration.Round(time.Second))
	}
	if o.code < 0 {
		return "it could not be started"
	}
	return fmt.Sprintf("exit %d", o.code)
}

// runSetup prepares a sandbox that wp has just created. The hook runs through the same executor as
// an invariant, so a setup that hangs is stopped the same way: the deadline passes and the whole
// process group is killed, not only the shell.
//
// It runs once per sandbox. Reusing a directory does not re-run it - the environment is either
// still there or the agent has changed it on purpose, and re-running 'npm ci' under a running node
// would throw away work.
func (a *app) runSetup(in *invocation, s *streamState, node *graph.Node, sandbox workspace.Sandbox, cfg streamConfig, env []string) setupOutcome {
	switch {
	case in.Bool("no-setup"):
		return setupOutcome{skipped: true, reason: "--no-setup"}
	case !cfg.needsSetup():
		return setupOutcome{skipped: true, reason: "no setup hook is configured"}
	case sandbox.Reused:
		return setupOutcome{skipped: true, reason: "the sandbox already existed"}
	}

	timeout, ok := cfg.timeout()
	if !ok {
		fmt.Fprintf(a.stderr, "warning: setup_timeout %q is not a duration; wp uses %s\n",
			cfg.SetupTimeout, defaultSetupTimeoutText)
	}
	inv := verifier.Invariant{
		Stream:   s.feature,
		Node:     node.ID,
		Branch:   node.Branch,
		Worktree: sandbox.Path,
		Command:  cfg.Setup,
		Timeout:  timeout,
		ExtraEnv: env,
	}
	if !a.json {
		inv.Mirror = a.stderr // the hook belongs to the terminal, not to the directory on stdout
	}
	res, err := verifier.New(verifier.Shell{}).Run(inv)
	if err != nil {
		return setupOutcome{ran: true, failed: true, code: -1, log: err.Error(), command: cfg.Setup}
	}
	out := setupOutcome{
		ran:      true,
		failed:   res.Failed(),
		code:     res.ExitCode,
		duration: res.Duration,
		log:      ledger.CapLog(res.Log()),
		timedOut: res.Class == verifier.TimedOut,
		command:  cfg.Setup,
	}
	return out
}

// reportSetupText says what the hook did where a human reads it. Everything the hook printed
// already went to stderr while it ran; this is the summary, and on a failure the tail plus the
// command that retries it. An unconfigured store stays completely silent.
func (a *app) reportSetupText(o setupOutcome, nodeHandle, rel string, cfg streamConfig) {
	switch {
	case o.ran && !o.failed:
		fmt.Fprintf(a.stderr, "setup: %s in %s (%s)\n", cfg.Setup, rel, o.duration.Round(time.Millisecond))
	case o.ran:
		fmt.Fprintf(a.stderr, "warning: the setup hook of %s failed (%s) in %s\n", nodeHandle, o.cause(), rel)
		if tail := resTail(o.log); tail != "" {
			fmt.Fprint(a.stderr, "output tail:\n"+indent(tail))
		}
		fmt.Fprintf(a.stderr, "retry: cd %s && sh -c '%s'\n", rel, o.command)
	case o.skipped && o.reason == "the sandbox already existed":
		fmt.Fprintf(a.stderr, "setup: skipped (%s); run it by hand in %s if the environment changed\n", o.reason, rel)
	case o.skipped && o.reason != "no setup hook is configured":
		fmt.Fprintf(a.stderr, "setup: skipped (%s)\n", o.reason)
	}
}

// resTail pulls the last lines back out of a captured log, for the human report.
func resTail(log string) string {
	return (verifier.Result{Output: log}).Tail(setupTailLines)
}

// setupError is the failure 'wp start' returns after it reported the outcome: the sandbox is kept,
// the node stays RUNNING, and the exit code says a human should look.
func (a *app) setupError(o setupOutcome, nodeHandle, rel, status string) error {
	if !o.failed {
		return nil
	}
	return errf(CodeSetup, "the setup hook of %s failed (%s), the sandbox is kept", nodeHandle, o.cause()).
		withHint("fix the environment in %s and run the line again, or continue with 'wp start --no-setup %s'", rel, nodeHandle).
		withNote("status %s, sandbox %s, the node is usable", status, rel)
}

// envKeyPattern matches what a shell would accept as a variable name; anything else in the file is
// a comment on a broken line, not a variable.
var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// readEnvFile turns a dotenv file into KEY=value pairs. Blank lines, comments and lines that are
// not assignments are skipped, an 'export ' prefix is allowed, and a quoted value keeps its
// contents.
func readEnvFile(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var order []string
	values := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := cutWordPrefix(line, "export"); ok {
			line = rest
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		if !envKeyPattern.MatchString(key) {
			continue
		}
		if _, seen := values[key]; !seen {
			order = append(order, key)
		}
		values[key] = envValue(strings.TrimSpace(value))
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, key+"="+values[key])
	}
	return out, nil
}

// envValue unwraps a dotenv value: quotes are removed and, for a double-quoted value, the usual
// escapes are read back. An unquoted value ends at a comment.
func envValue(raw string) string {
	if len(raw) >= 2 {
		quote := raw[0]
		if (quote == '"' || quote == '\'') && raw[len(raw)-1] == quote {
			body := raw[1 : len(raw)-1]
			if quote == '\'' {
				return body
			}
			if unquoted, err := strconv.Unquote(`"` + body + `"`); err == nil {
				return unquoted
			}
			return body
		}
	}
	if idx := strings.Index(raw, " #"); idx >= 0 {
		return strings.TrimSpace(raw[:idx])
	}
	return raw
}

// cutWordPrefix removes a leading keyword such as "export", requiring a real separator so that
// "exported=1" stays a variable named exported.
func cutWordPrefix(line, word string) (string, bool) {
	if !strings.HasPrefix(line, word) {
		return line, false
	}
	rest := line[len(word):]
	if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return line, false
	}
	return strings.TrimSpace(rest), true
}

// sandboxEnv is what wp adds to the environment of every process it runs in a sandbox: the pairs of
// the configured env file that the real environment does not already define. The real environment
// always wins, and it is never replaced - the overlay is appended to it by the executor.
//
// A missing file is a warning, not an error: an env file is often gitignored and a machine may
// legitimately not have one.
func (a *app) sandboxEnv(cfg streamConfig) []string {
	root := a.root
	if root == "" {
		root = a.cwd
	}
	path := cfg.envPath(root)
	if path == "" {
		return nil
	}
	pairs, err := readEnvFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fmt.Fprintf(a.stderr,
			"warning: env_file %s is missing; the sandbox runs with your own environment\n", a.rel(path))
		return nil
	case err != nil:
		fmt.Fprintf(a.stderr, "warning: env_file %s could not be read: %v\n", a.rel(path), err)
		return nil
	}
	out := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		key, _, _ := strings.Cut(pair, "=")
		if _, set := os.LookupEnv(key); set {
			continue // the environment the caller exported wins over the file
		}
		out = append(out, pair)
	}
	return out
}

// invariantEnv is the overlay for a node invariant: the env file of the store, if it has one.
func (a *app) invariantEnv() []string { return a.sandboxEnv(a.loadConfig()) }
