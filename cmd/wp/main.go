// Command wp (Waypoint) is a local, deterministic orchestrator of code changes:
// a task is decomposed into atomic nodes of a dependency DAG, every node owns an
// executable invariant, and each node runs in its own git worktree. State lives
// in an append-only JSONL journal per feature stream under .waypoint/.
//
// wp never commits to the developer branch and never runs an LLM: any agent or
// human drives the graph through the CLI described in .waypoint/AGENTS.md.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// version of the CLI.
const version = "0.6.0"

// Every journal record says which build wrote it. The ledger cannot read its own CLI's version, so
// the CLI hands it down once, here, where the binary's identity is defined.
func init() { ledger.BuildVersion = version }

// Process exit codes (PLAN.md section 5).
const (
	exitOK       = 0
	exitUser     = 1
	exitCheck    = 2
	exitInternal = 3
)

// app is the per-invocation context shared by all command scenarios.
type app struct {
	stdout io.Writer
	stderr io.Writer
	cwd    string

	// stdin is what '--intent-file -' reads the intent from. It is os.Stdin in the binary; a
	// caller that drives run() in-process gets an empty pipe rather than the terminal, because a
	// command that blocks on a keyboard nobody is holding is not a tool, it is a trap.
	stdin io.Reader

	// json and stream are bound by the FlagSet of the command being run.
	json   bool
	stream string

	// how the active stream was chosen ("flag", "selected", "branch") and anything worth saying
	// about that choice, filled by resolveStream.
	streamSource string
	streamNote   string

	// repo state, filled by the repo call.
	ws   *workspace.Workspace
	root string
}

func main() {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, cwd))
}

func run(argv []string, stdout, stderr io.Writer, cwd string) int {
	a := &app{stdout: stdout, stderr: stderr, cwd: cwd, stdin: os.Stdin}

	positional, options, err := splitArgs(argv)
	if err != nil {
		a.parseGlobals(options)
		a.fail(errf(CodeBadArgs, "%v", err))
		return exitUser
	}

	if len(positional) == 0 {
		fs := a.newFlagSet("wp", true)
		if perr := fs.Parse(options); perr != nil {
			return exitUser
		}
		if lookupBool(fs, "version") {
			// Same report as "wp version", in the same shapes: a caller that asked for JSON must
			// not get a line of prose.
			a.printVersion(lookupBool(fs, "json"))
			return exitOK
		}
		a.usage(stdout)
		if !lookupBool(fs, "help") && len(options) > 0 {
			a.fail(errf(CodeBadArgs, "no command given"))
			return exitUser
		}
		return exitOK
	}

	name, rest := positional[0], positional[1:]
	if name == "help" {
		if len(rest) > 0 {
			if c, ok := commands[rest[0]]; ok {
				c.usage(a, stdout)
				return exitOK
			}
			a.fail(errf(CodeUnknownCmd, "unknown command %q", rest[0]))
			return exitUser
		}
		a.usage(stdout)
		return exitOK
	}

	cmd, ok := commands[name]
	if !ok {
		a.parseGlobals(options)
		a.fail(errf(CodeUnknownCmd, "unknown command %q", name).
			withHint("run 'wp help' for the list of commands"))
		return exitUser
	}
	return cmd.invoke(a, options, rest)
}

// parseGlobals binds --json and --stream without a command context, so error
// rendering knows whether JSON was requested.
func (a *app) parseGlobals(options []string) {
	fs := a.newFlagSet("wp", false)
	_ = fs.Parse(options)
}

// invocation carries parsed arguments into a command scenario.
type invocation struct {
	cmd  *command
	fs   *flag.FlagSet
	args []string
	app  *app
}

// Bool reports whether a boolean option was given.
func (in *invocation) Bool(name string) bool { return lookupBool(in.fs, name) }

// String returns a value option or "".
func (in *invocation) String(name string) string {
	if f := in.fs.Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

// Strings returns a repeated option such as --after.
func (in *invocation) Strings(name string) []string {
	f := in.fs.Lookup(name)
	if f == nil {
		return nil
	}
	if sv, ok := f.Value.(*stringsValue); ok {
		return sv.values
	}
	if v := f.Value.String(); v != "" {
		return []string{v}
	}
	return nil
}

// Provided reports whether an option was actually given, as opposed to left at its default. The
// flag package cannot tell "" from absent, and --as "" must not quietly create an anonymous node.
func (in *invocation) Provided(name string) bool {
	found := false
	in.fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// Duration returns a duration option, def when absent, empty or not positive.
func (in *invocation) Duration(name string, def time.Duration) time.Duration {
	raw := in.String(name)
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// Int returns a numeric option, def when absent or empty. A limit that cannot be parsed is a user
// error: guessing a bound the caller did not type is worse than refusing to run.
func (in *invocation) Int(name string, def int) (int, error) {
	raw := strings.TrimSpace(in.String(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errf(CodeBadArgs, "--%s wants a number, got %q", name, raw)
	}
	if n < 0 {
		return 0, errf(CodeBadArgs, "--%s cannot be negative", name).
			withHint("pass 0 to turn that limit off")
	}
	return n, nil
}

// command is one CLI verb.
type command struct {
	name    string
	group   string
	summary string
	args    string
	bools   []string
	values  []string

	needsRepo bool
	// mutates is true when the command can change state: the journal, a sandbox, a branch, the
	// index. Such a command refuses to run from a node sandbox (see sandbox.go), because the state
	// it writes belongs to the repository root and a sandbox is disposable work wp deletes at merge.
	mutates bool
	// mutation names the state change for an argument-dependent command (wp stream new|use) and
	// returns "" when this particular run only reads. nil means every run of the command writes.
	mutation func(in *invocation) string
	// experimental marks a verb that exists, works and is documented in --help, but is NOT part of
	// the agent contract: nothing an agent is told to do depends on it, and its shape may still
	// change. The contract stays one screen long by leaving these out, not by deleting them.
	experimental bool
	run          func(a *app, in *invocation) error
}

// mutationLabel is what the sandbox refusal calls the command, or "" when this invocation of it
// changes nothing and the rule does not apply.
func (c *command) mutationLabel(in *invocation) string {
	if !c.mutates {
		return ""
	}
	if c.mutation == nil {
		return c.name
	}
	return c.mutation(in)
}

// stringsValue collects repeated options such as --after.
type stringsValue struct {
	values []string
}

func (s *stringsValue) String() string { return strings.Join(s.values, ",") }

func (s *stringsValue) Set(v string) error {
	s.values = append(s.values, v)
	return nil
}

// bindOptions declares the command's own options on a flag set. The registry lists are the one
// place an option exists, so every flag set a command runs with — the dispatch one here and the
// sub-run one 'wp replay --all' builds — is bound from the same lists, and a new option cannot
// exist in one and be missing in the other.
func (c *command) bindOptions(fs *flag.FlagSet) {
	for _, name := range c.bools {
		fs.Bool(name, false, "")
	}
	for _, name := range c.values {
		if repeatedFlags[name] {
			fs.Var(&stringsValue{}, name, "")
			continue
		}
		fs.String(name, "", "")
	}
}

// invoke parses options that may appear on either side of the command name
// (splitArgs already merged them) and runs the command scenario.
func (c *command) invoke(a *app, options, positional []string) int {
	fs := a.newFlagSet(c.name, false)
	c.bindOptions(fs)
	fs.Usage = func() { c.usage(a, a.stderr) }

	if err := fs.Parse(options); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.usage(a, a.stdout)
			return exitOK
		}
		// The wrong flag is a question with an answer: the registry names the options this
		// command takes, so a typo is one readable line away from the right command.
		a.fail(errf(CodeBadArgs, "wp %s: %v", c.name, err).
			withHint("%s", unknownFlagHint(c)))
		return exitUser
	}
	if lookupBool(fs, "help") {
		c.usage(a, a.stdout)
		return exitOK
	}

	if c.run == nil {
		// No command has ever been registered without an implementation since the 0.3.x stubs were
		// filled in: a declaration like that is a bug in this file, not a state a user can be told
		// about, and the message says so instead of pointing at a roadmap.
		a.fail(errf(CodeInternal, "wp %s is declared without an implementation", c.name))
		return exitInternal
	}

	in := &invocation{cmd: c, fs: fs, args: positional, app: a}
	// The guard runs before the scenario, not inside it: one choke point is the only way every
	// mutating path is covered, including the ones that report their own errors first.
	if label := c.mutationLabel(in); label != "" {
		if err := a.guardOutsideSandbox(label); err != nil {
			a.fail(err)
			return exitCode(err)
		}
	}
	if err := c.run(a, in); err != nil {
		a.fail(err)
		return exitCode(err)
	}
	return exitOK
}

func (c *command) usage(a *app, w io.Writer) {
	line := "wp " + c.name
	if c.args != "" {
		line += " " + c.args
	}
	if opts := c.optionList(); len(opts) > 0 {
		line += " [" + strings.Join(opts, "] [") + "]"
	}
	fmt.Fprintf(w, "Usage: %s\n\n  %s\n", line, c.summary)
	fmt.Fprintf(w, "\nGlobal options: --stream|-s <feature>, --json, --help.\n")
	if c.needsRepo {
		fmt.Fprint(w, "Requires a git repository; the stream defaults to the current branch.\n")
	}
	if c.mutates {
		// Where a command may be typed is part of its interface, so it belongs on its own help.
		fmt.Fprint(w, "State-changing runs are refused inside a node sandbox: type wp at the repository root.\n")
	}
	if c.experimental {
		// Saying which parts of the surface are still negotiable is what lets the contract leave them
		// out without hiding them: an agent reads the contract, a human reads the help. A whole command
		// is the only shape that can be experimental now - an option marked negotiable was a per-flag
		// exception nobody declared since the 0.5.0 cuts, and a branch that renders a case which
		// cannot occur is where the help starts lying about the surface.
		fmt.Fprint(w, "Experimental (this command): not part of the agent contract in"+
			" .waypoint/AGENTS.md, and its shape may still change.\n")
	}
}

// takes reports whether this command accepts an option. The 0.5.0 release deleted the "retired"
// list, so there is one question left to ask about an option and one answer: declared or not. The
// former split (accepted but never advertised) is what let a help page offer a flag that only ever
// errored, and the museum of those refusals was itself the cruft this release cut.
// unknownFlagHint answers the question a typo asked. A command with no options of its own still
// takes the globals, so the sentence names what remains rather than ending in an empty list after a
// colon - a hint that trails off is a hint that sends the reader to the manual.
func unknownFlagHint(c *command) string {
	list := commandFlagList(c)
	if list == "" {
		return "wp " + c.name + " takes no options besides --json, --stream and --help"
	}
	return "wp " + c.name + " takes: " + list
}

func (c *command) takes(name string) bool {
	for _, b := range c.bools {
		if b == name {
			return true
		}
	}
	for _, v := range c.values {
		if v == name {
			return true
		}
	}
	return false
}

func (c *command) optionList() []string {
	opts := append(append([]string{}, c.bools...), c.values...)
	seen := make(map[string]bool, len(opts))
	shown := make([]string, 0, len(opts))
	for _, o := range opts {
		if o == "json" || seen[o] || !c.takes(o) || strings.Contains(c.args, "--"+o) {
			continue
		}
		seen[o] = true
		if repeatedFlags[o] {
			shown = append(shown, "--"+o+" <value> ...")
			continue
		}
		if isValueOption(o) {
			shown = append(shown, "--"+o+" <value>")
			continue
		}
		shown = append(shown, "--"+o)
	}
	sort.Strings(shown)
	return shown
}

func (a *app) newFlagSet(name string, withVersion bool) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.BoolVar(&a.json, "json", false, "machine readable JSON output")
	fs.StringVar(&a.stream, "stream", "", "feature stream (defaults to the current git branch)")
	fs.StringVar(&a.stream, "s", "", "shorthand for --stream")
	fs.Bool("help", false, "show help")
	if withVersion {
		fs.Bool("version", false, "print version")
	}
	return fs
}

func isValueOption(name string) bool {
	for _, spec := range flagSpecs {
		if spec.name == name {
			return spec.value
		}
	}
	return false
}

func lookupBool(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	return f != nil && f.Value.String() == "true"
}

func (a *app) usage(w io.Writer) {
	fmt.Fprintf(w, "wp %s — deterministic DAG orchestrator for code changes\n\n", version)
	fmt.Fprint(w, "Usage:\n  wp <command> [arguments] [options]\n\n")

	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)

	groups := []string{"streams", "graph", "execution", "control", "meta"}
	seen := map[string]bool{}
	width := 0
	for _, n := range names {
		if l := len(commands[n].name) + 1 + len(commands[n].args); l > width {
			width = l
		}
	}
	for _, g := range append(groups, "") {
		var picked []*command
		for _, n := range names {
			if commands[n].group == g && !seen[n] {
				seen[n] = true
				picked = append(picked, commands[n])
			}
		}
		if len(picked) == 0 {
			continue
		}
		if g != "" {
			fmt.Fprintf(w, "%s:\n", strings.ToTitle(g))
		}
		for _, c := range picked {
			fmt.Fprintf(w, "  wp %-*s  %s\n", width, c.name+" "+c.args, c.summary)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprint(w, "--stream|-s <feature> and --json are accepted by every command.\n")
	fmt.Fprint(w, "Agent contract for AI tools: .waypoint/AGENTS.md\n")
}

// reported is how a diagnostic leaves the room after it printed its findings: exit 1, and nothing on
// stderr, because the check spoke and the report is the output. A command that found problems is not
// a command that failed to run, and the two must still be tellable apart by a script - which is what
// the code, rather than an error object, is for.
func (a *app) reported() error {
	return &wpError{code: CodeReported, message: "findings reported"}
}

// fail renders err for humans, plus one JSON object on stderr when --json is set.
func (a *app) fail(err error) {
	if err == nil {
		return
	}
	var we *wpError
	if !errors.As(err, &we) {
		fmt.Fprintf(a.stderr, "wp: %v\n", err)
		return
	}
	if we.code == CodeReported {
		// Everything worth saying is already on stdout.
		return
	}
	fmt.Fprintf(a.stderr, "wp: %s\n", we.message)
	if we.hint != "" {
		fmt.Fprintf(a.stderr, "hint: %s\n", we.hint)
	}
	// The cause is only worth a line when it adds detail the message lacks.
	if we.cause != nil && !strings.Contains(we.message, we.cause.Error()) {
		fmt.Fprintf(a.stderr, "note: %v\n", we.cause)
	}
	for _, note := range we.notes {
		fmt.Fprintf(a.stderr, "state: %s\n", note)
	}
	if a.json {
		_ = json.NewEncoder(a.stderr).Encode(map[string]any{
			"ok": false,
			"error": map[string]any{
				"code":    string(we.code),
				"message": we.message,
				"hint":    we.hint,
			},
		})
	}
}
