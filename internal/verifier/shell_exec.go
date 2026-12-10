package verifier

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Shell runs invariants through the system shell, which is what makes a node invariant an
// ordinary shell command: the same line an agent or a human would type by hand.
type Shell struct {
	// Bin is the shell executable; empty means /bin/sh.
	Bin string
	// WaitDelay bounds how long the runner waits for output pipes after the process is
	// stopped, so a daemonised grandchild cannot hold wp open.
	WaitDelay time.Duration
}

var _ Executor = Shell{}

// Run starts the script and captures its combined output.
func (s Shell) Run(ctx context.Context, dir string, env []string, script string, mirror io.Writer) RawResult {
	bin := s.Bin
	if bin == "" {
		bin = "/bin/sh"
	}
	cmd := exec.CommandContext(ctx, bin, "-c", script)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), env...)
	// Invariants spawn toolchains: go test, compilers, formatters. Stopping only the shell
	// would leave them running and writing, so the child becomes a process group leader and
	// the whole group is signalled on timeout or cancellation.
	startNewProcessGroup(cmd)
	cmd.Cancel = func() error { return stopProcessGroup(cmd.Process) }
	delay := s.WaitDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	cmd.WaitDelay = delay

	rec := &tee{mirror: mirror}
	cmd.Stdout = rec
	cmd.Stderr = rec

	err := cmd.Run()
	out := rec.String()

	res := RawResult{Output: out, ExitCode: 0}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitCode()
		if ctx.Err() != nil {
			res.TimedOut = true
		}
	case err != nil:
		res.ExitCode = -1
		res.Err = err
		if ctx.Err() != nil {
			res.TimedOut = true
		}
	default:
		// A killed-by-signal process reports through ExitError above; a context that
		// expired exactly as the command exited still counts as a timeout.
		if ctx.Err() != nil {
			res.TimedOut = true
		}
	}
	return res
}

// tee collects the captured output and optionally forwards it live.
type tee struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	mirror io.Writer
}

func (t *tee) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if t.mirror != nil {
		// Mirroring is best effort: a closed stderr must not fail the invariant.
		_, _ = t.mirror.Write(p)
	}
	return len(p), nil
}

func (t *tee) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}
