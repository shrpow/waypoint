package verifier

import (
	"strings"
	"testing"
	"time"
)

// A silent failing invariant used to record "(no output; exit code 1)" and nothing else. The agent
// that reads it cannot re-run anything: it does not know the command, the shell form, or which tree
// was tested. Silence is worth recording, but only together with the run that produced it.

func TestSilentInvariantLog(t *testing.T) {
	silent := Result{Class: Failed, ExitCode: 1, Command: "go test ./internal/auth -run TestParse",
		Worktree: "/repo/.waypoint/worktrees/feat/ab12cd34", Duration: 30 * time.Millisecond}
	log := silent.Log()
	for _, want := range []string{"(no output; exit code 1)", "go test ./internal/auth -run TestParse",
		"/repo/.waypoint/worktrees/feat/ab12cd34"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log is missing %q:\n%s", want, log)
		}
	}
	if !strings.HasPrefix(log, "$ go test") {
		t.Errorf("the command must lead, so it can be copied:\n%s", log)
	}

	// A timeout that said nothing gets the same treatment.
	timed := Result{Class: TimedOut, ExitCode: -1, Command: "sleep 999", Worktree: "/repo/wt",
		Duration: 600 * time.Second}
	if got := timed.Log(); !strings.Contains(got, "(no output before the deadline)") ||
		!strings.Contains(got, "$ sleep 999") || !strings.Contains(got, "in /repo/wt") {
		t.Errorf("timeout log = %q", got)
	}

	// Output needs no echo: the command already spoke for itself.
	loud := Result{Class: Failed, ExitCode: 1, Command: "go test ./x", Worktree: "/repo/wt",
		Output: "FAIL x 0.01s\n"}
	if got := loud.Log(); got != "FAIL x 0.01s" {
		t.Errorf("a command with output must log its output verbatim, got %q", got)
	}

	// And a result that knows neither command nor output stays short instead of printing two
	// empty lines.
	blank := Result{Class: Failed, ExitCode: 2}
	if got := blank.Log(); got != "(no output; exit code 2)" {
		t.Errorf("blank log = %q", got)
	}

	// The directory is unknown to a caller that only evaluated a raw run: the line is then omitted
	// rather than printed empty.
	known := Result{Class: Failed, ExitCode: 7, Command: "true"}
	if got := known.Log(); !strings.Contains(got, "$ true") || strings.Contains(got, "in \n") {
		t.Errorf("log without a worktree = %q", got)
	}
}

// Run records the directory, because a failure that happened somewhere is only reproducible if the
// somewhere survives.
func TestRunRecordsTheSandbox(t *testing.T) {
	dir := t.TempDir()
	res, err := New(Shell{}).Run(Invariant{Command: "exit 3", Worktree: dir})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Worktree != dir {
		t.Errorf("Worktree = %q, want %q", res.Worktree, dir)
	}
	if !strings.Contains(res.Log(), dir) || !strings.Contains(res.Log(), "exit 3") {
		t.Errorf("log = %q", res.Log())
	}
}
