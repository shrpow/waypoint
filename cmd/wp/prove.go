package main

import (
	"fmt"
	"waypoint/internal/ledger"
	"waypoint/internal/verifier"
)

// cmdCheck runs the invariant of a node where the work lives and changes nothing else.
//
// Iterating inside a sandbox used to cost a snapshot and an attempt: 'wp verify' is the command that
// records proof, so every "let me just see whether it passes" also moved the node's state, spent
// budget and re-dated the snapshot the reviewer reads. The result was that agents stopped checking
// and started guessing. 'wp check' is the run without the consequence - and it still leaves a
// record, because a proof nobody can see ever happened is not a proof.
func proveInvariant(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp verify --dry-run needs exactly one node id").
			withHint("wp verify <id> --dry-run, see wp next")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if _, err := a.repo(); err != nil {
		return err
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}
	worktree, err := a.sandboxOf(node)
	if err != nil {
		return err
	}
	// The run speaks about the sandbox as it stands. Naming the snapshot it sits on makes the
	// record useful later: it says which state was proved, not merely that something was.
	head, err := a.ws.HeadAt(worktree)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}

	inv := verifier.Invariant{
		Stream:   s.feature,
		Node:     id,
		Branch:   node.Branch,
		Worktree: worktree,
		Command:  node.Invariant,
		Timeout:  in.Duration("timeout", verifier.DefaultTimeout),
		// The project's env file reaches this path too. 'wp verify --dry-run' is the run an agent
		// iterates with, and the two proof paths look at the same sandbox: an invariant that reads
		// configuration from the environment must not come out green here and red under 'wp verify',
		// or the other way round - either disagreement is a failure that belongs to the tool, not
		// to the node.
		ExtraEnv: a.invariantEnv(),
	}
	if !a.json {
		inv.Mirror = a.stderr
	}
	res, err := verifier.New(verifier.Shell{}).Run(inv)
	if err != nil {
		return errf(CodeState, "%v", err)
	}

	log := ""
	if res.Failed() {
		log = failureLog(res)
	}
	rec, err := s.ledger.Record(ledger.KindCheckRan, id, ledger.CheckRan{
		Cmd: node.Invariant, Passed: res.Passed(), ExitCode: res.ExitCode,
		DurationMS: res.Duration.Milliseconds(), TimedOut: res.Class == verifier.TimedOut,
		Commit: head, Log: ledger.CapLog(log)})
	if err != nil {
		return errf(CodeIO, "the check ran but the journal rejected the record: %v", err)
	}

	// The state is read back rather than assumed: the point of the command is that the node has not
	// moved, and the journal is the authority on that.
	after, err := a.openStream(s.feature)
	if err != nil {
		return err
	}
	current, _ := after.graph.Get(id)
	status := after.graph.Status(current)
	failed := res.Failed()

	if a.json {
		doc := map[string]any{
			"command": "verify", "dry_run": true,
			"stream":        s.feature,
			"node":          nodeView(after, current),
			"passed":        !failed,
			"status":        string(status),
			"attempts":      current.Attempts,
			"attempts_left": attemptsLeft(current),
			"snapshot":      head,
			"record":        rec.Seq,
			"check":         checkDocument(res, log),
			"next_command":  nextFor(after, current),
		}
		if failed {
			_ = a.emit("verify", doc)
			return errf(CodeCheckFailed, "node %s invariant failed: %s", handle(node), res.Class).
				withHint("fix it in %s, then wp verify %s --dry-run again; wp verify %s is what records proof",
					a.rel(worktree), handle(node), handle(node)).
				withNote("status %s, attempts left %d", status, attemptsLeft(current))
		}
		return a.emit("verify", doc)
	}

	// res.Summary() already carries the duration; this line adds only the handle it belongs to.
	fmt.Fprintf(a.stdout, "%s  %s\n", handle(node), res.Summary())
	if failed {
		fmt.Fprintf(a.stderr, "output tail:\n%s\n", indent(res.Tail(6)))
		fmt.Fprintf(a.stderr, "state: status %s, attempts left %d, nothing was snapshotted\n",
			status, attemptsLeft(current))
		return errf(CodeCheckFailed, "node %s invariant failed: %s", handle(node), res.Class).
			withHint("fix it in %s, then wp verify %s --dry-run again; wp verify %s is what records proof",
				a.rel(worktree), handle(node), handle(node))
	}
	fmt.Fprintf(a.stderr, "the invariant passed against the sandbox; no snapshot was taken, "+
		"no attempt was spent: wp verify %s records it\n", handle(node))
	return nil
}
