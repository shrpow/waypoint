package main

import (
	"fmt"
	"strings"
	"testing"
)

// Level two of the executable reference: the examples 'wp docs' shows as a session are run, in order,
// in a scratch repository, and the outcome they promise is the outcome they produce. Level one proves
// the words name a real interface; this level proves the interface does what the sentence says - the
// difference between a documented flag and a documented behaviour.
//
// The convention inside the reference is a prompt line and, when the example is meant to fail, an
// arrow naming the code:
//
//	$ wp merge
//	→ refuse invalid_state

// docExample is one runnable sequence of documented commands.
type docExample struct {
	Topic string
	Line  int
	Calls []docCall
}

// docGroups collects prompt lines into sessions. Lines within a few rows of each other belong to one
// story; a gap starts a new one.
func docGroups(topics []docsTopic) []docExample {
	var out []docExample
	for _, topic := range topics {
		calls := extractTopic(topic.name, topic.body)
		current := -1
		last := -10
		for _, call := range calls {
			if !call.Console {
				continue
			}
			if current < 0 || call.Line-last > 3 {
				out = append(out, docExample{Topic: topic.name, Line: call.Line})
				current = len(out) - 1
			}
			out[current].Calls = append(out[current].Calls, call)
			last = call.Line
		}
	}
	return out
}

// docRunProblem is one broken promise made by an example.
type docRunProblem struct {
	Example docExample
	Call    docCall
	Reason  string
}

func (p docRunProblem) String() string {
	return fmt.Sprintf("wp docs [%s:%d] %q: %s", p.Example.Topic, p.Call.Line,
		strings.Join(p.Call.Args, " "), p.Reason)
}

// runDocExamples executes every documented session in its own repository. A fresh repository per
// block is not tidiness: an example that works only because the previous block ran is a reference
// nobody can follow from a terminal.
func runDocExamples(t *testing.T, topics []docsTopic) (problems []docRunProblem, ran int) {
	t.Helper()
	for _, block := range docGroups(topics) {
		c := newGoProject(t)
		for _, call := range block.Calls {
			code, _, stderr := c.run(append([]string{"--json"}, call.Args...)...)
			ran++
			expect := call.Expect
			if expect == "" || expect == "ok" {
				if code != exitOK {
					problems = append(problems, docRunProblem{block, call, fmt.Sprintf(
						"the reference promises success, the tool answered %d: %s", code,
						firstLine(stderr))})
				}
				continue
			}
			wanted := strings.Fields(expect)
			if len(wanted) < 2 || wanted[0] != "refuse" {
				problems = append(problems, docRunProblem{block, call,
					fmt.Sprintf("unreadable expectation %q, want \"ok\" or \"refuse <code>\"", expect)})
				continue
			}
			if code == exitOK {
				problems = append(problems, docRunProblem{block, call, fmt.Sprintf(
					"the reference promises %s and the command succeeded", wanted[1])})
				continue
			}
			if !strings.Contains(stderr, string(Code(wanted[1]))) {
				problems = append(problems, docRunProblem{block, call, fmt.Sprintf(
					"promised %s, the tool answered something else: %s", wanted[1], firstLine(stderr))})
				continue
			}
			// A refusal that ends the road is not a documented behaviour, it is a wall: the promise is
			// only kept when the reader is told what to do next.
			if !strings.Contains(stderr, "hint:") {
				problems = append(problems, docRunProblem{block, call,
					"the promised refusal carries no hint"})
			}
		}
	}
	return problems, ran
}

func TestDocumentedConsoleExamplesRun(t *testing.T) {
	// The runner is proved on a synthetic corpus before it is trusted on the reference: an empty
	// reference would otherwise make this check pass by running nothing, and a green check that
	// verifies nothing is the failure mode this stream was opened to remove.
	synthetic := []docsTopic{{name: "fixture", body: strings.Join([]string{
		"  a session that works:",
		"",
		"  $ wp init",
		"  → ok",
		"  $ wp add \"one step\" --invariant \"test -f a.txt\"",
		"  → ok",
		"  $ wp status",
		"  → ok",
		"  $ wp merge",
		"  → refuse invalid_state",
		"",
		"  a second block, which must stand on its own repository:",
		"",
		"  $ wp approve nothing",
		"  → refuse unknown_node",
	}, "\n")}}

	problems, ran := runDocExamples(t, synthetic)
	if ran != 5 {
		t.Fatalf("executed %d documented commands, want the five the fixture holds", ran)
	}
	for _, p := range problems {
		t.Errorf("the honest fixture should have run clean: %s", p.String())
	}

	// A block that promises success for a command the parser refuses is a lie, and the runner has to
	// notice. This is the exact shape of the 'wp replay --all' defect: documented, promised, absent.
	lie := []docsTopic{{name: "lie", body: "  $ wp replay --yesterday\n  → ok\n"}}
	problems, ran = runDocExamples(t, lie)
	if ran != 1 {
		t.Fatalf("ran %d, want 1", ran)
	}
	if len(problems) != 1 {
		t.Fatalf("a false promise produced %d problems, want exactly one: %v", len(problems), problems)
	}
	if !strings.Contains(problems[0].Reason, "promises success") {
		t.Errorf("reason = %q, want the missing success reported", problems[0].Reason)
	}

	// A promise of the wrong code is also a lie.
	wrong := []docsTopic{{name: "wrong", body: "  $ wp merge\n  → refuse cycle\n"}}
	problems, _ = runDocExamples(t, wrong)
	if len(problems) != 1 || !strings.Contains(problems[0].Reason, "promised cycle") {
		t.Errorf("a refusal with a different code must be reported: %v", problems)
	}
}

// TestReferenceSessionsRun executes the real reference. The count floor is the point: a check that
// runs zero examples is indistinguishable from a check that passes, and the reference must be able to
// say which of its own sentences it has actually executed.
func TestReferenceSessionsRun(t *testing.T) {
	problems, ran := runDocExamples(t, docsTopics)
	if ran < 12 {
		t.Fatalf("the reference holds %d executable commands, want at least a dozen across the sessions",
			ran)
	}
	blocks := docGroups(docsTopics)
	if len(blocks) < 3 {
		t.Fatalf("the reference holds %d executable sessions, want the rule, the assembly and a refusal",
			len(blocks))
	}
	for _, p := range problems {
		t.Errorf("the reference promises something the binary does not do: %s", p.String())
	}
}

// firstLine trims a report down to the sentence a reader would act on.
func firstLine(text string) string {
	line := strings.TrimSpace(text)
	if idx := strings.IndexByte(line, '\n'); idx > 0 {
		line = line[:idx]
	}
	if len(line) > 160 {
		line = line[:160]
	}
	return line
}
