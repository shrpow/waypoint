package main

import (
	"strings"
	"testing"
)

// Level one of the executable reference: every invocation named in 'wp docs' has to resolve against
// the same registry that drives the parser, the help and the surface fingerprint. This is the check
// that would have failed for two releases over 'wp replay --all' - a flag promised in the reference,
// absent from the binary, and invisible to a test that only asked whether the string appeared.

func TestEveryDocumentedCommandExists(t *testing.T) {
	problems := checkDocs(docsTopics, errorCodes(t))
	if len(problems) > 0 {
		for _, p := range problems {
			t.Errorf("%s", p.String())
		}
		t.Fatalf("%d documented invocation(s) do not resolve against the registry", len(problems))
	}
}

func TestEveryDocumentedFlagExists(t *testing.T) {
	// The corpus is not empty, or the check above proves nothing.
	calls := extractDocs(docsTopics)
	verbs := map[string]bool{}
	for _, call := range calls {
		if len(call.Args) > 0 {
			verbs[call.Args[0]] = true
		}
	}
	if len(verbs) < 12 {
		t.Fatalf("the reference resolves %d verbs, want most of the surface documented", len(verbs))
	}
	for _, verb := range []string{"init", "add", "start", "verify", "status", "next", "merge", "link", "fsck"} {
		if !verbs[verb] {
			t.Errorf("'wp %s' is never named in the reference", verb)
		}
	}

	// The checker is not decorative: each of these phantoms is a shape the reference actually carried
	// at some point, and each must be reported.
	codes := errorCodes(t)
	cases := []struct {
		name, body, want string
	}{
		{"missing flag", "  wp replay --tomorrow carry every drifted node\n", "does not take --tomorrow"},
		{"missing command", "  wp teleport 3a4f     send the node elsewhere\n", "wp teleport does not exist"},
		{"flag on the wrong verb", "  wp status --exclude gen   filter the rows\n", "wp status does not take --exclude"},
		{"invented error code", "```console\n$ wp merge\n→ refuse not_frightened\n```\n", "no command returns"},
		{"real spelling stays clean", "  wp replay 3a4f --clean   release the wedged claim\n", ""},
	}
	for _, tc := range cases {
		problems := checkDocs([]docsTopic{{name: tc.name, body: tc.body}}, codes)
		if tc.want == "" {
			if len(problems) != 0 {
				t.Errorf("%s: want no problems, got %v", tc.name, problems)
			}
			continue
		}
		if len(problems) == 0 {
			t.Errorf("%s: the checker accepted a phantom (%q)", tc.name, tc.want)
			continue
		}
		found := false
		for _, p := range problems {
			if strings.Contains(p.String(), tc.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: want a problem containing %q, got %v", tc.name, tc.want, problems)
		}
	}
}
