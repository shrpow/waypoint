package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The contract of an invariant is one number. wp does not read what a command prints, because the
// tool has no business knowing which runner produced which sentence: the same word means "nothing was
// examined" in one ecosystem and "here is your report" in another. Parsing output to decide a
// transition would bind wp to a stack, and a wrong guess would be enforced on every project it
// serves. Exit code, always.

func TestScenarioInvariantIsAnExitCode(t *testing.T) {
	cases := []struct {
		name      string
		invariant string
		produce   map[string]string
		want      string // VERIFIED, or the status expected instead
	}{
		{
			// A run that says the sentence one tool uses for "I examined nothing" and exits 0.
			name:      "green output that claims no tests ran",
			invariant: "printf 'no tests to run\\n'; exit 0",
			want:      "VERIFIED",
		},
		{
			name:      "green and silent",
			invariant: "test -f proof.txt",
			produce:   map[string]string{"proof.txt": "here\n"},
			want:      "VERIFIED",
		},
		{
			// Red with a confident report: the code is what decides, not the prose.
			name:      "red output that claims success",
			invariant: "printf 'ALL TESTS PASSED\\n'; exit 1",
			want:      "HEALING",
		},
		{
			name:      "a command that does not exist",
			invariant: "definitely-not-a-real-binary --check",
			want:      "HEALING",
		},
		{
			// Shell builtins and pipelines are ordinary commands: wp does not know or care
			// which language they drive.
			name:      "green pipeline of two stages",
			invariant: "printf 'a\\nb\\n' | grep -q b",
			want:      "VERIFIED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newGoProject(t)
			c.ok("init")
			id := c.json("add", "--json", tc.name, "--invariant", tc.invariant)["node"].(map[string]any)["id"].(string)
			sandbox := strings.TrimSpace(c.ok("start", id))
			for name, body := range tc.produce {
				if err := os.WriteFile(filepath.Join(sandbox, name), []byte(body), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}

			code, stdout, stderr := c.run("--json", "verify", id)
			passed := code == exitOK
			if tc.want == "VERIFIED" && !passed {
				t.Fatalf("exit %d: the exit code said success and wp refused\n%s\n%s", code, stdout, stderr)
			}
			if tc.want != "VERIFIED" && passed {
				t.Fatalf("the invariant exited non-zero and wp verified the node anyway\n%s", stdout)
			}
			view := nodeFor(t, c, id)
			if got, _ := view["status"].(string); got != tc.want {
				t.Errorf("status = %v, want %v\n%s", got, tc.want, stderr)
			}
			// wp never comments on what a run printed: no warning, no judgement, no second field
			// about the shape of the output. The document carries the run and the code.
			if strings.Contains(stderr, "proves nothing") || strings.Contains(stderr, "ran no tests") ||
				strings.Contains(stderr, "no tests to run") {
				t.Errorf("wp interpreted the output of the invariant:\n%s", stderr)
			}
			// And the document stays a report of the run: no field in it claims to know whether
			// the output meant anything.
			var doc map[string]any
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatalf("the verify document does not parse: %v\n%s", err, stdout)
			}
			for _, interpreted := range []string{"ran_tests", "proved", "meaningful", "empty_proof"} {
				if _, present := doc[interpreted]; present {
					t.Errorf("the document carries %q, which is an interpretation of output", interpreted)
				}
			}
		})
	}
}
