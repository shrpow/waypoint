package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The plainness of the text reports is the product. Everything a human or an agent reads out of wp
// has to survive being pasted into an issue, a commit message or another agent's context: no
// indentation that markdown turns into a code block, no '#' that turns a journal row into a heading,
// no columns that only align on one font, no ellipsis that destroys a fact.
//
// These checks are deliberately blunt and deliberately cover every report at once, because each of
// them was broken by a single well-meant printer.

var (
	// columnsAligned matches two or more spaces between non-space characters, which is how a
	// padded column looks. The one legal double space is the separator in front of the parenthetical
	// facts, so the row is cut at "  (" before this is applied.
	columnsAligned = regexp.MustCompile(`\S {2,}\S`)
	// ellipsis matches the clip marker.
	ellipsis = regexp.MustCompile(`…|\.\.\.$`)
	// widthVerb matches a printf alignment directive: %-8s, %-*s, %4d.
	widthVerb = regexp.MustCompile("%[-*]*[0-9]+\\.?[0-9]*[a-zA-Z]|%[-*]*\\*[0-9]*[a-zA-Z]|%\\.[0-9]+[a-zA-Z]")
)

// assertPlain checks one report. verbatim allows an indented quotation of command output (the log
// tail), tree allows the branch prefixes of 'wp graph'.
func assertPlain(t *testing.T, name, out string, verbatim, tree bool) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		body := line
		if tree {
			body = strings.TrimLeft(line, "│ ├└─")
		}
		if verbatim && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			continue // a quoted log line keeps the shape the command wrote
		}
		if !verbatim && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			t.Errorf("%s indents a line, which pastes as a code block: %q", name, line)
		}
		if strings.HasPrefix(body, "#") {
			t.Errorf("%s writes a row that markdown reads as a heading: %q", name, body)
		}
		if ellipsis.MatchString(body) {
			t.Errorf("%s clips a value: %q", name, body)
		}
		head, _, _ := strings.Cut(body, "  (")
		if head != "" && columnsAligned.MatchString(strings.TrimRight(head, " ")) {
			t.Errorf("%s aligns a row into columns: %q", name, line)
		}
	}
}

func TestScenarioTextReportsStayPlain(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	root := addNode(t, c, "fix the parser so the header round-trips", "test -f auth/parse.go")
	left := addNode(t, c, "cover the expiry with a sentence that is far longer than any column "+
		"width a terminal would have picked", "test -f auth/clock.go", root)
	args := append([]string{"add", "--json", "touch the public api", "--invariant", "true", "--review"},
		zipAfter(root)...)
	gated := c.json(args...)["node"].(map[string]any)["id"].(string)

	sandbox := strings.TrimSpace(c.ok("start", root))
	writeFile(t, sandbox+"/auth/parse.go", "package auth\n")
	c.ok("verify", root)
	sandbox = strings.TrimSpace(c.ok("start", left))
	writeFile(t, sandbox+"/auth/other.txt", "x\n")
	c.run("verify", left) // HEALING: the invariant it asks for is not there
	c.ok("start", gated)
	c.run("verify", gated) // REVIEW: a gate only a human can close
	c.ok("stream", "new", "sidecar")

	for _, report := range []struct {
		name             string
		args             []string
		verbatim, treeIs bool
	}{
		{"wp status", []string{"status"}, false, false},
		{"wp next", []string{"next"}, false, false},
		{"wp history", []string{"history"}, false, false},
		{"wp graph", []string{"graph"}, false, true},
		{"wp stream list", []string{"stream", "list"}, false, false},
		{"wp rm --dry-run", []string{"-s", "main", "rm", "--dry-run", left}, false, false},
		{"wp fsck", []string{"fsck"}, false, false},
		{"wp docs", []string{"docs"}, false, false},
		{"wp inspect", []string{"-s", "main", "inspect", left}, true, false},
		{"wp logs", []string{"-s", "main", "logs", left}, true, false},
		{"wp version", []string{"version"}, false, false},
	} {
		code, stdout, stderr := c.run(report.args...)
		if code != 0 {
			t.Errorf("wp %v exited %d: %s", report.args, code, stderr)
			continue
		}
		assertPlain(t, report.name, stdout, report.verbatim, report.treeIs)
	}

	// The open-stream warning is stderr text that gets copied into questions, so it follows the same
	// rule: no indent, no aligned fields, no decorative separator.
	warn := newInProcHarness(t)
	warn.ok("init")
	warn.ok("stream", "new", "elsewhere")
	_, _, warned := warn.run("-s", "ghost", "status")
	for _, line := range strings.Split(warned, "\n") {
		if !strings.Contains(line, "node(s)") {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.Contains(line, "  ") {
			t.Errorf("the open-stream warning is padded or indented: %q", line)
		}
	}

	// The error path is text a person reads in a panic: it is one line, and it is not indented.
	code, _, stderr := c.run("-s", "main", "inspect", "no-such-node")
	if code == 0 {
		t.Fatal("an unknown handle must fail")
	}
	for _, line := range strings.Split(strings.TrimRight(stderr, "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, "hint:") && !strings.HasPrefix(line, "state:") &&
			!strings.HasPrefix(line, "wp:") {
			t.Errorf("an error message starts in the middle of nowhere: %q", line)
		}
	}
}

// TestScenarioTextPrintersDoNotAlign reads the source, because the next aligned column is one
// well-meant Fprintf away: no printer of a report may pad a field to a width. The command usage in
// 'wp --help' is the one exempt table - a manual is read at a terminal and never pasted.
func TestScenarioTextPrintersDoNotAlign(t *testing.T) {
	dirs := []string{".",
		filepath.Join("..", "..", "internal", "graph"),
		filepath.Join("..", "..", "internal", "ledger"),
		filepath.Join("..", "..", "internal", "workspace"),
		filepath.Join("..", "..", "internal", "verifier")}
	checked := 0
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			if filepath.Base(path) == "main.go" && dir == "." {
				continue // 'wp --help' keeps its aligned command table
			}
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			checked++
			for i, line := range strings.Split(string(source), "\n") {
				if !strings.Contains(line, "Fprint") {
					continue
				}
				if m := widthVerb.FindString(line); m != "" {
					t.Errorf("%s:%d pads a field with %q; a report row is separated by words, not by width",
						path, i+1, m)
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d source files checked, the guard is not looking at the tree", checked)
	}
}
