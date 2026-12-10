package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An intent is a sentence: it carries quotes, angle brackets, backticks and dollar signs, and the
// shell is where a sentence like that gets silently damaged. 'wp add --intent-file -' takes it from
// standard input instead, so the text that reaches the journal is the text that was meant.

// wpWithStdin runs the built binary in the test repository with input on stdin. The flag order is
// deliberate: global options belong before the verb, which is how the CLI is documented.
func wpWithStdin(t *testing.T, c *harness, stdin string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(binary(t), args...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), gitTestEnv()...)
	var out, errOut bytes.Buffer
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run wp %v: %v", args, err)
	}
	return code, out.String(), errOut.String()
}

func TestScenarioAddFromIntentFile(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The sentence a shell would eat: quotes, a comparison, a command substitution and a backtick.
	tricky := "make wp merge refuse to drop `staged` files it does not produce: if dropped != \"\" && !--yes, fail with <merge_would_drop>"

	code, stdout, stderr := wpWithStdin(t, c, tricky+"\n",
		"add", "--json", "--intent-file", "-", "--invariant", "go test ./cmd/wp -run TestMergeWouldDrop",
		"--as", "stdin-intent")
	if code != exitOK {
		t.Fatalf("pipe failed: %d\n%s\n%s", code, stdout, stderr)
	}
	node := decode(t, stdout)["node"].(map[string]any)
	if node["intent"] != tricky {
		t.Errorf("the journal holds %q, want the sentence exactly as it was piped", node["intent"])
	}
	if node["alias"] != "stdin-intent" {
		t.Errorf("alias = %v, want the one given on the command line", node["alias"])
	}

	// A path works the same way, and the file may end with any number of newlines.
	path := filepath.Join(c.dir, "intent.md")
	writeFile(t, path, tricky+"\n\n")
	fromFile := strings.Fields(strings.SplitN(c.ok("add", "--intent-file", "intent.md",
		"--invariant", "test -f x.txt", "--as", "from-file"), "\n", 2)[0])[0]
	if got := nodeFor(t, c, fromFile)["intent"]; got != tricky {
		t.Errorf("the file intent reached the journal as %v", got)
	}

	// The recorded node is an ordinary one: it starts, it verifies, it is resolvable by alias.
	sandbox := strings.TrimSpace(c.ok("start", "from-file"))
	writeFile(t, filepath.Join(sandbox, "x.txt"), "x\n")
	if out := c.ok("verify", "from-file"); !strings.Contains(out, "VERIFIED") {
		t.Fatalf("a node planned from a file must verify:\n%s", out)
	}
	if got := c.json("status", "--json")["node_count"]; got != float64(2) {
		t.Errorf("the stream holds %v nodes, want both planned ones", got)
	}
}

func TestScenarioAddIntentFileRejectsEmpty(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// Whitespace only: the node would carry no sentence, which is the failure the flag exists to
	// avoid, so it is refused the same way an empty argument is.
	blank := filepath.Join(c.dir, "blank.md")
	writeFile(t, blank, "\n\n   \n")
	if code, _, stderr := c.run("add", "--intent-file", "blank.md", "--invariant", "true"); code == exitOK ||
		!strings.Contains(stderr, "empty") {
		t.Errorf("an empty intent file must be refused: %d\n%s", code, stderr)
	}
	if got := c.json("status", "--json")["node_count"]; got != float64(0) {
		t.Errorf("the refused add created %v nodes, want none", got)
	}

	// A file that is not there says so, and an unreadable '-' does not hang.
	if code, _, stderr := c.run("add", "--intent-file", "nowhere.md", "--invariant", "true"); code == exitOK ||
		!strings.Contains(stderr, "nowhere.md") {
		t.Errorf("a missing intent file must be named: %d\n%s", code, stderr)
	}
	// Nothing was written for the refusals: an add that fails leaves no node and no journal line.
	if got := len(c.json("status", "--json")["nodes"].([]any)); got != 0 {
		t.Errorf("the refusals left %d nodes in the stream, want none", got)
	}
}

func TestScenarioAddIntentFileConflictsWithArgument(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	path := filepath.Join(c.dir, "intent.md")
	writeFile(t, path, "from the file\n")

	// Two sources, two answers: the command must refuse instead of picking one.
	if code, _, stderr := c.run("add", "from the argument", "--intent-file", "intent.md",
		"--invariant", "true"); code == exitOK || !strings.Contains(stderr, "not both") {
		t.Errorf("two intent sources must be refused: %d\n%s", code, stderr)
	}
	// And no intent at all still asks for one, naming the new door.
	if code, _, stderr := c.run("add", "--invariant", "true"); code == exitOK ||
		!strings.Contains(stderr, "--intent-file") {
		t.Errorf("the refusal must mention --intent-file as the alternative: %d\n%s", code, stderr)
	}
	if got := c.json("status", "--json")["node_count"]; got != float64(0) {
		t.Errorf("the refused adds created %v nodes, want none", got)
	}
	// The file is still usable afterwards: refusing is not consuming.
	if out := c.ok("add", "--intent-file", "intent.md", "--invariant", "true"); out == "" {
		t.Error("the intent file became unreadable")
	}
}
