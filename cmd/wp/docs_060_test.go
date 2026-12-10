package main

import (
	"strings"
	"testing"
)

// The 0.6.0 changes are all about what a report says and when a command refuses. If the reference
// does not carry them, the release changed the tool and left the interface behind - which is the
// exact failure the executable docs were built to catch.

func TestScenarioDocsDescribe060(t *testing.T) {
	reference := docsText
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	spec := readRepoDoc(t, "SPEC.md")
	readme := readRepoFile(t, "README.md")

	for _, want := range []string{
		// the mask grammar, where a reader learns about --touches
		"'**' crosses a directory separator and '*' does not",
		// the aggregation of blocked rows
		"waiting on parents",
		// the verification guard
		"refuses a node whose snapshot stands on a base that moved",
		// the structural fact
		"empty_delta",
	} {
		if !strings.Contains(reference, want) {
			t.Errorf("'wp docs' does not describe %q", want)
		}
	}
	// SPEC.md lives in the maintainer's tree, not in the checkout: when it is absent, the published
	// document is the one that has to carry the vocabulary.
	humanDocs := map[string]string{"README.md": readme}
	if spec != "" {
		humanDocs["SPEC.md"] = spec
	}
	for _, text := range humanDocs {
		for _, want := range []string{"empty_delta", "waiting on parents", "wp replay"} {
			if !strings.Contains(text, want) {
				t.Errorf("the reference read by humans is missing %q", want)
			}
		}
	}

	// The cut machinery stays cut: no document may tell a reader that it exists.
	for _, gone := range []string{".waypoint/active selects", "not_implemented", "wp check <id>",
		"wp stream use", "milestone M"} {
		docs := map[string]string{"wp docs": reference, "README.md": readme}
		if spec != "" {
			docs["SPEC.md"] = spec
		}
		for name, text := range docs {
			if strings.Contains(text, gone) {
				t.Errorf("%s still describes the removed %q", name, gone)
			}
		}
	}

	// The provenance warning is described, and described as a fact rather than a build recipe.
	if !strings.Contains(reference, "naming both versions") {
		t.Error("'wp docs' does not describe the provenance warning")
	}
	for _, kitchen := range []string{"go install ./cmd/wp", "go build ./cmd/wp"} {
		if strings.Contains(reference, kitchen) {
			t.Errorf("'wp docs' tells the reader how to build wp (%q)", kitchen)
		}
	}
}
