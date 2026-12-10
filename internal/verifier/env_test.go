package verifier

import (
	"testing"
)

// The environment of a sandbox process has three layers: what wp exports about the node, what the
// project keeps in an env file, and what the caller already had set. The verifier owns the ordering
// of those layers and nothing else - deciding that an exported variable beats a file is the CLI's
// job, because only the caller knows what the environment holds.

func TestExtraEnvReachesTheProcess(t *testing.T) {
	dir := sandbox(t)
	inv := invariant(dir, `test "$WP_EXTRA_VAR" = from-file && test -n "$PATH" && test -n "$WAYPOINT_NODE"`)
	inv.ExtraEnv = []string{"WP_EXTRA_VAR=from-file"}

	if got := len(inv.Env()); got != 5 {
		t.Fatalf("Env() = %d pairs, want the four node variables plus the project's own: %v", got, inv.Env())
	}
	res, err := New(Shell{}).Run(inv)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.Passed() {
		t.Errorf("ExtraEnv did not reach the process: %s", res.Log())
	}
}

func TestInvariantWithoutAnOverlayIsUnchanged(t *testing.T) {
	dir := sandbox(t)
	inv := invariant(dir, `test -z "$WP_EXTRA_VAR"`)

	res, err := New(Shell{}).Run(inv)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.Passed() {
		t.Errorf("a check gained an environment variable it did not ask for: %s", res.Log())
	}
	if len(inv.Env()) != 4 {
		t.Errorf("Env() = %v, want only the four node variables", inv.Env())
	}
}
