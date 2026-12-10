package workspace

import (
	"strconv"
	"strings"
)

// The diff view of a node. Every command that shows or measures a change goes through these
// options, so the filter an agent asks for is the same filter the numbers are computed with.

// DiffOptions narrows the diff of a node or of an assembly. Exclude holds git pathspec
// patterns ("vendor", "docs", "*.pb.go"): a diff handed to an agent should name the change a
// node made, not the artefacts a build dropped beside it.
type DiffOptions struct {
	// Exclude lists patterns kept out of the diff, the numstat and the size guard of wp merge.
	Exclude []string
}

// Empty reports whether the options describe the whole tree.
func (o DiffOptions) Empty() bool { return len(o.patterns()) == 0 }

// Excluded returns the usable exclude patterns, dropping blanks so that --exclude="" cannot turn
// into a pathspec that excludes everything. It is what wp inspect and wp merge report back.
func (o DiffOptions) Excluded() []string { return o.patterns() }

// patterns returns the usable exclude patterns; Excluded is its exported view.
func (o DiffOptions) patterns() []string {
	out := make([]string, 0, len(o.Exclude))
	for _, pattern := range o.Exclude {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// pathspec renders the "--" tail of a git diff command. The leading "." keeps the paths relative
// to the directory the command runs in, which is what makes one filter work for a sandbox diff
// and for a tree-to-tree comparison.
func (o DiffOptions) pathspec() []string {
	patterns := o.patterns()
	if len(patterns) == 0 {
		return nil
	}
	args := make([]string, 0, len(patterns)+2)
	args = append(args, "--", ".")
	for _, pattern := range patterns {
		args = append(args, ":(exclude)"+pattern)
	}
	return args
}

// FileStat is the numstat of one path.
type FileStat struct {
	Path        string `json:"path"`
	Added       int    `json:"added"`
	Deleted     int    `json:"deleted"`
	Binary      bool   `json:"binary,omitempty"`
	RenamedFrom string `json:"renamed_from,omitempty"`
}

// Lines is what the file changed in absolute line count. A binary blob has none: git refused to
// count it, and inventing a size would defeat the guard.
func (f FileStat) Lines() int {
	if f.Binary {
		return 0
	}
	return f.Added + f.Deleted
}

// DiffSummary is the count a numstat block adds up, which is what wp merge guards against and
// what wp inspect reports beside the patch itself.
type DiffSummary struct {
	Files     int        `json:"files"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Binary    int        `json:"binary"`
	Entries   []FileStat `json:"entries,omitempty"`
}

// Lines is the size of the change in touched lines, the second axis of the guard.
func (s DiffSummary) Lines() int { return s.Additions + s.Deletions }

// Diff returns the patch a node produced against the base it was started from.
func (w *Workspace) Diff(path, base string, opts DiffOptions) (string, error) {
	args := append([]string{"diff", "--no-color", base + "..HEAD"}, opts.pathspec()...)
	return w.gitOut(path, args...)
}

// DiffStat returns the file summary of the same patch, for compact output.
func (w *Workspace) DiffStat(path, base string, opts DiffOptions) (string, error) {
	args := append([]string{"diff", "--no-color", "--stat", base + "..HEAD"}, opts.pathspec()...)
	return w.gitOut(path, args...)
}

// NumStat returns the counted form of the same patch: files, added lines, deleted lines.
func (w *Workspace) NumStat(path, base string, opts DiffOptions) (DiffSummary, error) {
	args := append([]string{"diff", "--numstat", "-z", base + "..HEAD"}, opts.pathspec()...)
	out, err := w.gitOut(path, args...)
	if err != nil {
		return DiffSummary{}, err
	}
	return summarize(out), nil
}

// DiffPatchBetween returns the patch between two commits that are named explicitly. wp inspect
// uses it when the sandbox is already gone: the snapshot of the node is the durable record of
// what the node changed, and it stays readable after a merge or a cleaned release.
func (w *Workspace) DiffPatchBetween(from, to string, opts DiffOptions) (string, error) {
	args := append([]string{"diff", "--no-color", from + ".." + to}, opts.pathspec()...)
	return w.gitOut(w.root, args...)
}

// parseNumStat reads "git diff --numstat -z" records: "<added>\t<deleted>\t<path>" per NUL
// record. A binary file carries "-" where the counts belong, and a rename leaves the path empty
// and names both sides in the two records that follow.
func parseNumStat(raw string) []FileStat {
	records := strings.Split(strings.Trim(raw, "\x00"), "\x00")
	var out []FileStat
	for i := 0; i < len(records); i++ {
		added, deleted, binary, path, ok := splitNumStat(records[i])
		if !ok {
			continue
		}
		file := FileStat{Path: path, Added: added, Deleted: deleted, Binary: binary}
		if path == "" {
			if i+2 >= len(records) {
				continue // a truncated rename record is not a change anyone can name
			}
			file.RenamedFrom = records[i+1]
			file.Path = records[i+2]
			i += 2
		}
		out = append(out, file)
	}
	return out
}

// splitNumStat parses one record. The path is the remainder after the two counts, because a file
// name may itself contain a tab.
func splitNumStat(record string) (added, deleted int, binary bool, path string, ok bool) {
	fields := strings.SplitN(record, "\t", 3)
	if len(fields) < 3 {
		return 0, 0, false, "", false
	}
	if fields[0] == "-" && fields[1] == "-" {
		return 0, 0, true, fields[2], true
	}
	parsedAdded, errAdded := strconv.Atoi(fields[0])
	parsedDeleted, errDeleted := strconv.Atoi(fields[1])
	if errAdded != nil || errDeleted != nil {
		return 0, 0, false, "", false
	}
	return parsedAdded, parsedDeleted, false, fields[2], true
}

// summarize adds a parsed numstat block up. Binary files count as changed paths and never as
// lines: a summary of a text change must not be inflated by a blob git refused to diff.
func summarize(raw string) DiffSummary {
	entries := parseNumStat(raw)
	summary := DiffSummary{Files: len(entries), Entries: entries}
	for _, file := range entries {
		if file.Binary {
			summary.Binary++
			continue
		}
		summary.Additions += file.Added
		summary.Deletions += file.Deleted
	}
	return summary
}
