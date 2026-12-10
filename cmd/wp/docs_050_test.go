package main

import (
	"strings"
	"testing"
)

// The reference is the interface an agent reads. These checks keep the 0.5.0 dictionary in it and the
// cut words out of it, in the documents a human opens first: SPEC.md, README.md and 'wp docs'.

func TestScenarioDocsDescribes050Surface(t *testing.T) {
	spec := readRepoDoc(t, "SPEC.md")
	readme := readRepoFile(t, "README.md")
	reference := docsText
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}

	// SPEC.md is written in the maintainer's tree and is not published with the code: a checkout
	// without it checks the two documents that are.
	texts := []string{readme, reference}
	if spec != "" {
		texts = append([]string{spec}, texts...)
	}

	// The new shapes are described everywhere a reader could look for them.
	for _, text := range texts {
		for _, want := range []string{
			"wp stream claim", "wp stream archive", "wp verify <id> --dry-run", "wp diff --applied",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("the reference must describe %q", want)
			}
		}
	}
	for _, want := range []string{"applied", "blocked", "state", "superseded", "WORK_SAVED",
		"refs/wp/survive", "STREAM_BOUND", "MERGE_ABORTED", "CHECK_RAN"} {
		if !strings.Contains(reference, want) {
			t.Errorf("'wp docs' never mentions %q, which the tool now depends on", want)
		}
	}
	if spec != "" && !strings.Contains(spec, `"wp":VERSION`) && !strings.Contains(spec, "wp:VERSION") {
		t.Error("SPEC must state that every record carries its writer")
	}
	if !strings.Contains(reference, "deps_open") || !strings.Contains(reference, "attempts_spent") {
		t.Error("'wp docs blocked' must be part of the reference a reader can find")
	}

	// The cut words stay out of the live interface: no document may tell a reader to type them.
	for _, text := range texts {
		for _, gone := range []string{
			"wp check <id>", "wp stream use", "wp merge --force", "wp status --oneline", "--limit <n>",
		} {
			if strings.Contains(text, gone) {
				t.Errorf("the reference still tells the reader to type %q", gone)
			}
		}
	}
	// --force is still a live option of wp rm, wp init and wp stream drop: only the specific
	// spellings that were cut are forbidden, and the list above is exact about them.
	if strings.Contains(reference, "wp stream use") {
		t.Error("'wp docs' still tells the reader to select with the old verb")
	}
}

// TestInvariantExampleIsFresh checks the one advice the reference gives about writing an invariant:
