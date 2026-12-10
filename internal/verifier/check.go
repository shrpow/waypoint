// Package verifier runs the invariant of a node and reports what happened.
//
// It is deliberately thin about policy: it classifies one execution (passed, failed,
// timed out, could not run) and nothing else. Whether a failed attempt means HEALING or
// BLOCKED is a consequence of the journal and belongs to the graph context, which owns
// MaxAttempts. Keeping the budget in one place means a check runner cannot disagree with
// the state machine about how many retries are left.
//
// Like every other internal context it imports no sibling package: the CLI wires it to a
// worktree and records the outcome.
package verifier

import (
	"fmt"
	"io"
	"strings"
	"time"
	"uuid"
)

// DefaultTimeout bounds an invariant run. A hanging test binary or an accidental
// infinite loop must not hold a node open forever.
const DefaultTimeout = 600 * time.Second

// Invariant describes one check to run inside a node sandbox.
type Invariant struct {
	// Stream is the feature name, exported as WAYPOINT_STREAM.
	Stream string
	// Node is the node id, exported as WAYPOINT_NODE in full uuid form.
	Node uuid.UUID
	// Branch is the temporary branch of the sandbox, exported as WAYPOINT_BRANCH.
	Branch string
	// Worktree is the absolute sandbox path; it is the working directory of the
	// command and is exported as WAYPOINT_WORKTREE.
	Worktree string
	// Command is the shell script of the invariant, run by "sh -c".
	Command string
	// Timeout bounds the run; zero selects DefaultTimeout.
	Timeout time.Duration
	// Mirror receives the command output live, which is what a human watching
	// 'wp verify' needs; JSON callers leave it unset and read Result.Output.
	Mirror io.Writer
	// ExtraEnv names further variables to add to the process, on top of the ones below: a project's
	// env file reaches an invariant this way. The caller keeps the real environment, so it must
	// filter out any key the environment already defines before putting a pair here.
	ExtraEnv []string
}

// Env returns the environment wp adds to every invariant, so a check can name the node
// it belongs to without parsing the shell command. The project's own overlay comes last; the
// executor appends this list to the inherited environment.
func (inv Invariant) Env() []string {
	return append([]string{
		"WAYPOINT_STREAM=" + inv.Stream,
		"WAYPOINT_NODE=" + inv.Node.String(),
		"WAYPOINT_BRANCH=" + inv.Branch,
		"WAYPOINT_WORKTREE=" + inv.Worktree,
	}, inv.ExtraEnv...)
}

// TimeoutOr is the effective bound of the run.
func (inv Invariant) TimeoutOr() time.Duration {
	if inv.Timeout <= 0 {
		return DefaultTimeout
	}
	return inv.Timeout
}

// Class names the outcome kind of a run.
type Class int

const (
	// Passed means the command exited 0.
	Passed Class = iota
	// Failed means the command exited non-zero: the invariant is not satisfied.
	Failed
	// TimedOut means the bound was hit and the process group was killed.
	TimedOut
	// NotRun means the command could not start at all.
	NotRun
)

func (c Class) String() string {
	switch c {
	case Passed:
		return "passed"
	case Failed:
		return "failed"
	case TimedOut:
		return "timed_out"
	case NotRun:
		return "not_run"
	default:
		return "unknown"
	}
}

// Result is the outcome of one invariant run.
type Result struct {
	Class    Class
	ExitCode int
	Duration time.Duration
	Output   string // stdout and stderr, interleaved, capped by the executor
	Command  string
	// Worktree is the directory the command ran in, recorded so a silent failure can still be
	// located: see Log.
	Worktree   string
	ErrMessage string
}

// Log is the text wp stores as a node's failure log: the captured output, or - when the invariant
// said nothing at all - the facts that make the silence actionable. "(no output; exit code 1)" on
// its own tells an agent that something failed and nothing about what: not the command it should
// re-run by hand, not the directory whose state it should look at. So the empty case records the run
// itself instead of pretending the emptiness is information.
func (r Result) Log() string {
	body := strings.TrimRight(r.Output, "\n")
	if body == "" {
		switch r.Class {
		case TimedOut:
			body = "(no output before the deadline)"
		case NotRun:
			body = "(the invariant could not be started)"
		default:
			body = fmt.Sprintf("(no output; exit code %d)", r.ExitCode)
		}
		if r.Command == "" {
			return body
		}
		line := "$ " + r.Command
		if r.Worktree != "" {
			line += "\n  in " + r.Worktree
		}
		return line + "\n" + body
	}
	return body
}

// Passed reports green. Only an actual exit 0 counts: a killed or unstarted command never
// verifies a node.
func (r Result) Passed() bool { return r.Class == Passed }

// Failed reports red for any reason, which is what 'wp verify' turns into a CHECK_FAILED
// record and an exit code 2.
func (r Result) Failed() bool { return !r.Passed() }

// Summary is the one-line status for humans, e.g. "FAIL exit 1 in 3.4s".
func (r Result) Summary() string {
	switch r.Class {
	case Passed:
		return fmt.Sprintf("PASS in %s", r.Round())
	case TimedOut:
		return fmt.Sprintf("TIMEOUT after %s", r.Round())
	case NotRun:
		return "NOT RUN " + r.ErrMessage
	default:
		return fmt.Sprintf("FAIL exit %d in %s", r.ExitCode, r.Round())
	}
}

// Round formats the duration compactly for output.
func (r Result) Round() string {
	return r.Duration.Round(10 * time.Millisecond).String()
}

// Tail returns the last non-empty lines of the output, for compact display.
func (r Result) Tail(lines int) string {
	all := strings.Split(strings.TrimRight(r.Output, "\n"), "\n")
	var kept []string
	for i := len(all) - 1; i >= 0 && len(kept) < lines; i-- {
		if strings.TrimSpace(all[i]) == "" {
			continue
		}
		kept = append([]string{all[i]}, kept...)
	}
	return strings.Join(kept, "\n")
}
