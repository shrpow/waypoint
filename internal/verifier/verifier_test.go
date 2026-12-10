package verifier

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"uuid"
)

func sandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "code.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return dir
}

func invariant(dir string, script string) Invariant {
	return Invariant{
		Stream:   "feat-auth",
		Node:     uuid.MustParse("01a23e00-1111-7a2b-9c01-000000f00ed1"),
		Branch:   "wp/feat-auth/00f00ed1",
		Worktree: dir,
		Command:  script,
		Timeout:  20 * time.Second,
	}
}

func TestRunClassifiesPassAndFail(t *testing.T) {
	dir := sandbox(t)
	v := New(Shell{})

	res, err := v.Run(invariant(dir, "go test ./... 2>/dev/null || test -f code.go"))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.Passed() || res.Class != Passed || res.Failed() {
		t.Errorf("result = %+v, want a passing check", res)
	}
	if res.Duration <= 0 {
		t.Error("the duration of a run must be measured")
	}
	if !strings.Contains(res.Summary(), "PASS") {
		t.Errorf("Summary = %q", res.Summary())
	}

	res, err = v.Run(invariant(dir, "echo out; echo err >&2; exit 3"))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Passed() || res.Class != Failed || res.ExitCode != 3 {
		t.Errorf("result = %+v, want a failed check with exit 3", res)
	}
	// Both streams of the failure must reach the agent.
	if !strings.Contains(res.Output, "out") || !strings.Contains(res.Output, "err") {
		t.Errorf("stdout and stderr must be captured together: %q", res.Output)
	}
	if !strings.Contains(res.Summary(), "FAIL exit 3") {
		t.Errorf("Summary = %q", res.Summary())
	}
}

func TestRunWorksWithinTheSandboxDirectory(t *testing.T) {
	dir := sandbox(t)
	res, err := New(Shell{}).Run(invariant(dir, "pwd && ls"))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(res.Output, filepath.Base(dir)) || !strings.Contains(res.Output, "code.go") {
		t.Errorf("the invariant must run inside the sandbox, got:\n%s", res.Output)
	}
}

func TestRunExportsWaypointEnvironment(t *testing.T) {
	dir := sandbox(t)
	res, err := New(Shell{}).Run(invariant(dir,
		`printf '%s|%s|%s|%s' "$WAYPOINT_STREAM" "$WAYPOINT_NODE" "$WAYPOINT_BRANCH" "$WAYPOINT_WORKTREE"`))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	want := "feat-auth|01a23e00-1111-7a2b-9c01-000000f00ed1|wp/feat-auth/00f00ed1|" + dir
	if strings.TrimSpace(res.Output) != want {
		t.Errorf("environment:\n got %q\nwant %q", res.Output, want)
	}
}

func TestRunReportsMissingSandboxAndEmptyCommand(t *testing.T) {
	v := New(Shell{})
	if _, err := v.Run(invariant(filepath.Join(t.TempDir(), "gone"), "true")); err == nil {
		t.Error("a missing sandbox must be an error, not a failed check")
	}
	dir := sandbox(t)
	if _, err := v.Run(invariant(dir, "   ")); err == nil {
		t.Error("an empty invariant command must be refused")
	}
}

func TestTimeoutStopsTheWholeProcessGroup(t *testing.T) {
	dir := sandbox(t)
	marker := filepath.Join(dir, "grandchild-ran")

	// A background grandchild that would outlive the shell if only the child were killed.
	inv := invariant(dir, "sleep 30 && touch "+marker+" & sleep 30")
	inv.Timeout = 300 * time.Millisecond

	started := time.Now()
	res, err := New(Shell{}).Run(inv)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Class != TimedOut || !res.Failed() {
		t.Errorf("result = %+v, want a timed out run", res)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("the run took %v, the deadline must cut it short", elapsed)
	}
	if !strings.Contains(res.Summary(), "TIMEOUT") {
		t.Errorf("Summary = %q", res.Summary())
	}
	// Give the grandchild time to reach its own sleep, then confirm it never woke up.
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the background process survived the timeout: the group was not stopped")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat: %v", err)
	}
}

func TestMirrorReceivesOutputLive(t *testing.T) {
	dir := sandbox(t)
	var mirrored bytes.Buffer
	inv := invariant(dir, "echo streamed-to-the-terminal")
	inv.Mirror = &mirrored

	res, err := New(Shell{}).Run(inv)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(mirrored.String(), "streamed-to-the-terminal") {
		t.Errorf("the human watcher got nothing: %q", mirrored.String())
	}
	if !strings.Contains(res.Output, "streamed-to-the-terminal") {
		t.Error("the captured result must hold the same output")
	}
}

func TestCapOutputKeepsTail(t *testing.T) {
	long := strings.Repeat("x", MaxOutputBytes+1000) + "TAIL"
	got := CapOutput(long)
	if len(got) >= len(long) {
		t.Fatalf("CapOutput did not shrink: %d", len(got))
	}
	if !strings.HasSuffix(got, "TAIL") {
		t.Error("the tail must survive")
	}
	if !strings.Contains(got, fmt.Sprintf("%d of %d bytes", len(long)-MaxOutputBytes, len(long))) {
		t.Errorf("the marker must state the dropped size: %.100s", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Error("truncation must not split a UTF-8 sequence")
	}
	if CapOutput("small") != "small" {
		t.Error("short output must pass through")
	}
}

// fakeExecutor drives Evaluate without spawning processes, including the shapes a real
// runner produces when a deadline or a missing shell hits.
type fakeExecutor struct{ raw RawResult }

func (f fakeExecutor) Run(ctx context.Context, dir string, env []string, script string, mirror io.Writer) RawResult {
	return f.raw
}

func TestEvaluateTable(t *testing.T) {
	tests := []struct {
		name    string
		raw     RawResult
		want    Class
		passed  bool
		summary string
	}{
		{name: "exit 0", raw: RawResult{ExitCode: 0, Output: "ok"}, want: Passed, passed: true, summary: "PASS"},
		{name: "exit 1", raw: RawResult{ExitCode: 1, Output: "FAIL"}, want: Failed, summary: "FAIL exit 1"},
		{name: "deadline", raw: RawResult{ExitCode: -1, TimedOut: true}, want: TimedOut, summary: "TIMEOUT"},
		{name: "no shell", raw: RawResult{ExitCode: -1, Err: errors.New("no such file")}, want: NotRun, summary: "NOT RUN"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.raw, 150*time.Millisecond, "go test")
			if got.Class != tc.want || got.Passed() != tc.passed {
				t.Errorf("Evaluate = %s passed=%v, want %s passed=%v", got.Class, got.Passed(), tc.want, tc.passed)
			}
			if !strings.Contains(got.Summary(), tc.summary) {
				t.Errorf("Summary = %q, want it to contain %q", got.Summary(), tc.summary)
			}
			if got.Failed() == tc.passed {
				t.Error("Failed must be the exact opposite of Passed")
			}
			if New(fakeExecutor{raw: tc.raw}) == nil {
				t.Fatal("New must return a verifier")
			}
		})
	}
}

func TestTailAndDurations(t *testing.T) {
	res := Result{Output: "one\n\ntwo\nthree\nfour\n"}
	if got := res.Tail(2); got != "three\nfour" {
		t.Errorf("Tail(2) = %q", got)
	}
	if got := (Result{Output: ""}).Tail(3); got != "" {
		t.Errorf("Tail of empty output = %q", got)
	}
	if DefaultTimeout != 600*time.Second {
		t.Errorf("DefaultTimeout = %v, want the agreed 600s", DefaultTimeout)
	}
	inv := Invariant{Command: "true"}
	if inv.TimeoutOr() != DefaultTimeout {
		t.Errorf("TimeoutOr with no timeout = %v, want the default", inv.TimeoutOr())
	}
	inv.Timeout = 5 * time.Second
	if inv.TimeoutOr() != 5*time.Second {
		t.Error("an explicit timeout must win")
	}
	if len(inv.Env()) != 4 {
		t.Errorf("Env = %q, want the four WAYPOINT variables", inv.Env())
	}
}
