package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// wp version has to distinguish two builds that carry the same version number. The version string
// is a promise; the contract revision and the surface hash are facts about the binary in hand.

var surfacePattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

func TestVersionNamesTheBuildNotJustTheRelease(t *testing.T) {
	c := newGoProject(t)

	doc := c.json("version", "--json")
	if doc["wp_version"] != version {
		t.Errorf("wp_version = %v, want %q", doc["wp_version"], version)
	}
	if doc["contract"] != agentsRevision() {
		t.Errorf("contract = %v, want %s", doc["contract"], agentsRevision())
	}
	// The template hash is not a field of its own: it is the second half of "contract", and a second
	// name for one fact is a second way to report it inconsistently.
	if _, present := doc["template_hash"]; present {
		t.Errorf("template_hash = %v, want it folded into contract (%v)", doc["template_hash"], doc["contract"])
	}
	surface, _ := doc["surface_hash"].(string)
	if !surfacePattern.MatchString(surface) {
		t.Errorf("surface_hash = %q, want eight hex digits", surface)
	}
	if goVer, _ := doc["go"].(string); !strings.HasPrefix(goVer, "1.") {
		t.Errorf("go = %q, want the runtime version without its prefix", goVer)
	}

	// The build stamp is the field that separates two builds of the same release whose only
	// difference is a word of output. It comes from the toolchain, so it is either a real commit or
	// the honest "unknown" of a build made outside a checkout.
	commit, _ := doc["commit"].(string)
	if commit != "unknown" && !surfacePattern.MatchString(commit) {
		t.Errorf("commit = %q, want eight hex digits or %q", commit, "unknown")
	}
	built, _ := doc["built"].(string)
	if (commit != "unknown") != (built != "") {
		t.Errorf("commit = %q with built = %q, want them present together", commit, built)
	}
	// "modified" is gone: a build that differs from its commit is not something the reader can act
	// on, and the commit plus the build date already identify the binary in front of them.
	if value, present := doc["modified"]; present {
		t.Errorf("modified = %v, want the field dropped", value)
	}

	human := c.ok("version")
	for _, want := range []string{"wp " + version, "contract " + agentsRevision(), "surface " + surface, "commit "} {
		if !strings.Contains(human, want) {
			t.Errorf("human version output is missing %q:\n%s", want, human)
		}
	}
	// One identity line, no "(dirty)" commentary: a screenshot of a terminal answers the question.
	if lines := strings.Split(strings.TrimRight(human, "\n"), "\n"); len(lines) != 1 {
		t.Errorf("wp version printed %d lines, want the one report:\n%s", len(lines), human)
	}
	if strings.Contains(human, "dirty") {
		t.Errorf("the working-tree state of the build is not the reader's business:\n%s", human)
	}

	// "wp --version" is the same answer, in the shape the caller asked for. A build that could only
	// be told apart by a subcommand would not be told apart at all.
	flagged := c.ok("--version")
	if flagged != human {
		t.Errorf("wp --version and wp version disagree:\n%s\n---\n%s", flagged, human)
	}
	viaFlag := c.json("--json", "--version")
	if viaFlag["contract"] != agentsRevision() || viaFlag["surface_hash"] != surface {
		t.Errorf("wp --json --version = %v, want the same report", viaFlag)
	}
	if viaFlag["command"] != "version" || viaFlag["ok"] != true {
		t.Errorf("wp --json --version must still be an envelope: %v", viaFlag)
	}
}

func TestVersionAgreesWithEveryOtherReportOfIdentity(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	reported := c.json("version", "--json")["contract"]
	// The status warning, the init state and the version report all speak one revision string, or
	// an agent reading two of them draws a wrong conclusion.
	status := c.json("status", "--json")
	if status["contract"] != reported {
		t.Errorf("status contract = %v, version says %v", status["contract"], reported)
	}
	if status["contract_outdated"] != false {
		t.Error("a contract this build just wrote cannot be outdated")
	}
	if init := c.json("init", "--json"); init["contract"] != reported {
		t.Errorf("init contract = %v, version says %v", init["contract"], reported)
	}
}

// The surface hash is only worth printing if it moves when the interface does, and stays still
// when it does not. Reworded help is not a new interface; a flag that appeared or vanished is.
func TestSurfaceFingerprintTracksTheInterfaceNotTheProse(t *testing.T) {
	real := surfaceFingerprint(registeredCommands(), flagSpecs, limitFlags)

	for _, want := range []string{"cmd|rm|", "cmd|inspect|", "flag|exclude|", "limit|max-files\n"} {
		if !strings.Contains(real, want) {
			t.Errorf("the fingerprint is missing %q", want)
		}
	}
	if strings.Contains(real, "max-bytes") {
		t.Error("a removed flag must leave the fingerprint, or it does not identify the build")
	}

	// Dropping a flag changes it.
	oneFewer := make([]flagSpec, 0, len(flagSpecs))
	for _, f := range flagSpecs {
		if f.name != "exclude" {
			oneFewer = append(oneFewer, f)
		}
	}
	if surfaceFingerprint(registeredCommands(), oneFewer, limitFlags) == real {
		t.Error("removing a flag did not change the surface")
	}

	// Adding one back under a different name changes it too, and so does changing its shape.
	renamed := make([]flagSpec, len(flagSpecs))
	copy(renamed, flagSpecs)
	for i := range renamed {
		if renamed[i].name == "exclude" {
			renamed[i].value = false
		}
	}
	if surfaceFingerprint(registeredCommands(), renamed, limitFlags) == real {
		t.Error("turning --exclude into a boolean did not change the surface")
	}

	// A command that disappears changes the answer; its stub marker would too.
	commands := registeredCommands()
	withoutRm := make([]*command, 0, len(commands))
	for _, cmd := range commands {
		if cmd.name != "rm" {
			withoutRm = append(withoutRm, cmd)
		}
	}
	if surfaceFingerprint(withoutRm, flagSpecs, limitFlags) == real {
		t.Error("removing a command did not change the surface")
	}

	// Prose is not interface. The copies matter: registeredCommands hands out the live table, and a
	// test that edited it in place would change every later assertion in the binary.
	rewritten := make([]*command, 0, len(commands))
	for _, cmd := range commands {
		clone := *cmd
		if clone.name == "rm" {
			clone.summary = "delete a node and whatever waits for it"
		}
		rewritten = append(rewritten, &clone)
	}
	if surfaceFingerprint(rewritten, flagSpecs, limitFlags) != real {
		t.Error("rewording a summary changed the surface")
	}
	// The typed shape does count: this is what an agent reads before typing anything.
	if !strings.Contains(real, "cmd|rm|") || !strings.Contains(real, "args=<id> [--force]") {
		t.Errorf("the fingerprint must record the arguments of each command:\n%s", real)
	}
	for _, cmd := range registeredCommands() {
		if cmd.name == "rm" && cmd.summary == "delete a node and whatever waits for it" {
			t.Error("the test leaked its edit into the live command table")
		}
	}
}

// TestScenarioStatusHintsToRefreshContract is the other half of the same promise: when the contract
// in the repository is older than the binary, every read says so and names the one command that fixes
// it - so an agent never has to guess whether the rules it is reading are the rules it is typed under.
func TestScenarioStatusHintsToRefreshContract(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	// A contract line that cannot be this build's: the version moves, the template hash is left alone.
	path := filepath.Join(c.dir, ".waypoint", "AGENTS.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	// The comparison is on the template hash, not on the release number: a rebuild of the same rules
	// must not nag. So the edit below changes the hash, which is what "the rules moved" means.
	stale := strings.Replace(string(raw), "revision: "+agentsRevision(), "revision: 0.2.0+deadbeef", 1)
	if stale == string(raw) {
		t.Skip("the contract no longer carries the revision line this test writes")
	}
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatalf("write stale contract: %v", err)
	}

	for _, args := range [][]string{{"status"}, {"next"}} {
		code, _, stderr := c.run(args...)
		if code != exitOK {
			t.Fatalf("wp %v exited %d\n%s", args, code, stderr)
		}
		if !strings.Contains(stderr, "wp init --force") {
			t.Errorf("wp %v must name the command that refreshes the contract:\n%s", args, stderr)
		}
		if !strings.Contains(stderr, "older than this wp") {
			t.Errorf("wp %v must say what is out of date:\n%s", args, stderr)
		}
	}

	// Both documents carry the flag, so a script can branch on it without parsing prose.
	for _, doc := range []map[string]any{c.json("status", "--json"), c.json("next", "--json")} {
		if doc["contract_outdated"] != true {
			t.Errorf("contract_outdated = %v, want true: %v", doc["contract_outdated"], doc["contract"])
		}
		if doc["contract"] != agentsRevision() {
			t.Errorf("the document reports the binary's revision %v, want %s", doc["contract"], agentsRevision())
		}
	}

	// The repair works: 'wp init --force' rewrites the file and the warning goes away.
	c.ok("init", "--force")
	if _, _, stderr := c.run("status"); strings.Contains(stderr, "contract") {
		t.Errorf("after refreshing, the warning must be silent:\n%s", stderr)
	}
	if got := c.json("status", "--json")["contract_outdated"]; got == true {
		t.Error("the document still reports the contract as outdated")
	}
}
