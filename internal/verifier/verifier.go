package verifier

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// MaxOutputBytes bounds the captured command output. The journal stores the same amount for
// a failing check, and the two limits are asserted equal by a CLI test: an agent must get
// as much of the failure as was written down.
const MaxOutputBytes = 32 << 10

// Executor runs one shell script. It is declared here, where it is used, so the verifier
// has no dependency on how commands are spawned.
type Executor interface {
	// Run starts script through the shell with dir as the working directory and env as
	// the environment overlay. It streams the combined output to mirror, honours ctx, and
	// reports the outcome without classifying it.
	Run(ctx context.Context, dir string, env []string, script string, mirror io.Writer) RawResult
}

// RawResult is the unclassified outcome of an execution.
type RawResult struct {
	// ExitCode is the command status; -1 when the process never started.
	ExitCode int
	// TimedOut is true when the context deadline stopped the run.
	TimedOut bool
	// Output is the captured stdout and stderr, interleaved.
	Output string
	// Err is set when the process could not be started at all.
	Err error
}

// Verifier executes node invariants. It owns the output cap and the classification, not the
// retry budget: HEALING and BLOCKED follow from how many attempts the journal already holds.
type Verifier struct {
	exec Executor
}

// New binds a verifier to an executor.
func New(exec Executor) *Verifier {
	if exec == nil {
		exec = Shell{}
	}
	return &Verifier{exec: exec}
}

// Run executes the invariant of a node and returns the classified result. The error is
// reserved for "the check could not even be attempted" cases: a missing sandbox, an empty
// command. A failing invariant is a Result, not an error.
func (v *Verifier) Run(inv Invariant) (Result, error) {
	if strings.TrimSpace(inv.Command) == "" {
		return Result{}, fmt.Errorf("verifier: node %s has no invariant command", inv.Node)
	}
	if inv.Worktree == "" {
		return Result{}, fmt.Errorf("verifier: no sandbox to run in")
	}
	info, err := os.Stat(inv.Worktree)
	if err != nil || !info.IsDir() {
		return Result{}, fmt.Errorf("verifier: sandbox %s is missing", inv.Worktree)
	}

	ctx, cancel := context.WithTimeout(context.Background(), inv.TimeoutOr())
	defer cancel()

	started := time.Now()
	raw := v.exec.Run(ctx, inv.Worktree, inv.Env(), inv.Command, inv.Mirror)
	res := Evaluate(raw, time.Since(started), inv.Command)
	// The directory is part of the record, not of the classification: a silent failure is only
	// actionable if a reader knows which tree was being tested.
	res.Worktree = inv.Worktree
	return res, nil
}

// Evaluate classifies a finished execution.
func Evaluate(raw RawResult, duration time.Duration, command string) Result {
	out := raw.Output
	if len(out) > MaxOutputBytes {
		out = CapOutput(out)
	}
	res := Result{
		Command:  command,
		Duration: duration,
		ExitCode: raw.ExitCode,
		Output:   out,
	}
	switch {
	case raw.Err != nil && raw.ExitCode < 0:
		res.Class = NotRun
		res.ErrMessage = raw.Err.Error()
	case raw.TimedOut:
		res.Class = TimedOut
	case raw.ExitCode == 0:
		res.Class = Passed
	default:
		res.Class = Failed
	}
	return res
}

// CapOutput keeps the tail of the output within MaxOutputBytes, which is the part that
// explains a failure, and states how much was dropped.
func CapOutput(s string) string {
	if len(s) <= MaxOutputBytes {
		return s
	}
	dropped := len(s) - MaxOutputBytes
	tail := s[dropped:]
	for len(tail) > 0 && tail[0]&0xC0 == 0x80 {
		tail = tail[1:]
	}
	return fmt.Sprintf("[output truncated: %d of %d bytes omitted from the start]\n%s",
		dropped, len(s), strings.ToValidUTF8(tail, ""))
}
