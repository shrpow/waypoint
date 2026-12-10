package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The contract is a promise to every agent that drives the graph, so its text is reviewed as an
// artefact, not as a string in a Go file. The approved text lives in testdata, the template ships it
// verbatim, and these two tests are what stop the two from drifting apart: one edit, one place, and a
// diff that a human sees.

// TestContractMatchesApprovedText compares the template against the approved markdown, ignoring only
// the generated identity frontmatter (which the binary computes) and the title's punctuation.
func TestContractMatchesApprovedText(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "AGENTS.approved.md"))
	if err != nil {
		t.Fatalf("read the approved contract: %v", err)
	}
	approved := normaliseContract(stripFrontmatter(string(raw)))
	got := normaliseContract(stripFrontmatter(agentsMarkdown))
	if approved != got {
		t.Errorf("the shipped contract differs from the approved text\n--- approved ---\n%s\n--- shipped ---\n%s",
			approved, got)
	}
	// The identity line is generated, and it is the ONLY thing generated: no version constant may be
	// pasted into the prose, or a rebuilt binary would advertise a stale revision.
	if !strings.HasPrefix(agentsFrontmatter(), "---\nrevision: "+version+"+") {
		t.Errorf("the frontmatter is %q, want the generated revision of this build", agentsFrontmatter())
	}
	if strings.Contains(got, "revision:") || strings.Contains(got, "surface_hash") {
		t.Error("the contract body must not restate the identity this file's frontmatter carries")
	}
}

// TestContractFitsOneScreen is the budget the compression was for: this file is read into every
// agent's context, so it holds the rules and sends the reference to 'wp docs'.
func TestContractFitsOneScreen(t *testing.T) {
	body := strings.TrimRight(agentsMarkdown, "\n")
	lines := strings.Split(body, "\n")
	if len(lines) > 56 {
		t.Errorf("the contract is %d lines, want one screen (<=56)", len(lines))
	}
	if bytes := len(body); bytes > 5000 {
		t.Errorf("the contract is %d bytes, want <= 5000", bytes)
	}
	// Every section that earns its place: loop, commands, rules, prohibitions, exit codes.
	for _, section := range []string{"## Loop", "## Commands", "## Decomposition & Testing Rules",
		"## Prohibitions & Exit Codes"} {
		if !strings.Contains(body, section) {
			t.Errorf("the contract lost the section %q", section)
		}
	}
	// And it points at the reference instead of becoming one.
	if !strings.Contains(body, "wp docs") {
		t.Error("the contract must send the reader to 'wp docs <topic>'")
	}
	// No section may exceed a quarter of the file: a wall of one subject is how 185 lines happened.
	biggest, at := 0, ""
	count := 0
	title := ""
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if count > biggest {
				biggest, at = count, title
			}
			title, count = line, 0
		}
		count++
	}
	if count > biggest {
		biggest, at = count, title
	}
	if biggest > 22 {
		t.Errorf("the section %q is %d lines; one section must not eat the screen", at, biggest)
	}
}

// TestContractDescribesTheRealSurface stops the shortening from becoming fiction: a command, a flag or
// a status the contract names has to exist in this binary, and every command that is not experimental
// has to appear.
func TestContractDescribesTheRealSurface(t *testing.T) {
	// The contract is the agent's file: it lists what an agent drives the graph with. Operator verbs
	// (init, stream, fsck, docs, version) belong to the human at the root and to 'wp docs'.
	for name, cmd := range commands {
		if cmd.experimental || !agentVerbs[name] {
			continue
		}
		if !strings.Contains(agentsMarkdown, "wp "+name) && !strings.Contains(agentsMarkdown, "`wp "+name) {
			t.Errorf("wp %s is a normal command and the contract does not mention it", name)
		}
	}
	for _, claim := range []string{"wp verify --dry-run", "wp verify", "wp replay", "wp approve", "wp inspect",
		"wp history", "wp logs", "wp graph", "wp status", "wp merge", "wp edit", "wp rm", "wp add"} {
		if !strings.Contains(agentsMarkdown, claim) {
			continue
		}
		if _, known := commands[strings.Fields(claim)[1]]; !known {
			t.Errorf("the contract advertises %q, which this build does not have", claim)
		}
	}
	for _, flag := range []string{"--recheck", "--touches", "--intent-file", "--tail",
		"--dry-run", "--since"} {
		if !strings.Contains(agentsMarkdown, flag) {
			continue
		}
		known := false
		for _, spec := range flagSpecs {
			if spec.name == strings.TrimLeft(flag, "-") {
				known = true
			}
		}
		if !known {
			t.Errorf("the contract advertises %s, which this build does not parse", flag)
		}
	}
}

// normaliseContract folds the two things the shipped template is allowed to differ on: the title's
// dash (the approved text uses an em dash, the generated file keeps the ASCII one the marker uses) and
// trailing spaces.
// agentVerbs are the commands the contract is expected to teach.
var agentVerbs = map[string]bool{
	"add": true, "edit": true, "rm": true, "next": true, "start": true, "verify": true,
	"replay": true, "approve": true, "inspect": true, "merge": true,
	"status": true, "graph": true, "history": true, "logs": true,
}

func normaliseContract(text string) string {
	text = strings.ReplaceAll(text, "# wp (Waypoint) \u2014 Agent Contract", "# wp (Waypoint) - agent contract")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

func stripFrontmatter(text string) string {
	if !strings.HasPrefix(text, "---\n") {
		return strings.TrimLeft(text, "\n")
	}
	rest := text[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx < 0 {
		return strings.TrimLeft(text, "\n")
	}
	return strings.TrimLeft(rest[idx+len("\n---\n"):], "\n")
}
