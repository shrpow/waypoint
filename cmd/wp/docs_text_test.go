package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The flat grammar is a promise about every report, so it is written down in the three places a
// reader looks: the contract one screen, the reference in 'wp docs', and the two documents a human
// reads before installing.

func TestScenarioDocsDescribesFlatText(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// The topic is reachable and indexed.
	index := c.ok("docs")
	if !strings.Contains(index, "wp docs text -") {
		t.Errorf("the index must list the text topic:\n%s", index)
	}
	topic := c.ok("docs", "text")
	for _, want := range []string{"<handle> <STATUS> <intent>", "one flat row per node",
		"seq <n> <time> <TYPE> <handle> <detail>", "needs approve", "repeats as <handle>"} {
		if !strings.Contains(topic, want) {
			t.Errorf("'wp docs text' must state %q:\n%s", want, topic)
		}
	}
	for _, banned := range []string{"✓", "⚑", "↻", "%-8s"} {
		if strings.Contains(topic, banned) {
			t.Errorf("'wp docs text' describes the glyph %q it forbids", banned)
		}
	}

	// The contract no longer advertises the retired flag, and it still fits one screen.
	if strings.Contains(agentsMarkdown, "--oneline") {
		t.Error("the agent contract must not advertise wp status --oneline")
	}
	if !strings.Contains(agentsMarkdown, "wp status") {
		t.Error("the contract must still name wp status")
	}

	// The documents a reader meets first describe the same grammar.
	spec := readRepoDoc(t, "SPEC.md")
	if spec != "" {
		for _, want := range []string{"Плоская грамматика текста", "seq <n>", "repeats as <handle>"} {
			if !strings.Contains(spec, want) {
				t.Errorf("SPEC.md must describe %q", want)
			}
		}
		if strings.Contains(spec, "↻ repeats as") {
			t.Error("SPEC.md still documents the repeat glyph")
		}
	}
	readme := readRepoFile(t, "README.md")
	for _, want := range []string{"## Reading the output", "One row per node"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md must contain the section on %q", want)
		}
	}
	// The deleted spellings are gone from the documents too. A reference that keeps explaining a
	// flag the parser no longer knows is a museum: it tells the reader about an interface they cannot
	// use, in the same breath as the one they can.
	for _, gone := range []string{"wp status [--oneline]", "wp status --oneline", "merge --force"} {
		if strings.Contains(readme, gone) || strings.Contains(spec, gone) {
			t.Errorf("the reference still advertises the deleted %q", gone)
		}
	}
}

// readRepoDoc reads a planning document of the repository, or returns "" when the checkout carries
// none. SPEC.md is written for the maintainer and is not published with the code, so a document test
// checks the published set alone on a checkout that has no private documents, and checks all of them
// in the working tree where they live.
func readRepoDoc(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", name))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// readRepoFile reads a file of the repository under test, which for these tests is the checkout the
// test binary was built from.
func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatalf("read %s: %v (the document tests must run from a repository checkout)", name, err)
	}
	return string(raw)
}
