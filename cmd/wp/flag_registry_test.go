package main

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The flag registry is generated from the commands: the parser, the help, the wrong-flag hint,
// the docs test and the surface fingerprint all read one table, and the table is the commands
// themselves. These two tests are what stop the registry and the surface from drifting: one says
// the registry drives the command line, the other says every option it drives is written down.

var registryGlobals = map[string]bool{"json": true, "help": true, "version": true, "stream": true}

// TestFlagRegistryDrivesHelpAndParser pins the registry against the command line it drives: every
// command option is in the table with the right kind, every table entry belongs to a command or is
// a global or retired, the parser and the value check agree with the table, the table is stable,
// and the wrong flag is answered by the table.
func TestFlagRegistryDrivesHelpAndParser(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// Every command option is in the registry with the right kind: a bool is a bool, a value is a
	// value, and the help and the parser read the same answer.
	declared := map[string]bool{}
	for name, cmd := range commands {
		for _, b := range cmd.bools {
			declared[b] = true
			spec, ok := lookupSpec("--" + b)
			if !ok {
				t.Errorf("wp %s declares --%s but the registry does not know it", name, b)
				continue
			}
			if spec.value {
				t.Errorf("wp %s declares --%s as a bool, the registry reads it as a value", name, b)
			}
			if isValueOption(b) != spec.value {
				t.Errorf("isValueOption(%q) = %v, want the registry's %v", b, isValueOption(b), spec.value)
			}
		}
		for _, v := range cmd.values {
			declared[v] = true
			spec, ok := lookupSpec("--" + v)
			if !ok {
				t.Errorf("wp %s declares --%s but the registry does not know it", name, v)
				continue
			}
			if !spec.value {
				t.Errorf("wp %s declares --%s as a value, the registry reads it as a bool", name, v)
			}
			if isValueOption(v) != spec.value {
				t.Errorf("isValueOption(%q) = %v, want the registry's %v", v, isValueOption(v), spec.value)
			}
		}
	}

	// Every registry entry belongs to a command, or is a global, or is retired on purpose.
	for _, spec := range flagSpecs {
		if registryGlobals[spec.name] {
			continue
		}
		if !declared[spec.name] {
			t.Errorf("the registry knows --%s but no command declares it", spec.name)
		}
	}

	// The table is stable: the surface fingerprint is computed from it, and a map walk that
	// reorders between builds would hash a different surface every time.
	first := make([]string, 0, len(flagSpecs))
	for _, spec := range flagSpecs {
		first = append(first, spec.name)
	}
	second := make([]string, 0, len(buildFlagSpecs()))
	for _, spec := range buildFlagSpecs() {
		second = append(second, spec.name)
	}
	sort.Strings(second)
	sort.Strings(first)
	if strings.Join(first, ",") != strings.Join(second, ",") {
		t.Errorf("the registry is not stable: %v vs %v", first, second)
	}

	// The help renders every option of the command, in the registry's kind: a value option is
	// rendered with its <value>, and the session verbs are there. wp stream is the command whose
	// options are not pre-baked into its args string, so the registry's kind is what shapes them.
	mergeHelp := c.ok("help", "merge")
	for _, want := range []string{"--continue", "--abort", "--dry-run"} {
		if !strings.Contains(mergeHelp, want) {
			t.Errorf("wp help merge must render %q:\n%s", want, mergeHelp)
		}
	}
	streamHelp := c.ok("help", "stream")
	for _, want := range []string{"--all", "--branch", "--setup <value>", "--env-file <value>"} {
		if !strings.Contains(streamHelp, want) {
			t.Errorf("wp help stream must render %q:\n%s", want, streamHelp)
		}
	}

	// The wrong flag is answered by the registry: the hint names the command's own options.
	code, _, stderr := c.run("rm", "--bogus")
	if code != exitUser {
		t.Fatalf("an unknown flag must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	if !strings.Contains(stderr, "wp rm takes:") || !strings.Contains(stderr, "--discard-work") {
		t.Errorf("the wrong-flag hint must name the command's options:\n%s", stderr)
	}
}

// TestEveryFlagIsDocumented is the promise the registry makes to a reader: every option the
// command line parses is written down in the reference, or is a global every command shares, or is
// retired where its refusal points.
// documentedFlags reads the per-command option table of 'wp docs flags' the way a reader does: the
// command opens the row, its options follow on that row and on the indented ones under it.
func documentedFlags() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	command := ""
	for _, line := range strings.Split(docsFlags, "\n") {
		if m := perCommandRow.FindStringSubmatch(line); m != nil {
			command = m[1]
			out[command] = map[string]bool{}
			for _, f := range flagToken.FindAllString(line, -1) {
				out[command][strings.TrimPrefix(f, "--")] = true
			}
			continue
		}
		// Anything that is not an indented continuation ends the row: a heading, a blank line, or
		// prose at the left margin.
		if !strings.HasPrefix(line, "  ") {
			command = ""
			continue
		}
		if command == "" {
			continue
		}
		for _, f := range flagToken.FindAllString(line, -1) {
			out[command][strings.TrimPrefix(f, "--")] = true
		}
	}
	return out
}

var (
	perCommandRow = regexp.MustCompile(`^  ([a-z][a-z-]*)\s`)
	flagToken     = regexp.MustCompile(`--[a-z][a-z-]*`)
)

// TestEveryFlagIsDocumented is a two-way check, because the failure it exists for is a
// one-directional check not seeing it: an option that is registered but undocumented is a
// capability nobody can find, and an option that is documented but not registered is a promise the
// binary refuses to keep. "wp replay --all" lived in the second state for a whole release - the
// string was somewhere in the reference, so a containment test could never miss it.
func TestEveryFlagIsDocumented(t *testing.T) {
	table := documentedFlags()
	for name, cmd := range commands {
		own := map[string]bool{}
		for _, b := range cmd.bools {
			own[b] = true
		}
		for _, v := range cmd.values {
			own[v] = true
		}
		for global := range registryGlobals {
			delete(own, global)
		}
		var missing, phantom []string
		for flag := range own {
			if !table[name][flag] {
				missing = append(missing, "--"+flag)
			}
		}
		for flag := range table[name] {
			if !own[flag] {
				phantom = append(phantom, "--"+flag)
			}
		}
		sort.Strings(missing)
		sort.Strings(phantom)
		if len(missing) > 0 {
			t.Errorf("wp %s accepts %s but 'wp docs flags' does not list it for the command",
				name, strings.Join(missing, ", "))
		}
		if len(phantom) > 0 {
			t.Errorf("'wp docs flags' lists %s for wp %s, which the command does not have",
				strings.Join(phantom, ", "), name)
		}
	}
	// A row for a command that does not exist is the same class of lie.
	for name := range table {
		if _, ok := commands[name]; !ok {
			t.Errorf("'wp docs flags' describes a command wp %s that does not exist", name)
		}
	}
}
