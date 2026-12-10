package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// commands is the CLI surface: the verbs of the wp contract (SPEC.md section 5).
// Every verb here is implemented: a registration without a run function is a bug in this file and is
// reported as an internal error, not as a roadmap promise.
//
// mutates marks the verbs that change state, and those refuse to run from a node sandbox
// (sandbox.go). version, stream list, next, status, graph and inspect are deliberately absent: an agent
// working inside a sandbox must keep being able to read the graph it is working for.
var commands = map[string]*command{}

func register(c *command) {
	if commands[c.name] != nil {
		panic("duplicate command " + c.name)
	}
	commands[c.name] = c
}

func init() {
	register(&command{
		name: "version", group: "meta", summary: "print wp version", run: cmdVersion,
	})

	// Streams.
	register(&command{
		name: "init", group: "streams", needsRepo: true, mutates: true,
		summary: "create .waypoint/, write AGENTS.md, ignore worktrees",
		args:    "[--force] [--setup <cmd>] [--env-file <path>]",
		bools:   []string{"force"}, values: []string{"setup", "env-file"}, run: cmdInit,
	})
	register(&command{
		name: "stream", group: "streams", needsRepo: true, mutates: true,
		// new, claim, archive and drop write; list only reads.
		mutation: func(in *invocation) string {
			if len(in.args) > 0 {
				switch in.args[0] {
				// "use" is absent on purpose: it is refused without writing anything.
				case "new", "claim", "drop", "archive":
					return "stream " + in.args[0]
				}
			}
			return ""
		},
		summary: "new <feature> | claim <feature> | list | archive <feature> | drop <feature>: manage feature streams",
		args:    "<new|claim|list|archive|drop> [feature] [--release] [--force] [--yes] [--reason <text>] [--discard-work]",
		bools:   []string{"all", "branch", "force", "yes", "release", "discard-work", "dry-run"},
		values:  []string{"setup", "env-file", "reason"}, run: cmdStream,
	})
	register(&command{
		name: "docs", group: "meta",
		summary: "print the reference the agent contract does not carry",
		args:    "[<topic>]", run: cmdDocs,
	})
	register(&command{
		name: "fsck", group: "streams", needsRepo: true, mutates: true,
		// Reading the store is not changing it: the audit runs from anywhere, including from inside a
		// sandbox whose journal it is checking. Removing orphans is the mutation, and it is the one
		// that has to be typed at the repository root.
		mutation: func(in *invocation) string {
			if in.Bool("fix") {
				return "fsck --fix"
			}
			return ""
		},
		summary: "audit the store: damaged journals, orphaned sandboxes, branches and locks",
		args:    "[<feature>] [--fix]", bools: []string{"fix"}, run: cmdFsck,
	})

	// Graph.
	register(&command{
		name: "add", group: "graph", needsRepo: true, mutates: true,
		summary: "add an atomic node to the graph",
		args: `"<intent>" --invariant "<cmd>" [--after <id>]… [--as <alias>] ` +
			`[--touches "<glob>"]… [--intent-file -|<path>] [--review]`,
		bools:  []string{"review"},
		values: []string{"invariant", "after", "as", "touches", "intent-file"}, run: cmdAdd,
	})
	register(&command{
		name: "rm", group: "graph", needsRepo: true, mutates: true,
		// --dry-run previews the cascade and writes nothing, so that run is a read: an agent inside a
		// sandbox may ask what dropping its own node would take with it.
		mutation: func(in *invocation) string {
			if in.Bool("dry-run") {
				return ""
			}
			return "rm"
		},
		summary: "remove a node, with --force everything that depends on it, with --dry-run only list them",
		args:    "<id> [--force] [--dry-run] [--discard-work]",
		bools:   []string{"force", "dry-run", "discard-work"}, run: cmdRm,
	})
	register(&command{
		name: "edit", group: "graph", needsRepo: true, mutates: true,
		summary: "change node intent, invariant, scope or review gate, mark descendants STALE",
		args: `<id> ["<intent>"] [--invariant "<cmd>"] [--review | --no-review] ` +
			`[--touches "<glob>"]... [--no-touches] [--reset-attempts]`,
		values: []string{"invariant", "touches"},
		bools:  []string{"review", "no-review", "no-touches", "reset-attempts"},
		run:    cmdEdit,
	})
	register(&command{
		name: "link", group: "graph", needsRepo: true, mutates: true,
		// Rewiring an edge is the alternative to wp rm --force: the node keeps its snapshot, its
		// history and its spent attempts, so a plan can be corrected after two siblings turned out
		// to touch the same files.
		summary: "rewire a node's dependencies: --after adds a parent, --drop takes one away",
		args:    "<id> [--after <parent>]… [--drop <parent>]…",
		values:  []string{"after", "drop"},
		run:     cmdLink,
	})
	register(&command{
		name: "pick", group: "graph", needsRepo: true, mutates: true,
		// The election that closes a family: the winner stays, the siblings are retired behind
		// their insurance, and their children move to the winner. It is the safe alternative to
		// wp rm --force on a fork that lost: the work is insured before it is retired.
		summary: "elect the fork that answers the step and retire its siblings",
		args:    "<winner>",
		run:     cmdPick,
	})
	register(&command{
		name: "fork", group: "graph", needsRepo: true, mutates: true,
		// Two verified variants of one change, choose before merging: real, but nobody's plan should
		// depend on it, and the release notes for agents do not mention it.
		experimental: true,
		summary:      "add a parallel hypothesis node with the same parents",
		args:         `<id> "<intent>" [--invariant "<cmd>"]`,
		values:       []string{"invariant"},
		run:          cmdFork,
	})

	// Execution.
	register(&command{
		name: "next", group: "execution", needsRepo: true,
		summary: "list workable nodes (READY, HEALING, STALE)",
		run:     cmdNext,
	})
	register(&command{
		name: "start", group: "execution", needsRepo: true, mutates: true,
		summary: "create an isolated worktree for a node and prepare it",
		args:    "<id> [--no-setup]", bools: []string{"no-setup"}, run: cmdStart,
	})
	register(&command{
		name: "verify", group: "execution", needsRepo: true, mutates: true,
		// --dry-run proves without writing, so it keeps the one right 'wp check' had: an agent may
		// run it from inside its own sandbox, where a state-changing command is refused. The
		// mutation function is what says so, because the guard reads the run, not the verb.
		mutation: func(in *invocation) string {
			if in.Bool("dry-run") {
				return ""
			}
			return "verify"
		},
		summary: "snapshot the worktree and run the node invariant (--dry-run proves without taking)",
		args:    "<id> [--timeout <dur>] [--recheck] [--dry-run]", values: []string{"timeout"},
		bools: []string{"recheck", "dry-run"}, run: cmdVerify,
	})
	register(&command{
		name: "replay", group: "execution", needsRepo: true, mutates: true,
		summary: "re-apply a STALE node patch over updated parents, or release a wedged RUNNING one",
		args:    `<id> [--clean] [--timeout <dur>] | --all [--timeout <dur>]`,
		values:  []string{"timeout"}, bools: []string{"clean", "all"},
		run: cmdReplay,
	})

	// Control.
	register(&command{
		name: "status", group: "control", needsRepo: true,
		summary: "show the graph of the active stream",
		args:    "", run: cmdStatus,
	})
	// graph is a read: like status, next and inspect it stays runnable from inside a node sandbox,
	// where an agent wants to see the shape of what it is standing on.
	register(&command{
		// diff is a read of the repository against the journal: it never mutates, and it is the
		// place the heavy comparison lives so that wp status stays cheap.
		name:      "diff",
		group:     "control",
		needsRepo: true,
		summary:   "compare the work this stream landed with the branch: wp diff --applied",
		args:      "--applied [--stat]",
		bools:     []string{"applied", "stat"},
		run:       cmdDiff,
	})
	register(&command{
		name: "graph", group: "control", needsRepo: true,
		summary: "show the dependency tree of the active stream",
		run:     cmdGraph,
	})
	register(&command{
		name: "inspect", group: "control", needsRepo: true,
		summary: "print node history: intent, diffstat, last failing check",
		// The counted form is the default; the patch itself costs an explicit --diff.
		args:  "<id> [--diff] [--stat] [--exclude <glob>]…",
		bools: []string{"diff", "stat"}, values: []string{"exclude"},
		run: cmdInspect,
	})
	register(&command{
		name: "logs", group: "control", needsRepo: true,
		summary: "print what the last invariant run of a node said",
		args:    "<id> [--tail <lines>]", values: []string{"tail"}, run: cmdLogs,
	})
	register(&command{
		name: "history", group: "control", needsRepo: true,
		summary: "read the journal as a timeline, for the stream or for one node",
		args:    "[<id>] [--since <when>]", values: []string{"since"}, run: cmdHistory,
	})
	register(&command{
		name: "approve", group: "control", needsRepo: true, mutates: true,
		summary: "confirm a REVIEW node and mark it VERIFIED",
		args:    "<id>", run: cmdApprove,
	})
	register(&command{
		name: "merge", group: "control", needsRepo: true, mutates: true,
		summary: "apply verified nodes to the branch without committing",
		// '--force' is declared so the command can refuse it by name, and it is deliberately absent
		// from the usage line: a help page that advertises an option which always fails is a
		// promise the binary makes to break on purpose.
		args: "[--dry-run] [--partial] [--yes] [--stat] [--exclude <glob>]… [--max-files <n>] " +
			"[--max-lines <n>] [--continue | --abort]",
		bools:  []string{"dry-run", "partial", "yes", "stat", "continue", "abort"},
		values: []string{"exclude", "max-files", "max-lines"},
		run:    cmdMerge,
	})
	// The registry is built from the commands above: the parser, the help, the wrong-flag hint,
	// the docs test and the surface fingerprint all read this one table, and the table is the
	// commands themselves. A new command's options enter the surface the moment it is registered.
	flagSpecs = buildFlagSpecs()
}

// cmdVersion prints the CLI version and the two identities that distinguish builds of it: the
// contract revision (which rules this binary writes) and the surface hash (which commands, flags
// and limits it accepts). Both answer the question a bare version number cannot.
func cmdVersion(a *app, in *invocation) error {
	a.printVersion(a.json)
	return nil
}

// cmdInit creates the .waypoint layout, the agent contract and the gitignore entry.
// It never commits anything (SPEC.md section 1: no implicit commits).
func cmdInit(a *app, in *invocation) error {
	ws, err := a.repo()
	if err != nil {
		return err
	}
	l := layout{root: ws.Root()}

	if ok, err := ws.HasMergeTree(); err == nil && !ok {
		v, _ := ws.Version()
		fmt.Fprintf(a.stderr, "warning: git %d.%d is older than %d.%d; wp needs 'git merge-tree --write-tree'\n",
			v[0], v[1], workspace.MinGit[0], workspace.MinGit[1])
	}

	// Read the working tree state first: init itself creates untracked files, and they
	// are not the uncommitted developer work the warning is about.
	dirty, _ := ws.StatusShort()

	created := make([]string, 0, 3)
	for _, dir := range []string{l.streams(), l.archives(), l.worktrees()} {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			created = append(created, a.rel(dir))
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errf(CodeIO, "cannot create %s: %v", a.rel(dir), err)
		}
	}

	agentsState, err := writeAgentsFile(l, in.Bool("force"))
	if err != nil {
		return err
	}
	gitignoreState, err := updateGitignore(l)
	if err != nil {
		return err
	}
	configState, err := writeStreamConfig(l, in)
	if err != nil {
		return err
	}

	feature, err := a.resolveStream()
	streamMissing := false
	if err != nil {
		feature = ""
		streamMissing = true
	}
	count := 0
	base := ""
	if feature != "" {
		s, serr := a.openStream(feature)
		if serr != nil {
			return serr
		}
		count = s.graph.Len()
		base = s.graph.BaseCommit()
		if !s.exists {
			streamMissing = true
		}
	}
	if base == "" {
		if head, herr := ws.HeadCommit(); herr == nil {
			base = head
		}
	}

	outdated, _ := contractStatus(l.agents())
	alreadyDone := len(created) == 0 && (agentsState == "unchanged" || strings.HasPrefix(agentsState, "up to date")) &&
		gitignoreState == "already ignored" && !configChanged(configState)

	if !a.json && len(dirty) > 0 {
		// Node worktrees are built from commits, so uncommitted work here is invisible
		// to them. Saying it once at init saves a confusing debugging session later.
		fmt.Fprintf(a.stderr, "note: %d uncommitted change(s) in the working tree; worktrees are built from commits\n", len(dirty))
	}

	if a.json {
		return a.emit("init", map[string]any{
			"root":              ws.Root(),
			"dirty":             len(dirty),
			"created":           created,
			"agents":            agentsState,
			"contract":          agentsRevision(),
			"contract_outdated": outdated,
			"already":           alreadyDone,
			"gitignore":         gitignoreState,
			"config":            configState,
			"stream":            feature,
			"stream_source":     a.streamSource,
			"stream_note":       a.streamNote,
			"branch":            a.branchName(),
			"nodes":             count,
			"base":              base,
			"stream_new":        streamMissing,
		})
	}

	if alreadyDone {
		// Nothing to do, said plainly and before the stream summary: an agent that re-runs init
		// should learn the state of the repository, not that a command silently succeeded. The
		// contract it is working under is named in the same form every other message uses.
		fmt.Fprintf(a.stdout, "Already initialized (contract %s). Nothing changed; use --force to overwrite AGENTS.md.\n",
			agentsRevision())
	} else {
		// The header says what happened, not what the command is called: a directory tree that was
		// already there is reported as already initialized even when the contract inside it is
		// stale, because the state line below is what carries the bad news.
		wrote := len(created) > 0 || agentsState == "written" || agentsState == "rewritten" || configChanged(configState)
		if wrote {
			fmt.Fprintf(a.stdout, "initialized %s in %s\n", dirName, ws.Root())
		} else {
			fmt.Fprintf(a.stdout, "already initialized %s in %s\n", dirName, ws.Root())
		}
		for _, dir := range created {
			fmt.Fprintf(a.stdout, "  created %s\n", dir)
		}
		fmt.Fprintf(a.stdout, "  AGENTS.md  %s\n", agentsState)
		fmt.Fprintf(a.stdout, "  .gitignore %s\n", gitignoreState)
		fmt.Fprintf(a.stdout, "  config.json %s\n", configState)
	}
	if feature == "" {
		fmt.Fprint(a.stdout, "\nactive stream: none (no branch name available; pass --stream <feature>)\n")
	} else {
		// One label for every command: the same line must not mean "from the branch" in init and
		// "selected" in status when the user moved a claim with wp stream claim.
		note := a.streamLabel(feature)
		state := fmt.Sprintf("%d node(s)", count)
		if streamMissing && count == 0 {
			state = "no journal yet, the first 'wp add' creates it"
		}
		fmt.Fprintf(a.stdout, "\nactive stream: %s%s - %s\n", feature, note, state)
	}
	fmt.Fprint(a.stdout, "\nnext: wp add \"<intent>\" --invariant \"go test ./pkg -run TestX\"\n")
	return nil
}

// writeAgentsFile creates or refreshes .waypoint/AGENTS.md.
func writeAgentsFile(l layout, force bool) (string, error) {
	content := renderAgentsMarkdown()
	if existing, err := os.ReadFile(l.agents()); err == nil {
		if string(existing) == content {
			return "unchanged", nil
		}
		if !force {
			m := parseContractMeta(existing)
			if !m.Generated {
				return "present, not wp generated, left alone", nil
			}
			// The rules are the contract; the version only says who wrote them. A file holding the
			// current hash is up to date even when the version differs, and init must not offer to
			// overwrite what it would write back the same apart from that one line.
			switch {
			case m.current():
				return fmt.Sprintf("up to date (%s, written by another build)", m.revision()), nil
			default:
				return fmt.Sprintf("outdated (%s, this build is %s), kept - use --force to replace",
					m.revision(), agentsRevision()), nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errf(CodeIO, "cannot read %s: %v", filepath.Base(l.agents()), err)
	}
	if err := os.MkdirAll(filepath.Dir(l.agents()), 0o755); err != nil {
		return "", errf(CodeIO, "cannot create %s: %v", dirName, err)
	}
	if err := os.WriteFile(l.agents(), []byte(content), 0o644); err != nil {
		return "", errf(CodeIO, "cannot write AGENTS.md: %v", err)
	}
	if force {
		return "rewritten", nil
	}
	return "written", nil
}

// cmdStream creates and lists feature streams.
func cmdStream(a *app, in *invocation) error {
	sub := ""
	if len(in.args) > 0 {
		sub = in.args[0]
	}
	rest := in.args[min(1, len(in.args)):]

	switch sub {
	case "new":
		return cmdStreamNew(a, in, rest)
	case "claim":
		if err := refusePreparation(in, sub); err != nil {
			return err
		}
		return cmdStreamClaim(a, in, rest)
	case "use":
		// The old verb is not kept as an alias. It named a selection living in this working copy,
		// which is the model that was removed: answering it as an unknown subcommand, with the new
		// word in the hint, is shorter and truer than a compatibility shim nobody asked for.
		return errf(CodeBadArgs, "wp stream use is gone: a stream claims its branch in its own journal").
			withHint("wp stream claim <feature> moves the claim here; wp stream claim --release gives it back")
	case "list":
		if err := refusePreparation(in, sub); err != nil {
			return err
		}
		return cmdStreamList(a, in)
	case "archive":
		if err := refusePreparation(in, sub); err != nil {
			return err
		}
		return cmdStreamArchive(a, in, rest)
	case "drop":
		// Dropping a stream is not a place to configure a sandbox.
		if err := refusePreparation(in, sub); err != nil {
			return err
		}
		return cmdStreamDrop(a, in, rest)
	case "":
		return errf(CodeBadArgs, "wp stream needs a subcommand").
			withHint("wp stream new <feature> | claim <feature> | list | archive <feature> | drop <feature>")
	default:
		return errf(CodeBadArgs, "unknown stream subcommand %q", sub).
			withHint("supported: new, claim, list, archive, drop")
	}
}

func cmdStreamNew(a *app, in *invocation, rest []string) error {
	if len(rest) > 1 {
		return errf(CodeBadArgs, "wp stream new takes at most one feature name")
	}
	feature, err := a.resolveStream()
	if err != nil && len(rest) == 0 {
		return err
	}
	if len(rest) == 1 {
		feature = branchToStream(rest[0])
		if err := validFeature(feature); err != nil {
			return err
		}
	}

	s, err := a.openStream(feature)
	if err != nil {
		return err
	}
	if s.exists {
		return errf(CodeStreamExists, "stream %q already exists", feature).
			withHint("run 'wp status -s %s' to see it, or 'wp merge' to finish it", feature)
	}
	// One branch carries one stream, and the claim is a record the stream writes about itself.
	// Planning a second stream here is legitimate - a release is often planned before the previous
	// one is put away - so the new stream takes the branch and says that it did.
	//
	// One case is not legitimate: a branch sitting on an unfinished assembly. Content is staged from
	// a stream the operator no longer answers for, and that is how work goes missing quietly. There
	// the command refuses, because the thing to fix is the half-merge, not the naming.
	holder, held := a.claimHolder(a.layout(), a.branchName(), feature)
	if held {
		if busy, why := a.openAssembly(holder); busy {
			return errf(CodeState, "stream %q is %s on branch %q: a new stream here would take the "+
				"branch away from work that is half-landed", holder, why, a.branchName()).
				withHint("finish it with 'wp merge --continue', take it back with 'wp merge --abort', "+
					"or work on the new stream without moving the branch: 'wp -s %s ...'", feature)
		}
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	base := ""
	if head, herr := ws.HeadCommit(); herr != nil {
		if !errors.Is(herr, workspace.ErrUnborn) {
			return errf(CodeGit, "%v", herr)
		}
		fmt.Fprintf(a.stderr, "warning: the repository has no commits yet, the stream base will be set on the first add\n")
	} else {
		base = head
	}
	// The first record states the branch the stream was planned on. That is the whole of the
	// binding: a stream that owns a branch is found by every later command without a selection file,
	// and a clone, a second worktree or a lost .waypoint directory cannot change whose branch it is.
	if _, err := s.ledger.Record(ledger.KindStreamCreated, uuid.Nil(),
		ledger.StreamCreated{Feature: feature, BaseCommit: base, Branch: a.branchName()}); err != nil {
		return errf(CodeIO, "cannot create stream %q: %v", feature, err)
	}
	if held {
		// Say it in the same breath as the creation: the branch changed hands, and the reader needs
		// to know which journal stopped answering for it.
		fmt.Fprintf(a.stderr, "note: branch %s belonged to stream %s; the new stream claims it here\n",
			a.branchName(), holder)
	}

	// A new stream may be handed the preparation its sandboxes need. The config belongs to the
	// store rather than to one stream, so it is only touched when the caller asked for it, and the
	// state line says what was written over anything that was already there.
	configState, err := writeStreamConfig(layout{root: a.root}, in)
	if err != nil {
		return err
	}

	if a.json {
		return a.emit("stream new", map[string]any{
			"stream": feature, "path": a.rel(s.path), "base": base,
			"selected": true, "branch": a.branchName(), "config": configState,
		})
	}
	fmt.Fprintf(a.stdout, "created stream %q\n", feature)
	fmt.Fprintf(a.stdout, "  journal  %s\n", a.rel(s.path))
	if base != "" {
		fmt.Fprintf(a.stdout, "  base     %s\n", base[:min(12, len(base))])
	}
	if configChanged(configState) {
		fmt.Fprintf(a.stdout, "  config   %s\n", configState)
	}
	fmt.Fprintf(a.stdout, "  active   yes, on this branch (wp stream claim <feature> moves it here)\n")
	return nil
}

// cmdStreamUse selects a stream for this working copy, or hands the choice back to the branch name
// with --branch. Selection is per branch: a checked-out branch does not inherit another one's plan.
func cmdStreamClaim(a *app, in *invocation, rest []string) error {
	if len(rest) > 1 {
		return errf(CodeBadArgs, "wp stream claim takes one feature name")
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	// The layout is only meaningful once the repository root is known: building it earlier turns
	// .waypoint/active into a relative path and wp writes its state next to its own source.
	l := a.layout()
	branch, _ := ws.CurrentBranch()

	if in.Bool("branch") {
		// '--branch' was a second name for the second half of the same rule, and a rule with two
		// spellings is a rule nobody can predict. It is gone: the branch name is what wp falls back
		// to when nothing is selected here.
		return errf(CodeBadArgs, "wp stream claim --branch is not a thing: the branch name is already the fallback").
			withHint("%s; 'wp stream claim --release' goes back to it", StreamRule)
	}

	if len(rest) == 0 && !in.Bool("release") {
		return errf(CodeBadArgs, "wp stream claim needs a feature name, or --release to give the branch back").
			withHint("wp stream claim <feature> | wp stream claim --release")
	}
	if len(rest) == 0 {
		// Releasing is a record too: the way out of a claim is a decision written down, never an edit
		// of somebody else's journal line.
		released, err := a.releaseClaim(l, branch)
		if err != nil {
			return err
		}
		feature, err := a.resolveStream()
		if err != nil {
			return err
		}
		if a.json {
			return a.emit("stream claim", map[string]any{
				"stream": feature, "claimed": false, "released": released, "branch": branch, "rule": StreamRule,
			})
		}
		if released > 0 {
			fmt.Fprintf(a.stdout, "released the claim of branch %s from %d stream(s)\n", branch, released)
		}
		fmt.Fprintf(a.stdout, "active stream: %s (from branch %s)\n", feature, orEmpty(branch, "unknown"))
		fmt.Fprintf(a.stdout, "  %s\n", StreamRule)
		return nil
	}
	if len(rest) != 1 {
		return errf(CodeBadArgs, "wp stream claim takes one feature name").
			withHint("wp stream claim <feature>, or wp stream claim --release to give the branch back")
	}
	feature := branchToStream(rest[0])
	if err := validFeature(feature); err != nil {
		return err
	}
	s, err := a.openStream(feature)
	if err != nil {
		return err
	}
	if !s.exists {
		return errf(CodeNoStream, "no stream %q in this repository", feature).
			withHint("wp stream list shows what exists; wp stream new %s creates it", feature)
	}
	if branch == "" {
		return errf(CodeNoBranch, "there is no branch to claim: HEAD is detached or unreadable").
			withHint("%s; check out a branch, or pass --stream <feature> for one command", StreamRule)
	}
	if _, err := s.ledger.Record(ledger.KindStreamBound, uuid.Nil(),
		ledger.StreamBound{Branch: branch, Reason: "wp stream claim"}); err != nil {
		return errf(CodeIO, "cannot record the claim on %s: %v", branch, err)
	}
	// A claim that lands here takes the branch from whichever stream held it, and says so: the
	// reader needs to know that the answer for the *other* journal changed, not just for this one.
	if previous, held := a.claimHolder(l, branch, feature); held {
		fmt.Fprintf(a.stderr, "note: branch %s belonged to stream %s; 'wp stream claim %s' moved it here\n",
			branch, previous, feature)
	}
	if a.json {
		return a.emit("stream claim", map[string]any{
			"stream": feature, "claimed": true, "branch": branch,
			"archived": s.archived, "nodes": s.graph.Len(), "path": a.rel(s.path),
		})
	}
	fmt.Fprintf(a.stdout, "active stream: %s (claims branch %s)\n", feature, orEmpty(branch, "unknown"))
	if s.archived {
		fmt.Fprintf(a.stdout, "  journal %s, archived\n", a.rel(s.path))
	}
	if summary := s.graph.Summary(); summary != "" {
		fmt.Fprintf(a.stdout, "  %d node(s): %s\n", s.graph.Len(), summary)
	} else {
		fmt.Fprint(a.stdout, "  no nodes yet\n")
	}
	fmt.Fprint(a.stdout, "  next: wp next\n")
	return nil
}

func cmdStreamList(a *app, in *invocation) error {
	if _, err := a.repo(); err != nil {
		return err
	}
	l := layout{root: a.root}
	active, err := listStreamFiles(l.streams())
	if err != nil {
		return err
	}
	archived, err := listStreamFiles(l.archives())
	if err != nil {
		return err
	}
	current, _ := a.resolveStream()

	type row struct {
		Feature string `json:"feature"`
		State   string `json:"state"`
		Nodes   int    `json:"nodes"`
		Summary string `json:"summary"`
		Merged  bool   `json:"merged"`
		Current bool   `json:"current"`
		Path    string `json:"path"`
		Error   string `json:"error,omitempty"`
	}
	rows := make([]row, 0, len(active)+len(archived))
	appendRows := func(files []string, state string) {
		for _, path := range files {
			feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			r := row{Feature: feature, State: state, Current: feature == current && state == "active",
				Path: a.rel(path)}
			g, perr := a.projectFile(feature)
			if perr != nil {
				r.Error = perr.Error()
				rows = append(rows, r)
				continue
			}
			r.Nodes = g.Len()
			r.Summary = g.Summary()
			r.Merged = g.Merged()
			rows = append(rows, r)
		}
	}
	appendRows(active, "active")
	appendRows(archived, "archived")

	// The selected stream is missing from its own listing when it has no journal, which is exactly
	// the moment a reader needs to be told that the open plans of the repository are elsewhere.
	open := a.openStreamsWhenMissing(&streamState{feature: current, exists: current != "" && fileExists(l.stream(current))})

	if a.json {
		return a.emit("stream list", map[string]any{
			"streams": rows, "branch": a.branchName(), "open_streams": open,
		})
	}
	if len(rows) == 0 {
		fmt.Fprint(a.stdout, "no feature streams yet\nrun 'wp init' and then 'wp add \"<intent>\" --invariant \"...\"'\n")
		return nil
	}
	// One flat line per stream. A table would align columns that only exist on this screen: stream
	// names vary in width, the summary varies in length, and the row is pasted whole.
	for _, r := range rows {
		marker := ""
		if r.Current {
			marker = " (current)"
		}
		summary := r.Summary
		if r.Error != "" {
			summary = "unreadable journal"
		}
		if r.Merged {
			summary = "merged; " + summary
		}
		fmt.Fprintf(a.stdout, "%s %s%s, %d node(s), %s, journal %s\n",
			r.Feature, r.State, marker, r.Nodes, summary, r.Path)
	}
	if current != "" {
		fmt.Fprintf(a.stdout, "\n* active stream: %s\n", current)
	}
	a.warnOpenStreams(current, open)
	return nil
}

// projectFile builds the graph of one journal file, for listings.
func (a *app) projectFile(feature string) (*graph.Graph, error) {
	path := layout{root: a.root}.stream(feature)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		path = layout{root: a.root}.archived(feature)
	}
	l := ledger.New(feature, path, ledger.NewJSONL(path))
	records, err := l.ReplayAll()
	if err != nil {
		return nil, err
	}
	return project(feature, records)
}

func listStreamFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	sort.Strings(out)
	return out, nil
}

// readIntentSource takes the intent out of a file, or out of standard input for '-'. The text is
// trimmed as a whole: an intent is one sentence, and the newline a heredoc or an editor leaves at
// the end of it is not part of the sentence.
func readIntentSource(a *app, source string) (string, error) {
	if source == "-" {
		reader := a.stdin
		if reader == nil {
			// Nothing to read: an in-process caller that never wired a pipe. Say so instead of
			// blocking forever on a terminal that is not there.
			return "", errf(CodeBadArgs, "--intent-file - has nothing on standard input").
				withHint("pipe the intent in, or pass it as an argument")
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			return "", errf(CodeIO, "cannot read the intent from standard input: %v", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	// A relative path is read the way the shell that typed it would read it: from the directory wp
	// was invoked in, not from wherever the process happens to be.
	path := source
	if !filepath.IsAbs(path) {
		path = filepath.Join(a.cwd, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errf(CodeBadArgs, "cannot read the intent file %q: %v", source, err).
			withHint("--intent-file takes a path, or - to read the intent from standard input")
	}
	return strings.TrimSpace(string(raw)), nil
}

// cmdAdd creates one node of the graph.
func cmdAdd(a *app, in *invocation) error {
	// The intent arrives either as the one positional argument or from a file, never from both: two
	// sources that disagree would make the recorded sentence depend on an argument order nobody
	// intended. '--intent-file -' reads standard input, which is where a sentence carrying quotes,
	// angle brackets and backticks survives the shell intact.
	source := strings.TrimSpace(in.String("intent-file"))
	if source != "" && len(in.args) > 0 {
		return errf(CodeBadArgs, "wp add takes the intent either as an argument or in --intent-file, not both").
			withHint(`wp add --intent-file - --invariant "<cmd>" < notes.md, or wp add "<intent>" --invariant "<cmd>"`)
	}
	switch {
	case source != "":
	case len(in.args) == 1:
	case len(in.args) == 0:
		return errf(CodeBadArgs, "wp add needs an intent").
			withHint(`wp add "parse the token header" --invariant "go test ./auth -run TestParse", ` +
				`or --intent-file - to pipe it in`)
	default:
		return errf(CodeBadArgs, "wp add takes exactly one intent argument").
			withHint("quote it: wp add \"two words become one argument\"")
	}

	intent := ""
	if source != "" {
		text, rerr := readIntentSource(a, source)
		if rerr != nil {
			return rerr
		}
		intent = text
	} else {
		intent = strings.TrimSpace(in.args[0])
	}
	if intent == "" {
		if source != "" {
			return errf(CodeBadArgs, "the intent read from %q is empty", source).
				withHint("write one sentence: what this node changes, in the imperative")
		}
		return errf(CodeBadArgs, "the intent is empty")
	}
	invariant := strings.TrimSpace(in.String("invariant"))
	if invariant == "" {
		return errf(CodeInvariant, "every node needs a runnable invariant").
			withHint(`--invariant "go test ./pkg -run TestName" targeting the tests this node adds (see .waypoint/AGENTS.md)`)
	}

	s, err := a.ensureStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature).
			withHint("this branch is finished: 'wp stream new <feature>' starts another one, 'wp stream claim <feature>' selects a stream that exists")
	}
	// The alias is checked against the stream, not against the file system: it lives in the
	// journal next to ids that are already there.
	alias := strings.TrimSpace(in.String("as"))
	if alias == "" && in.Provided("as") {
		return errf(CodeBadArgs, "--as needs a name").
			withHint(`wp add "<intent>" --invariant "<cmd>" --as parse-header`)
	}
	if alias != "" {
		if err := s.graph.CheckAlias(alias); err != nil {
			return errf(CodeBadArgs, "%v", err).
				withHint("--as wants 1 to 32 letters, digits, '_' or '-', unique in the stream and not a piece of an existing id")
		}
	}
	parents, err := s.resolveIDs(in.Strings("after")...)
	if err != nil {
		return err
	}

	// The scope of a node is stated at planning time, because that is the moment someone knows which
	// files the change is supposed to cover. --touches repeats, and an empty pattern is dropped
	// rather than read as "allow everything".
	touches := in.Strings("touches")
	for _, pattern := range touches {
		if strings.TrimSpace(pattern) == "" {
			return errf(CodeBadArgs, "--touches needs a pattern").
				withHint(`wp add "<intent>" --invariant "<cmd>" --touches "auth/**" --touches "auth/*_test.go"`)
		}
	}

	id := uuid.NewV7()
	if _, err := s.ledger.Record(ledger.KindNodeAdded, id, ledger.NodeAdded{
		Intent:    intent,
		Invariant: invariant,
		Parents:   parents,
		Review:    in.Bool("review"),
		Alias:     alias,
		Touches:   touches,
	}); err != nil {
		return errf(CodeIO, "cannot record the node: %v", err)
	}

	// Re-read so the printed state is the state on disk, not the one assumed here.
	s, err = a.openStream(s.feature)
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeInternal, "the recorded node is not in the projection")
	}

	if a.json {
		return a.emit("add", map[string]any{
			"stream":  s.feature,
			"node":    nodeView(s, node),
			"parents": parentIDs(s, parents),
		})
	}
	fmt.Fprintf(a.stdout, "%s  %s\n", node.Short(), s.graph.Status(node))
	fmt.Fprintf(a.stdout, "  intent    %s\n", node.Intent)
	if node.Alias != "" {
		fmt.Fprintf(a.stdout, "  alias     %s\n", node.Alias)
	}
	fmt.Fprintf(a.stdout, "  invariant %s\n", node.Invariant)
	if len(node.Touches) > 0 {
		fmt.Fprintf(a.stdout, "  touches   %s\n", strings.Join(node.Touches, " "))
	}
	if len(parents) > 0 {
		fmt.Fprintf(a.stdout, "  after     %s\n", shortList(s, parents))
	}
	if node.Review {
		fmt.Fprint(a.stdout, "  review    required after a passing check\n")
	}
	fmt.Fprintf(a.stdout, "  uuid      %s\n", node.ID)
	if graph.Workable(s.graph.Status(node)) {
		fmt.Fprintf(a.stdout, "\nstart it with: wp start %s\n", handle(node))
	} else {
		fmt.Fprintf(a.stdout, "\nwaiting for: %s\n", unverifiedParents(s, node))
	}
	return nil
}

// cmdStatus prints the graph of the active stream.
// cmdStreamDrop deletes a stream journal that should never have existed.
//
// A stream is created by a branch name as much as by a decision: a checkout, a 'wp status' typed in
// a sandbox, a typo in --stream, and the repository has a journal beside the real one. The owner has
// no way to take it back, and an empty journal is not harmless — it is a plan nobody made that shows
// up in every listing from now on.
//
// So: a stream with no nodes is dropped, and what was removed is named. A stream that holds work is
// NOT: it is deleted node by node with 'wp rm', or it is merged and archived. Only --force overrides
// that, and --force says out loud how much it destroyed.
// cmdStreamArchive puts a stream away without merging it. This is the honest end of a plan that will
// never land: the hand-assembled release, the abandoned milestone, the journal left open while its
// content was committed by hand. Without it the only exits are a merge that refuses an unfinished
// graph, or deleting a file outside every rule wp has about history.
//
// The order is the one wp rm established, because it is the only order that cannot lose work:
// insure (refs/wp/survive plus WORK_SAVED), release the branch claim, write the last record, move
// the journal, and only then take the sandboxes and branches away.
func cmdStreamArchive(a *app, in *invocation, rest []string) error {
	if len(rest) > 1 {
		return errf(CodeBadArgs, "wp stream archive takes one feature name").
			withHint("wp stream archive <feature> [--reason <text>] [--yes]")
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	feature, err := a.resolveStream()
	if err != nil && len(rest) == 0 {
		return err
	}
	if len(rest) == 1 {
		feature = branchToStream(rest[0])
		if err := validFeature(feature); err != nil {
			return err
		}
	}
	s, err := a.openStream(feature)
	if err != nil {
		return err
	}
	if !s.exists {
		return errf(CodeNoStream, "no stream %q in this repository", feature).
			withHint("wp stream list shows what exists, active and archived")
	}
	if s.archived {
		return errf(CodeStreamExists, "stream %q is already archived", feature).
			withHint("its history is %s; wp reads archives with wp fsck and wp history", a.rel(s.path))
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q was merged: 'wp merge' archived its journal already", feature).
			withHint("nothing left to put away, and the archive is not a second copy of it")
	}
	// A session is an unfinished decision about the branch. Archiving over it would strand content
	// that the index is still holding, and the operator would lose the way back.
	if sess, serr := readSessionFile(a.layout(), feature); serr == nil && sess != nil {
		return errf(CodeState, "stream %q has an open merge session in phase %q", feature, sess.Phase).
			withHint("finish it with 'wp merge --continue' or take it back with 'wp merge --abort'")
	}

	nodes := s.graph.Nodes()
	var open, applied int
	for _, n := range nodes {
		if s.graph.Status(n) != graph.StatusVerified {
			open++
		}
	}
	applied = len(s.graph.MergedNodes())
	dryRun := in.Bool("dry-run")

	// Uncommitted sandbox work is the one loss this command must not take silently, and it is named
	// per file the way wp rm names it.
	var dirtyNodes []*graph.Node
	var dirtyFiles []string
	for _, n := range nodes {
		files, derr := sandboxDirt(a, ws, n)
		if derr != nil {
			return errf(CodeGit, "%v", derr)
		}
		if len(files) > 0 {
			dirtyNodes = append(dirtyNodes, n)
			dirtyFiles = append(dirtyFiles, handle(n)+":"+strings.Join(files, ","))
		}
	}
	if len(dirtyNodes) > 0 && !in.Bool("discard-work") && !dryRun {
		return errf(CodeState, "stream %q holds %d node(s) with uncommitted work: %s",
			feature, len(dirtyNodes), joinList(dirtyFiles)).
			withHint("commit it in the sandbox, or 'wp stream archive %s --discard-work' puts the stream "+
				"away and destroys that work with it", feature)
	}
	// Archiving shelves a plan that never landed. One word says the decision is the operator's, and
	// the refusal prints the counts that make the word meaningful.
	if !dryRun && !in.Bool("yes") {
		return errf(CodeState, "archiving %q puts away %d node(s) that no merge landed: %d open, %d applied",
			feature, len(nodes), open, applied).
			withHint("pass --yes to archive, or 'wp merge --partial' to land what is verified first")
	}

	l := a.layout()
	dest := l.archived(feature)
	claimBranch, _, _ := journalClaim(s.path)

	if dryRun {
		if a.json {
			return a.emit("stream archive", map[string]any{
				"stream": feature, "dry_run": true, "nodes": len(nodes), "open": open, "landed": applied,
				"archived": a.rel(dest), "released_claim": claimBranch,
				"uncommitted": dirtyNodes != nil && len(dirtyFiles) > 0, "discard_work": dirtyFiles,
				"next_command": "wp stream archive " + feature + " --yes",
			})
		}
		fmt.Fprintf(a.stdout, "would archive stream %q into %s\n", feature, a.rel(dest))
		fmt.Fprintf(a.stdout, "%d node(s): %d not verified, %d applied by an earlier assembly\n",
			len(nodes), open, applied)
		if claimBranch != "" {
			fmt.Fprintf(a.stdout, "would release its claim on branch %s\n", claimBranch)
		}
		if len(dirtyFiles) > 0 {
			fmt.Fprintf(a.stderr, "warning: uncommitted work would be destroyed: %s\n", joinList(dirtyFiles))
		}
		fmt.Fprint(a.stdout, "\nnothing was changed; run wp stream archive <feature> --yes to do it\n")
		return nil
	}

	// Insurance first: a record that cannot be written refuses the archive, because an uninsured
	// deletion is the loss this command exists to avoid.
	//
	// Nodes whose work already landed are not insured. An applied snapshot lives in the branch -
	// pinning it again would create a survival ref for work that cannot be lost, and the refs are
	// exactly what 'wp fsck' would later have to explain away. The insurance is for what would
	// otherwise become unreachable: the unlanded snapshots and the sandboxes.
	appliedIDs := map[string]bool{}
	for _, id := range s.graph.MergedNodes() {
		appliedIDs[id.String()] = true
	}
	var toInsure []*graph.Node
	skippedLanded := 0
	for _, n := range nodes {
		if appliedIDs[n.ID.String()] {
			skippedLanded++
			continue
		}
		toInsure = append(toInsure, n)
	}
	saved, err := insureNodes(a, s, ws, toInsure, "archive of")
	if err != nil {
		return err
	}
	if claimBranch != "" {
		if _, err := s.ledger.Record(ledger.KindStreamUnbound, uuid.Nil(),
			ledger.StreamUnbound{Branch: claimBranch, Reason: "wp stream archive"}); err != nil {
			return errf(CodeIO, "cannot release the claim on %s: %v", claimBranch, err)
		}
	}
	reason := in.String("reason")
	if _, err := s.ledger.Record(ledger.KindStreamArchived, uuid.Nil(),
		ledger.StreamArchived{Reason: reason, Nodes: len(nodes), Open: open, Applied: applied}); err != nil {
		return errf(CodeIO, "cannot record the archive of %q: %v", feature, err)
	}
	moved, err := s.ledger.Archive(l.archives())
	if err != nil {
		return errf(CodeIO, "cannot archive the journal of %q: %v", feature, err)
	}
	if lock := ledger.LockFile(s.path); lock != "" && fileExists(lock) {
		os.Remove(lock)
	}

	// The resources are disposable now that the snapshots are pinned: same rule as after a merge.
	var warnings []string
	for _, n := range nodes {
		// The graph remembers the resources a node had; after a merge or an earlier cleanup they are
		// simply not there. Saying so would be reporting a failure where nothing failed, so absence is
		// the normal case here and only a real error becomes a warning.
		if n.Worktree != "" {
			path := n.Worktree
			if !strings.HasPrefix(path, "/") {
				path = a.layout().worktree(feature, n.ID)
			}
			if dirExists(path) {
				if err := ws.RemoveWorktree(path); err != nil {
					warnings = append(warnings, err.Error())
				}
			}
		}
		if n.Branch != "" {
			if exists, berr := ws.BranchExists(n.Branch); berr == nil && !exists {
				continue
			}
			if err := ws.DeleteBranch(n.Branch, true); err != nil {
				warnings = append(warnings, err.Error())
			}
		}
	}

	if a.json {
		return a.emit("stream archive", map[string]any{
			"stream": feature, "archived": true, "dry_run": false, "path": a.rel(moved),
			"nodes": len(nodes), "open": open, "landed": applied,
			"released_claim": claimBranch, "saved": savedViews(saved), "warnings": warnings,
			"landed_uninsured": skippedLanded,
			"reason":           reason, "next_command": "git add " + a.rel(moved) + " && git commit",
		})
	}
	fmt.Fprintf(a.stdout, "archived stream %q into %s\n", feature, a.rel(moved))
	fmt.Fprintf(a.stdout, "%d node(s): %d not verified, %d applied earlier\n", len(nodes), open, applied)
	if claimBranch != "" {
		fmt.Fprintf(a.stdout, "released its claim on branch %s\n", claimBranch)
	}
	if skippedLanded > 0 {
		fmt.Fprintf(a.stdout, "%d node(s) already landed in the branch and are not insured again\n",
			skippedLanded)
	}
	for _, sv := range saved {
		fmt.Fprintf(a.stdout, "saved: %s -> %s at %s\n", sv.handle, sv.ref, shortCommit(sv.commit))
	}
	for _, w := range warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", w)
	}
	fmt.Fprintf(a.stderr, "\nthe journal is history now: git add %s && git commit\n", a.rel(moved))
	return nil
}

func cmdStreamDrop(a *app, in *invocation, rest []string) error {
	if len(rest) != 1 {
		return errf(CodeBadArgs, "wp stream drop needs exactly one feature name").
			withHint("wp stream drop <feature>, see wp stream list")
	}
	feature, err := validFeatureName(rest[0])
	if err != nil {
		return err
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	l := a.layout()
	branch, _ := ws.CurrentBranch()

	// A stream is dropped from the store, not from the working copy's selection: dropping the stream
	// you are standing in is exactly the case that must leave a readable state behind.
	target := l.stream(feature)
	archived := l.archived(feature)
	path := target
	kind := "journal"
	if !fileExists(path) {
		if fileExists(archived) {
			path, kind = archived, "archived journal"
		} else {
			if a.json {
				return a.emit("stream drop", map[string]any{
					"stream": feature, "dropped": false, "reason": "no such stream",
					"nodes": 0, "next_command": "wp stream list",
				})
			}
			fmt.Fprintf(a.stdout, "no stream %q to drop\n", feature)
			fmt.Fprintf(a.stdout, "nothing was removed\n")
			return nil
		}
	}

	s, serr := a.openStream(feature)
	nodes := 0
	if serr == nil {
		nodes = s.graph.Len()
	}
	if kind == "archived journal" && !in.Bool("force") {
		return errf(CodeState, "stream %q is merged and archived: %s holds its history", feature, path).
			withHint("an archived journal is the audit trail of a finished change; wp stream drop --force removes it anyway")
	}
	if nodes > 0 && !in.Bool("force") {
		return errf(CodeState, "stream %q holds %d node(s): wp stream drop refuses to delete planned work",
			feature, nodes).
			withHint("remove the nodes with 'wp rm <id>' (see 'wp rm --dry-run' for what depends on them), or merge the stream")
	}

	removed := []string{}
	// Read the claim before the file that holds it goes away: "did this branch just lose its
	// stream" is a fact the journal answers, and afterwards nothing is left to ask.
	holder, _ := a.claimFor(l, branch)

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errf(CodeIO, "cannot remove %s: %v", path, err)
	}
	removed = append(removed, a.rel(path))
	// The lock file belongs to the journal, not to the repository: leaving it behind is how a dropped
	// stream keeps showing up in 'ls' and in a snapshot.
	lock := ledger.LockFile(path)
	if lock != "" && fileExists(lock) {
		if err := os.Remove(lock); err == nil {
			removed = append(removed, a.rel(lock))
		}
	}

	// Nothing to un-select: the claim lived in the journal being removed. The report still says
	// whether this branch just lost its stream, because that is the fact the next command answers
	// differently - and it has to be read before the file that holds the answer is gone.
	unselected := holder == feature

	if a.json {
		return a.emit("stream drop", map[string]any{
			"stream": feature, "dropped": true, "kind": kind, "nodes": nodes,
			"forced": in.Bool("force"), "removed": removed, "unselected": unselected,
			"branch": branch, "next_command": "wp stream list",
		})
	}
	fmt.Fprintf(a.stdout, "dropped stream %q\n", feature)
	for _, path := range removed {
		fmt.Fprintf(a.stdout, "  removed %s\n", path)
	}
	if nodes > 0 {
		fmt.Fprintf(a.stderr, "warning: %d node(s) were deleted with it\n", nodes)
	}
	if unselected {
		fmt.Fprintf(a.stdout, "  it was the stream selected on %s\n", orEmpty(branch, "this branch"))
	}
	fmt.Fprintf(a.stdout, "next: wp stream list\n")
	return nil
}

// validFeatureName lifts the argument check out of the stream subcommands, which all take a name a
// file system has to accept.
func validFeatureName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if err := validFeature(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

func cmdStatus(a *app, in *invocation) error {
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	sorted, err := s.graph.TopoSort()
	if err != nil {
		return errf(CodeCycle, "%v", err)
	}

	// A stale contract is a real failure mode: the binary was upgraded under the repository and
	// the agent is still reading the old rules.
	outdated, staleNote := contractStatus(layout{root: a.root}.agents())

	// An empty stream on a branch nobody planned on is the quiet failure of this tool: the graph is
	// still here, under another name. The document carries it, the text warns about it.
	openStreams := a.openStreamsWhenMissing(s)

	if a.json {
		nodes := make([]map[string]any, 0, len(sorted))
		for _, n := range sorted {
			nodes = append(nodes, nodeView(s, n))
		}
		return a.emit("status", map[string]any{
			"stream":           s.feature,
			"stream_source":    a.streamSource,
			"stream_note":      a.streamNote,
			"branch":           a.branchName(),
			"journal":          a.rel(s.path),
			"exists":           s.exists,
			"archived":         s.archived,
			"merged":           s.graph.Merged(),
			"base_commit":      s.graph.BaseCommit(),
			"node_count":       len(sorted),
			"nodes":            nodes,
			"running":          runningNodes(s, time.Now()),
			"summary":          s.graph.Summary(),
			"counts":           s.graph.Counts(),
			"records":          mustCount(s),
			"workable":         workableNodes(s),
			"workable_handles": workableHandles(s),
			"needs_rebase":     driftNodes(s),
			"unfinished":       unfinishedNodes(s),
			"needs_human":      needsHuman(s),
			"blocked":          blockedNodes(s),
			// One object instead of five keys that could disagree: the applied set, the tree, the
			// measurement and the state of the landed work are one fact about the repository.
			"applied":           appliedView(a, s),
			"contract":          agentsRevision(),
			"contract_outdated": outdated,
			"open_streams":      openStreams,
			"next_command":      nextHint(s),
		})
	}
	if outdated {
		a.warnContract(staleNote)
	}
	a.warnOpenStreams(s.feature, openStreams)

	printStreamHeader(a.stdout, a, s)
	if !s.exists || len(sorted) == 0 {
		if s.archived {
			fmt.Fprint(a.stdout, "\nthe stream is finished\n")
			return nil
		}
		fmt.Fprint(a.stdout, "\nno nodes yet\nnext: wp add \"<intent>\" --invariant \"go test ./pkg -run TestX\"\n")
		return nil
	}
	fmt.Fprintln(a.stdout)
	for _, n := range sorted {
		printNode(a.stdout, s, n)
	}
	// A node can be green and still carry work the branch cannot take yet. Saying only VERIFIED
	// sent operators to 'wp merge' to discover it as a conflict, and saying STALE would have lied:
	// nothing about the requirement changed.
	if drift := s.graph.Drifted(); len(drift) > 0 {
		fmt.Fprintln(a.stdout)
		for _, n := range drift {
			fmt.Fprintf(a.stdout, "base drifted: %s (%s) from %s\n", handle(n), s.graph.Status(n),
				strings.Join(handlesOfIDs(s, s.graph.DriftedParents(n)), ", "))
		}
		fmt.Fprintf(a.stdout, "next: wp replay %s\n", handle(drift[0]))
	}
	// Why nothing else is offered. The rows above carry each node's own state; this section answers
	// the question a reader is actually asking when 'wp next' comes back with nothing: what is
	// holding the rest. It stays silent when nothing is held up, because a section that reports
	// "no problems" trains people to scan past sections.
	if !s.graph.Merged() {
		individual, waiting := blockedReport(s)
		if len(individual) > 0 || len(waiting) > 0 {
			fmt.Fprintln(a.stdout)
		}
		// One line per node for the reasons a person acts on individually.
		for _, row := range individual {
			fmt.Fprintf(a.stdout, "blocked: %s %s %s", row["handle"], row["status"], row["reason"])
			if cmd, _ := row["command"].(string); cmd != "" {
				fmt.Fprintf(a.stdout, "  next: %s", cmd)
			}
			fmt.Fprintln(a.stdout)
		}
		// One line for the shape of the plan.
		if len(waiting) > 0 {
			fmt.Fprintf(a.stdout, "blocked: %d node(s) waiting on parents, earliest: %s"+
				"  (the whole list is in --json)\n", len(waiting), waiting[0])
		}
	}
	human := needsHuman(s)
	if workable := s.graph.Workable(); len(workable) > 0 {
		if len(human) > 0 {
			fmt.Fprintln(a.stdout)
			for _, h := range human {
				fmt.Fprintf(a.stdout, "needs a human: %s (%s)\n", h.Handle, h.Reason)
			}
		}
		fmt.Fprintf(a.stdout, "\nworkable: %s\n", shortList(s, idsOf(workable)))
		fmt.Fprintf(a.stdout, "next: wp start %s\n", handle(workable[0]))
		return nil
	}
	if len(human) > 0 {
		fmt.Fprintln(a.stdout)
		for _, h := range human {
			fmt.Fprintf(a.stdout, "needs a human: %s (%s)\n", h.Handle, h.Reason)
		}
	}
	fmt.Fprintf(a.stdout, "\nnothing to work on: %s\n", lastReason(s))
	return nil
}

// mustCount reports how many records the journal holds.
func mustCount(s *streamState) int {
	if !s.exists {
		// There is no journal to count, and opening one to find out that it is empty would create
		// it: reading a planned stream leaves nothing behind.
		return 0
	}
	n, err := s.ledger.Count()
	if err != nil {
		return -1
	}
	return n
}

// appliedHandles names the nodes whose snapshots this stream has assembled, in merge order, for
// the machine contract. Removed nodes appear too: the set describes the branch, not the graph.
func appliedHandles(s *streamState) []string {
	out := make([]string, 0, len(s.graph.MergedNodes()))
	for _, id := range s.graph.MergedNodes() {
		out = append(out, graph.Short(id))
	}
	return out
}

// cmdLink rewires the dependencies of one node without touching anything it holds. The whole reason
// the command exists is the failure it replaces: two siblings planned in parallel turn out to touch
// the same files, and the only way to fix the shape of the graph used to be wp rm --force plus
// recreating the nodes - which destroys the snapshots, the journal history and the attempt budget of
// work that is already done. A rewire is one record, NODE_RELINKED, and the node reads the same
// afterwards: same handle, same intent, same snapshot.
func cmdLink(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp link takes exactly one node id").
			withHint("wp link <id> --after <parent> [--drop <parent>]")
	}
	adds := in.Strings("after")
	drops := in.Strings("drop")
	if len(adds) == 0 && len(drops) == 0 {
		return errf(CodeBadArgs, "wp link needs --after or --drop").
			withHint("wp link <id> --after <parent> adds a dependency, --drop <parent> removes one")
	}
	s, err := a.ensureStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature).
			withHint("its journal is history now (%s); wp never rewrites a merged stream", a.rel(s.path))
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}

	addIDs, err := s.resolveIDs(adds...)
	if err != nil {
		return err
	}
	dropIDs, err := s.resolveIDs(drops...)
	if err != nil {
		return err
	}

	// The shape of the new edge list is checked before anything is recorded. A node cannot depend on
	// itself or on anything below it: either is a cycle, and a cycle in the plan is a plan that can
	// never run.
	for _, p := range addIDs {
		if p == id {
			return errf(CodeCycle, "node %s cannot depend on itself", handle(node))
		}
		parent, ok := s.graph.Get(p)
		if !ok {
			continue
		}
		for _, above := range s.graph.Ancestors(parent) {
			if above.ID == id {
				return errf(CodeCycle, "node %s already sits above %s: linking it would close a cycle",
					handle(node), handle(parent)).
					withHint("wp graph shows the tree; a dependency has to come from above, not from below")
			}
		}
	}
	keep := make(map[uuid.UUID]bool, len(node.Parents))
	for _, p := range node.Parents {
		if !containsID(dropIDs, p) {
			keep[p] = true
		}
	}
	missing := 0
	for _, d := range dropIDs {
		if !keep[d] && !containsID(node.Parents, d) {
			missing++
		}
	}
	if missing > 0 {
		return errf(CodeState, "%d of the --drop node(s) is not a parent of %s", missing, handle(node)).
			withHint("wp graph <id> shows what %s depends on; --drop only takes away an existing edge",
				handle(node))
	}
	newParents := make([]uuid.UUID, 0, len(node.Parents)+len(addIDs))
	for _, p := range node.Parents {
		if keep[p] && !slices.Contains(newParents, p) {
			newParents = append(newParents, p)
		}
	}
	for _, p := range addIDs {
		if !slices.Contains(newParents, p) {
			newParents = append(newParents, p)
		}
	}
	if slices.Equal(newParents, node.Parents) {
		return errf(CodeState, "the edge set of %s does not change", handle(node)).
			withHint("wp graph shows the current edges")
	}

	if _, err := s.ledger.Record(ledger.KindNodeRelinked, id, ledger.NodeRelinked{Parents: newParents}); err != nil {
		return errf(CodeIO, "cannot record the rewire: %v", err)
	}
	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	updated, _ := after.graph.Get(id)

	if a.json {
		return a.emit("link", map[string]any{
			"stream": s.feature, "node": nodeView(after, updated),
			"added": parentIDs(after, addIDs), "dropped": parentIDs(after, dropIDs),
			"next_command": "wp next",
		})
	}
	fmt.Fprintln(a.stdout, nodeRow(after, updated))
	if drifted := after.graph.DriftedParents(updated); len(drifted) > 0 {
		fmt.Fprintf(a.stdout, "the new base moved the node: replay it with wp replay %s\n", handle(updated))
	} else {
		fmt.Fprintln(a.stdout, "next: wp next")
	}
	return nil
}

// cmdPick closes a fork family: the named node is the winner, its siblings in the family are
// retired, and the children of the losers move to the winner. The order per loser is the honest
// one - insurance first (WORK_SAVED and a wp/survive ref, when the loser holds work), then the
// children relinked onto the winner, then the retirement itself (NODE_DISCARDED). A failure at any
// step refuses the pick: nothing is retired halfway.
func cmdPick(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp pick takes exactly one node id").
			withHint("wp pick <winner>: elect the fork that answers the step, retire the rest")
	}
	s, err := a.ensureStream()
	if err != nil {
		return err
	}
	if s.graph.Merged() {
		return errf(CodeMerged, "stream %q is already merged", s.feature).
			withHint("its journal is history now (%s); wp never rewrites a merged stream", a.rel(layout{root: a.root}.archived(s.feature)))
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	winner, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}
	if winner.ForkedFrom == uuid.Nil() {
		return errf(CodeState, "wp pick elects among forks, and %s is not one", handle(winner)).
			withHint("wp fork <id> \"<hypothesis>\" creates the siblings this command chooses between")
	}
	if s.graph.Status(winner) != graph.StatusVerified {
		return errf(CodeState, "winner %s must be verified before the family is closed", handle(winner)).
			withHint("wp verify %s first: a pick retires work, and unproved work is not a hypothesis yet", handle(winner))
	}
	family := s.graph.ForkRoot(winner)
	var losers []*graph.Node
	for _, v := range s.graph.Variants(winner) {
		if v.ID == winner.ID || v.ID == family.ID {
			continue
		}
		losers = append(losers, v)
	}
	if len(losers) == 0 {
		return errf(CodeState, "there is nothing to pick: %s has no competing fork in its family", handle(winner)).
			withHint("wp fork <id> \"<hypothesis>\" creates the siblings; the family root is %s", handle(family))
	}

	type retired struct{ handle, ref string }
	var out []retired
	for _, loser := range losers {
		// The insurance comes first and a failure to write it refuses the pick: the work of a
		// retired hypothesis is committed to a ref before the node leaves, so a pick that went
		// wrong can be answered with a ref instead of an apology.
		ref := ""
		dirt, derr := sandboxDirt(a, ws, loser)
		if derr != nil {
			return errf(CodeIO, "cannot read the sandbox of %s: %v", handle(loser), derr)
		}
		holdsWork := loser.Commit != "" || len(dirt) > 0 ||
			loser.Status == graph.StatusRunning || loser.Status == graph.StatusHealing
		if holdsWork {
			r := "refs/wp/survive/" + s.feature + "/" + handle(loser)
			var commit string
			switch {
			case loser.Worktree != "" && dirExists(a.sandboxPath(loser)):
				commit, err = ws.SaveSandbox(a.sandboxPath(loser), r)
			case loser.Commit != "":
				err = ws.PinCommit(loser.Commit, r)
				commit = loser.Commit
			}
			if err != nil {
				return errf(CodeIO, "cannot insure the work of %s before retiring it: %v", handle(loser), err).
					withHint("the pick was refused, not skipped: nothing was retired")
			}
			if _, err := s.ledger.Record(ledger.KindWorkSaved, loser.ID, ledger.WorkSaved{
				Ref: r, Commit: commit, Reason: "retirement of " + handle(loser)}); err != nil {
				return errf(CodeIO, "cannot record the insurance of %s: %v", handle(loser), err).
					withHint("the pick was refused: the journal could not carry the insurance record")
			}
			ref = r
		}
		// The children move to the winner before the loser leaves: a relink is the edge rewrite
		// wp link does, and the node keeps its snapshot and history.
		children := s.graph.Children(loser)
		childIDs := make([]uuid.UUID, 0, len(children))
		for _, child := range children {
			childIDs = append(childIDs, child.ID)
			newParents := make([]uuid.UUID, 0, len(child.Parents)+1)
			for _, p := range child.Parents {
				if p != loser.ID {
					newParents = append(newParents, p)
				}
			}
			if !containsID(newParents, winner.ID) {
				newParents = append(newParents, winner.ID)
			}
			if _, err := s.ledger.Record(ledger.KindNodeRelinked, child.ID,
				ledger.NodeRelinked{Parents: newParents}); err != nil {
				return errf(CodeIO, "cannot relink %s onto %s: %v", handle(child), handle(winner), err).
					withHint("the pick was refused, not skipped: the family is as it was")
			}
		}
		if _, err := s.ledger.Record(ledger.KindNodeDiscarded, loser.ID, ledger.NodeDiscarded{
			Winner: &winner.ID, Ref: ref, Children: childIDs,
			Reason: "superseded by " + handle(winner)}); err != nil {
			return errf(CodeIO, "cannot record the retirement of %s: %v", handle(loser), err).
				withHint("the pick was refused: the journal could not carry the retirement record")
		}
		out = append(out, retired{handle(loser), ref})
	}

	if a.json {
		discarded := make([]map[string]any, 0, len(out))
		for _, r := range out {
			discarded = append(discarded, map[string]any{"handle": r.handle, "saved": r.ref})
		}
		return a.emit("pick", map[string]any{
			"stream": s.feature, "winner": handle(winner), "family": handle(family),
			"discarded": discarded, "next_command": "wp next",
		})
	}
	fmt.Fprintf(a.stdout, "picked %s; family %s closed\n", handle(winner), handle(family))
	for _, r := range out {
		line := fmt.Sprintf("retired %s (superseded by %s)", r.handle, handle(winner))
		if r.ref != "" {
			line += fmt.Sprintf(", work saved at %s", r.ref)
		}
		fmt.Fprintln(a.stdout, line)
	}
	fmt.Fprintln(a.stdout, "next: wp next")
	return nil
}
