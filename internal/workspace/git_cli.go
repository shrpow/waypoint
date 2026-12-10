package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// CLIGit runs git through the command line. It is the only implementation of Git
// in the program, and the only place os/exec is used for git.
type CLIGit struct {
	// Bin is the git executable; empty means "git" from PATH.
	Bin string
	// Env extends the environment of every call.
	Env []string
}

var _ Git = CLIGit{}

// GitError describes a failed git invocation.
type GitError struct {
	Args   []string
	Code   int
	Stderr string
}

func (e *GitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("git %s: %s", strings.Join(e.Args, " "), msg)
}

// Run executes git and returns both streams. The error is a *GitError when git
// exits non-zero; the Result is still usable in that case.
func (g CLIGit) Run(env []string, dir string, args ...string) (Result, error) {
	bin := g.Bin
	if bin == "" {
		bin = "git"
	}
	cmd := exec.Command(bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = cmd.Environ()
	if len(g.Env) > 0 {
		cmd.Env = append(cmd.Env, g.Env...)
	}
	if len(env) > 0 {
		cmd.Env = append(cmd.Env, env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		res.Code = exit.ExitCode()
		return res, &GitError{Args: args, Code: res.Code, Stderr: res.Stderr}
	}
	if err != nil {
		res.Code = -1
		return res, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return res, nil
}
