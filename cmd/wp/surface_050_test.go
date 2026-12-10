package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The surface of 0.5.0 was cut in three places - a verb removed, a verb renamed, and a museum of
// accepted-but-refused options deleted. This test is the review of that cut, written down so the
// next release cannot quietly undo it: the pinned golden has to agree with the registry, the two
// ways to ask for the version have to answer identically, and the names that were cut stay cut.

func TestSurfacePinsThe050Dictionary(t *testing.T) {
	golden := readRepoFile(t, "cmd/wp/testdata/surface.golden")
	lines := strings.Split(golden, "\n")

	// The verbs a reader can type, and the ones that must not reappear.
	commands := map[string]bool{}
	inCommands := false
	for _, line := range lines {
		switch {
		case line == "# commands":
			inCommands = true
			continue
		case strings.HasPrefix(line, "# "):
			inCommands = false
		case inCommands && line != "":
			commands[line] = true
		}
	}
	for _, gone := range []string{"check", "clone", "push", "plan"} {
		if commands[gone] {
			t.Errorf("the surface still pins a command wp %s", gone)
		}
	}
	for _, kept := range []string{"init", "add", "start", "verify", "status", "next", "graph",
		"inspect", "merge", "link", "pick", "fork", "diff", "fsck", "history", "logs", "edit",
		"rm", "approve", "replay", "stream", "docs", "version"} {
		if !commands[kept] {
			t.Errorf("the surface lost the command wp %s", kept)
		}
	}
	// Both directions, because a golden that only forbids extras still lets a deleted verb vanish
	// from the file silently: every registered command is pinned, and nothing pinned is unregistered.
	for name := range commands {
		if name != "help" {
			if _, ok := registryCommands()[name]; !ok {
				t.Errorf("the golden pins wp %s, which the registry does not have", name)
			}
		}
	}
	for name := range registryCommands() {
		if name == "help" {
			continue
		}
		if !commands[name] {
			t.Errorf("wp %s is registered but not pinned in the surface golden", name)
		}
	}
}

// registryCommands is the command table the binary actually serves.
func registryCommands() map[string]*command { return commands }

func TestVersionAnswersOneWay(t *testing.T) {
	c := newGoProject(t)

	flag := c.json("--json", "--version")
	verb := c.json("--json", "version")
	// The identity fields must be present and identical. "commit" and "built" are stamped by the
	// linker, so a test binary legitimately reports them as unknown - which is exactly why the
	// release notes quote the whole line instead of trusting one field.
	for _, key := range []string{"wp_version", "contract", "surface_hash", "commit", "go", "built"} {
		if flag[key] != verb[key] {
			t.Errorf("%s differs: 'wp --version' = %v, 'wp version' = %v", key, flag[key], verb[key])
		}
	}
	for _, key := range []string{"wp_version", "contract", "surface_hash"} {
		if flag[key] == nil || flag[key] == "" {
			t.Errorf("%s is empty in the version report: %v", key, flag)
		}
	}
	text := c.ok("--version")
	if !strings.Contains(text, version) {
		t.Errorf("the text report must carry the release: %s", text)
	}
	if strings.Contains(text, "{") {
		t.Errorf("the text report printed a document:\n%s", text)
	}
}

func TestRetiredNamesStayOutOfTheParser(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// Muscle memory from 0.3.x and 0.4.0 gets one answer from one mechanism: the unknown-flag hint,
	// which is the registry speaking. No command carries a private refusal for a dead spelling.
	for _, args := range [][]string{
		{"status", "--oneline"}, {"merge", "--force"}, {"fork", "x", "y", "--limit", "2"},
	} {
		code, _, stderr := c.run(args...)
		if code == exitOK || !strings.Contains(stderr, "flag provided but not defined") {
			t.Errorf("wp %v: %d\n%s", args, code, stderr)
		}
		if strings.Contains(stderr, "is gone") || strings.Contains(stderr, "is retired") {
			t.Errorf("wp %v still carries a bespoke refusal: %s", args, stderr)
		}
	}
	var specNames []string
	for _, spec := range flagSpecs {
		specNames = append(specNames, spec.name)
	}
	joined := strings.Join(specNames, ",")
	for _, gone := range []string{"oneline", "limit"} {
		if strings.Contains(joined, gone) {
			t.Errorf("the flag registry still holds %q", gone)
		}
	}
}

// TestVersionDocumentShape guards the envelope the release notes and the dogfooding scripts read.
func TestVersionDocumentShape(t *testing.T) {
	c := newGoProject(t)
	raw := c.ok("--json", "version")
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("the JSON version report does not parse: %v\n%s", err, raw)
	}
	for _, key := range []string{"ok", "command", "wp_version", "contract", "surface_hash", "go"} {
		if _, present := doc[key]; !present {
			t.Errorf("the version document has no %q: %v", key, doc)
		}
	}
}
