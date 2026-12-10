package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// The ignore block wp writes into .gitignore, in the order git reads it: the last matching pattern
// wins, so the negations have to come after the rule they open.
//
// It is one rule over the directory CONTENTS rather than four rules over four known names, for two
// reasons. A list of names is a list of surprises: every artefact wp grows in a later release
// (config.local, caches, scratch exports) would land untracked in the developer's 'git status' until
// somebody added another line. And ignoring the directory itself would be fatal in the other
// direction: git does not descend into an excluded directory, so no '!' rule could bring back the two
// things that DO belong in the repository - the agent contract and the archived journals, which are
// the durable history this tool exists to keep.
// ignoreHeader labels the section, so a reader of .gitignore knows who wrote these lines and may
// delete them without guessing.
const ignoreHeader = "# wp: stream state is local; the contract and archived journals are tracked"

var ignoreBlock = []string{
	dirName + "/*",
	"!" + dirName + "/AGENTS.md",
	"!" + dirName + "/archive/",
	"!" + dirName + "/" + configName,
	dirName + "/archive/*.lock",
}

// inIgnoreBlock reports whether a line is one of the rules wp writes today.
func inIgnoreBlock(line string) bool {
	for _, rule := range ignoreBlock {
		if rule == line {
			return true
		}
	}
	return false
}

// legacyIgnoreEntries are the lines wp 0.2.0 wrote: four names, all of which the block above covers.
// They are removed on migration rather than kept beside it, because two generations of rules for one
// directory read as two answers to one question - and the old list left every live journal trackable.
var legacyIgnoreEntries = map[string]bool{
	dirName + "/active":         true,
	dirName + "/worktrees/":     true,
	dirName + "/worktrees":      true,
	dirName + "/streams/":       true,
	dirName + "/streams":        true,
	dirName + "/streams/*.lock": true,
	dirName + "/archive/*.lock": true,
}

// updateGitignore brings .gitignore to the current block and reports what it did in the words the
// command prints: "created", "already ignored", "added ..." or "rewrote the wp block".
//
// A file wp did not write is never reordered, reformatted or merged: if the rules are already there,
// wp says so and keeps its hands off the developer's file. Editing someone else's .gitignore quietly
// was the one surprise of a whole dogfooding run, so every change here is announced, and only ever to
// lines that carry wp's own names.
func updateGitignore(l layout) (string, error) {
	raw, err := os.ReadFile(l.gitignore())
	if errors.Is(err, os.ErrNotExist) {
		content := ignoreHeader + "\n"
		for _, line := range ignoreBlock {
			content += line + "\n"
		}
		if werr := os.WriteFile(l.gitignore(), []byte(content), 0o644); werr != nil {
			return "", errf(CodeIO, "cannot create .gitignore: %v", werr)
		}
		return fmt.Sprintf("created, %d rules", len(ignoreBlock)), nil
	}
	if err != nil {
		return "", errf(CodeIO, "cannot read .gitignore: %v", err)
	}

	lines := strings.Split(string(raw), "\n")
	kept := make([]string, 0, len(lines))
	present := map[string]bool{}
	removed := 0
	hasHeader := false
	for _, line := range lines {
		key := strings.TrimSpace(strings.Split(line, "#")[0])
		switch {
		case key == "" && strings.HasPrefix(strings.TrimSpace(line), "#"):
			// wp's own section comment is kept in place; anything else is the developer's and stays
			// exactly where it is too.
			if strings.HasPrefix(strings.TrimSpace(line), "# wp:") {
				if hasHeader {
					continue // one label is enough: the duplicates are dropped below
				}
				hasHeader = true
			}
			kept = append(kept, line)
		case key == "":
			kept = append(kept, line)
		case inIgnoreBlock(key):
			present[key] = true
			kept = append(kept, line)
		case legacyIgnoreEntries[key]:
			// A legacy wp rule: dropped here and re-added below in the block's own order. The blank
			// gap it leaves keeps the developer's sections in shape.
			removed++
		default:
			present[key] = true
			kept = append(kept, line)
		}
	}

	var missing []string
	for _, rule := range ignoreBlock {
		if !present[rule] {
			missing = append(missing, rule)
		}
	}
	if len(missing) == 0 && removed == 0 {
		return "already ignored", nil
	}

	out := strings.Join(kept, "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if !hasHeader {
		out += ignoreHeader + "\n"
	}
	for _, rule := range missing {
		out += rule + "\n"
	}
	if werr := os.WriteFile(l.gitignore(), []byte(out), 0o644); werr != nil {
		return "", errf(CodeIO, "cannot update .gitignore: %v", werr)
	}
	switch {
	case removed > 0:
		return fmt.Sprintf("rewrote the wp block (-%d legacy, +%d rules)", removed, len(missing)), nil
	case len(missing) > 0:
		return "added " + strings.Join(missing, ", "), nil
	default:
		return "already ignored", nil
	}
}
