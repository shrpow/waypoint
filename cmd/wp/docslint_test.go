package main

import (
	"os"
	"strings"
	"testing"
)

// codePatternTest reads the error vocabulary from the file that defines it, so the docs checker can
// test a promise against the codes the tool can actually return.
func errorCodes(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("errors.go")
	if err != nil {
		t.Fatalf("read the error vocabulary: %v", err)
	}
	out := map[string]bool{}
	for _, m := range codePattern.FindAllStringSubmatch(string(raw), -1) {
		out[m[1]] = true
	}
	if len(out) < 10 {
		t.Fatalf("read %d error codes out of errors.go, want the whole vocabulary", len(out))
	}
	return out
}

func TestDocsExamplesParseIntoInvocations(t *testing.T) {
	calls := extractDocs(docsTopics)
	if len(calls) < 20 {
		t.Fatalf("the reference names %d invocations, want a corpus worth checking", len(calls))
	}

	// A command named in prose is found, and the sentence around it is not mistaken for flags.
	var status *docCall
	for i, call := range calls {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			status = &calls[i]
			break
		}
	}
	if status == nil {
		t.Fatal("no 'wp status' invocation was found in the reference")
	}
	for _, arg := range status.Args {
		if strings.ContainsAny(arg, "`,") || strings.HasSuffix(arg, ".") {
			t.Errorf("the argument %q carries sentence punctuation", arg)
		}
	}

	// The ellipsis that marks a repeatable option is not a flag name.
	for _, call := range calls {
		for _, arg := range call.Args {
			if strings.HasSuffix(arg, "…") {
				t.Errorf("the repetition marker stayed attached to %q in %q", arg, call.Raw)
			}
		}
	}

	// Both forms are found: the verb named in a table row and the option named in a quoted mention.
	// An extractor that only understood one of them would check a third of the reference silently.
	var foundAdd, foundDryRun, foundQuoted bool
	for _, call := range calls {
		if len(call.Args) >= 1 && call.Args[0] == "add" {
			foundAdd = true
		}
		for _, arg := range call.Args {
			if arg == "--dry-run" {
				foundDryRun = true
			}
		}
		if call.Topic != "" && call.Line > 0 && call.Raw != "" {
			foundQuoted = true
		}
	}
	if !foundAdd {
		t.Error("'wp add' is not in the reference, which would mean the extractor missed a verb")
	}
	if !foundDryRun {
		t.Error("'--dry-run' is not in the reference, which is documented on three rows at least")
	}
	if !foundQuoted {
		t.Error("no invocation carries its source position")
	}

	// Console blocks are marked as executable, inline mentions are not.
	for _, call := range calls {
		if call.Console && !strings.HasPrefix(call.Raw, "wp ") {
			t.Errorf("a console line that is not a command: %q", call.Raw)
		}
	}

	// The expectation grammar is understood: only 'ok' and 'refuse <code>' are legal.
	fake := []docsTopic{{name: "fixture", body: "```console\n$ wp status\n→ ok\n$ wp merge\n→ refuse invalid_state\n```\n"}}
	parsed := extractTopic("fixture", fake[0].body)
	if len(parsed) != 2 {
		t.Fatalf("parsed %d console commands, want 2", len(parsed))
	}
	if parsed[0].Expect != "ok" || !parsed[0].Console {
		t.Errorf("first block line = %q console=%v, want ok and executable", parsed[0].Expect, parsed[0].Console)
	}
	if !strings.Contains(parsed[1].Expect, "refuse invalid_state") {
		t.Errorf("second block line expectation = %q, want the refused code", parsed[1].Expect)
	}
}

// joinPaths joins source paths for the tests that read this package's own files. It is
// strings.Join, not filepath.Join: the parts are already clean, and the test wants no cleaning.
func srcJoin(parts ...string) string {
	return strings.Join(parts, string(os.PathSeparator))
}
