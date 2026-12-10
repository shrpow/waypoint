package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"waypoint/internal/ledger"
)

// The harness is one environment — a throwaway git repository with one commit, the shape wp
// expects to be used in — and two ways to drive it. newInProcHarness calls the entry point in
// the test process, which keeps the renderers and the error mapping under test coverage;
// newBinaryHarness builds the executable and runs it, because the CLI contract (argument
// positions, exit codes, --json shapes, journal files) is what agents depend on. The
// environment and the assertion helpers read the same either way, so a scenario and the
// contract test over it describe the same run; TestCLIDrivenByBinary pins the two drivers
// together.

type harness struct {
	dir string
	t   *testing.T
	bin string // the built wp executable; empty drives the in-process entry point
}

// newGitSandbox prepares the environment both drivers work in: a throwaway repository with one
// commit on main. The seeded file is arbitrary — tests write their own trees — it only has to
// exist so the base commit is a commit.
func newGitSandbox(t *testing.T) *harness {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	h := &harness{dir: t.TempDir(), t: t}
	h.git("init", "-q", "-b", "main", h.dir)
	if err := os.WriteFile(filepath.Join(h.dir, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h.git("add", "a.go")
	h.git("commit", "-qm", "base")
	return h
}

// newInProcHarness drives the in-process entry point: one process, no binary to build.
func newInProcHarness(t *testing.T) *harness {
	t.Helper()
	return newGitSandbox(t)
}

// newBinaryHarness drives the built executable, the way an agent meets the CLI.
func newBinaryHarness(t *testing.T) *harness {
	t.Helper()
	h := newGitSandbox(t)
	h.bin = binary(t)
	return h
}

var (
	binOnce sync.Once
	binPath string
	binErr  error
)

func binary(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		dir, err := os.MkdirTemp("", "wp-bin")
		if err != nil {
			binErr = err
			return
		}
		binPath = filepath.Join(dir, "wp")
		cmd := exec.Command("go", "build", "-o", binPath, ".")
		out, err := cmd.CombinedOutput()
		if err != nil {
			binErr = fmt.Errorf("go build ./cmd/wp: %v\n%s", err, out)
		}
	})
	if binErr != nil {
		t.Fatalf("building the CLI failed: %v", binErr)
	}
	return binPath
}

// wp drives wp once in the harness repository and reports what it printed. This is the one
// place the two drivers differ; every assertion below reads the same shape either way.
func (h *harness) wp(args ...string) outcome {
	h.t.Helper()
	if h.bin != "" {
		return runIn(h.dir, nil, h.bin, args...).exec(h.t)
	}
	var stdout, stderr bytes.Buffer
	return outcome{code: run(args, &stdout, &stderr, h.dir), stdout: stdout.String(), stderr: stderr.String()}
}

// run unwraps wp into the three values most assertions destructure.
func (h *harness) run(args ...string) (int, string, string) {
	h.t.Helper()
	out := h.wp(args...)
	return out.code, out.stdout, out.stderr
}

// ok runs wp and fails the test unless it exits 0.
func (h *harness) ok(args ...string) string {
	h.t.Helper()
	code, stdout, stderr := h.run(args...)
	if code != exitOK {
		h.t.Fatalf("wp %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
	}
	return stdout
}

// json runs wp and decodes the document it printed.
func (h *harness) json(args ...string) map[string]any {
	h.t.Helper()
	out := h.ok(args...)
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		h.t.Fatalf("wp %v did not print JSON: %v\n%s", args, err, out)
	}
	return doc
}

// journal opens a stream's journal the way a reader outside wp would: through the ledger.
func (h *harness) journal(feature string) *ledger.Ledger {
	h.t.Helper()
	path := filepath.Join(h.dir, ".waypoint", "streams", feature+".jsonl")
	return ledger.New(feature, path, ledger.NewJSONL(path))
}

// git runs git in the harness repository, the way the tests set their own stage.
func (h *harness) git(args ...string) string {
	h.t.Helper()
	out, err := runIn(h.dir, nil, "git", args...).combined(h.t)
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (h *harness) branch(name string) {
	h.t.Helper()
	h.git("checkout", "-q", "-b", name)
}

type shellCall struct {
	dir  string
	env  []string
	args []string
}

func runIn(dir string, env []string, name string, args ...string) shellCall {
	return shellCall{dir: dir, env: env, args: append([]string{name}, args...)}
}

type outcome struct {
	code   int
	stdout string
	stderr string
}

// combined returns everything the command printed, with a non-zero exit reported as an error -
// otherwise every Fatalf under a runner that calls it is a dead check.
func (c shellCall) combined(t *testing.T) (string, error) {
	t.Helper()
	out := c.exec(t)
	if out.code != 0 {
		return out.stdout + out.stderr, fmt.Errorf("exit %d", out.code)
	}
	return out.stdout + out.stderr, nil
}

func (c shellCall) exec(t *testing.T) outcome {
	t.Helper()
	cmd := exec.Command(c.args[0], c.args[1:]...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=wp test", "GIT_AUTHOR_EMAIL=wp@example.invalid",
		"GIT_COMMITTER_NAME=wp test", "GIT_COMMITTER_EMAIL=wp@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	cmd.Env = append(cmd.Env, c.env...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run %v: %v", c.args, err)
	}
	code := 0
	if exit != nil {
		code = exit.ExitCode()
	}
	return outcome{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func (o outcome) mustOK(t *testing.T) string {
	t.Helper()
	if o.code != exitOK {
		t.Fatalf("exit code %d, want 0\nstdout:\n%s\nstderr:\n%s", o.code, o.stdout, o.stderr)
	}
	return o.stdout
}

func (o outcome) mustFail(t *testing.T, wantCode int) string {
	t.Helper()
	if o.code == exitOK {
		t.Fatalf("expected a failure, got success\nstdout:\n%s", o.stdout)
	}
	if wantCode != 0 && o.code != wantCode {
		t.Fatalf("exit code %d, want %d\nstderr:\n%s", o.code, wantCode, o.stderr)
	}
	return o.stderr
}

func (o outcome) decoded(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(o.stdout), &out); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, o.stdout)
	}
	return out
}

// decodedError reads the JSON failure object wp writes on stderr with --json.
func (o outcome) decodedError(t *testing.T) map[string]any {
	t.Helper()
	for _, line := range strings.Split(o.stderr, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(line), &out); err == nil {
			return out
		}
	}
	t.Fatalf("no JSON error object on stderr:\n%s", o.stderr)
	return nil
}

func errorCode(t *testing.T, object map[string]any) string {
	t.Helper()
	errValue, ok := object["error"].(map[string]any)
	if !ok {
		t.Fatalf("error object missing: %v", object)
	}
	code, _ := errValue["code"].(string)
	return code
}

// statusNodes reads the node list out of a wp status --json document. The array lives under
// "nodes" and its length under "node_count", so a caller never mistakes one for the other.
func statusNodes(t *testing.T, object map[string]any) []map[string]any {
	t.Helper()
	raw, ok := object["nodes"].([]any)
	if !ok {
		t.Fatalf("status JSON has no nodes array: %v", object)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}
