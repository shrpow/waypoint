package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"runtime/debug"
	"sort"
	"strings"
)

// A version number is a promise about behaviour, not a fingerprint of a build: two binaries can
// both say "0.2.0" while one of them knows a flag the other refuses. wp is typed by agents and
// piped into scripts, so it has to answer "which wp is this?" with something that moves when the
// answer would change - and it has to answer it in one command.

// surfaceFingerprint describes the interface as an agent meets it: every command with the
// arguments and the options it takes, every global option, every limit that can be moved. Command
// summaries are deliberately absent - rewording help text is not a change in what can be typed.
func surfaceFingerprint(cmds []*command, flags []flagSpec, limits []string) string {
	byName := make(map[string]*command, len(cmds))
	names := make([]string, 0, len(cmds))
	for _, c := range cmds {
		byName[c.name] = c
		names = append(names, c.name)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		c := byName[name]
		fmt.Fprintf(&b, "cmd|%s|group=%s|args=%s|bools=%s|values=%s|repo=%v\n",
			name, c.group, c.args, strings.Join(c.bools, ","), strings.Join(c.values, ","),
			c.needsRepo)
	}
	for _, f := range flags {
		fmt.Fprintf(&b, "flag|%s|alias=%s|value=%v\n", f.name, f.alias, f.value)
	}
	for _, name := range limits {
		fmt.Fprintf(&b, "limit|%s\n", name)
	}
	return b.String()
}

// surfaceHash is the short form of the fingerprint: eight hex digits tell apart any two interfaces
// wp will ever ship, and stay short enough to paste into a report.
func surfaceHash() string {
	sum := sha256.Sum256([]byte(surfaceFingerprint(registeredCommands(), flagSpecs, limitFlags)))
	return hex.EncodeToString(sum[:])[:8]
}

// registeredCommands lists the command table in map order; the fingerprint sorts it.
func registeredCommands() []*command {
	out := make([]*command, 0, len(commands))
	for _, c := range commands {
		out = append(out, c)
	}
	return out
}

// buildIdentity is what Go stamped into this executable: the commit it was built from, when that
// commit was made, and whether the tree was dirty at the time. It is the only field that separates
// two builds of the same release that differ in nothing but a word of output - which is exactly the
// drift a version number hides. "unknown" means the binary was built outside a git checkout or with
// -buildvcs=false, and that is reported rather than guessed at.
func buildIdentity() (commit, built string, modified bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown", "", false
	}
	commit = "unknown"
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			if len(setting.Value) >= 8 {
				commit = setting.Value[:8]
			} else if setting.Value != "" {
				commit = setting.Value
			}
		case "vcs.time":
			built = strings.TrimSuffix(setting.Value, "Z")
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	return commit, built, modified
}

// versionReport is everything this binary knows about itself, in the few fields a reader can act on.
//
// The release number is a promise; the contract revision, the surface hash and the commit are facts.
// The template hash is not listed beside the revision because it is the revision's own second half,
// and "modified" is not listed because a build that differs from its commit is a build the reader
// cannot do anything about - the commit and the date already say which build this is.
func versionReport() map[string]any {
	commit, built, _ := buildIdentity()
	return map[string]any{
		"wp_version":   version,
		"go":           runtimeVersion(),
		"contract":     agentsRevision(),
		"surface_hash": surfaceHash(),
		"commit":       commit,
		"built":        built,
	}
}

// writeVersionText prints the report for a human: ONE identity line, so that a screenshot answers
// "which wp is this" without being parsed, and without a fourth column arguing about what "(dirty)"
// means for a build the reader did not make.
func writeVersionText(w io.Writer) {
	commit, built, _ := buildIdentity()
	fmt.Fprintf(w, "wp %s contract %s surface %s commit %s",
		version, agentsRevision(), surfaceHash(), orEmpty(commit, "unknown"))
	if built != "" {
		fmt.Fprintf(w, " built %s", built)
	}
	fmt.Fprintf(w, " go %s\n", runtimeVersion())
}

// printVersion serves both "wp version" and "wp --version", which must not disagree.
func (a *app) printVersion(jsonOut bool) {
	if jsonOut {
		_ = a.emit("version", versionReport())
		return
	}
	writeVersionText(a.stdout)
}
