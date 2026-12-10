package workspace

import (
	"fmt"
	"sort"
	"strings"
)

// The mask of a node is the set of paths it is allowed to change. It is stated when the node is
// planned ("this node touches auth/** and auth/parse_test.go") and it is checked before the snapshot
// is taken, so a stray file - a lock, a formatter's side effect, a journal written by a stray 'wp'
// run beside the work - is refused at the node that produced it instead of surfacing as a surprise in
// 'wp merge --dry-run', where the only way back is to tear the graph apart.
//
// The matching is git's own: patterns are pathspecs with glob magic, relative to the root of the
// sandbox. That is deliberate. A hand-written matcher would be a second dialect of the language the
// repository already speaks, and --exclude, .gitignore and 'wp merge' all read the first one.

// maskPathspecs renders allowed patterns as include pathspecs. Blank patterns are dropped so that
// --touches "" cannot become a mask that allows everything.
func maskPathspecs(mask []string) []string {
	out := make([]string, 0, len(mask))
	for _, pattern := range mask {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			out = append(out, ":(glob)"+trimmed)
		}
	}
	return out
}

// changedPaths lists the paths the working copy changes: what the snapshot already holds on top of
// base, plus what is waiting in the tree to be staged. It is the set a snapshot would commit, so the
// mask guards the commit rather than an approximation of it.
//
// includes selects the paths to report (nil means everything); wp's own state directory is always
// subtracted, because a snapshot never carries it and a mask should not have to know about it.
func (w *Workspace) changedPaths(dir, base string, includes []string) ([]string, error) {
	if len(includes) == 0 {
		includes = []string{"."}
	}
	seen := map[string]bool{}
	var out []string
	add := func(line string) {
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}

	tail := append([]string{"--"}, includes...)
	tail = append(tail, ":(exclude,top)"+waypointDir)

	// The snapshot the node already holds: a mask must guard the whole change and not only the part
	// that is still unstaged, or a first attempt could smuggle a file past it.
	if base != "" {
		res, err := w.git.Run(nil, dir, append([]string{"diff", "--name-only", base + "..HEAD"}, tail...)...)
		if err != nil {
			return nil, fmt.Errorf("cannot read the change of %s: %w", dir, gitOutputError(res, err))
		}
		for _, line := range strings.Split(res.Out(), "\n") {
			add(strings.TrimSpace(line))
		}
	}

	// The working tree. 'status --porcelain' prefixes every row with a two-letter state and a space,
	// and a rename reports "old -> new": the new path is the one a mask is about.
	res, err := w.git.Run(nil, dir,
		append([]string{"status", "--porcelain", "--untracked-files=all"}, tail...)...)
	if err != nil {
		return nil, fmt.Errorf("cannot read the state of %s: %w", dir, gitOutputError(res, err))
	}
	for _, line := range strings.Split(res.Out(), "\n") {
		if len(line) < 4 {
			continue
		}
		path := strings.TrimSpace(line[2:])
		if i := strings.Index(path, " -> "); i >= 0 {
			path = path[i+4:]
		}
		add(strings.Trim(path, `"`))
	}

	sort.Strings(out)
	return out, nil
}

// PathsOutsideMask returns the changed paths the mask does not allow, sorted and de-duplicated. An
// empty mask reports nothing: a node that stated no scope stays unguarded, as it was before masks.
// SnapshotOutsideMask asks which paths a snapshot changed outside the mask the node now declares.
// The question is between two commits rather than a worktree, because the scope of a node can be
// re-declared after its sandbox is gone - and a rule that only works while the directory exists is
// a rule that stops working at review time.
func (w *Workspace) SnapshotOutsideMask(base, commit string, mask []string) ([]string, error) {
	if base == "" || commit == "" {
		return nil, nil
	}
	allowed := maskPathspecs(mask)
	if len(allowed) == 0 {
		return nil, nil
	}
	all, err := w.diffNames(base, commit, nil)
	if err != nil {
		return nil, err
	}
	within, err := w.diffNames(base, commit, allowed)
	if err != nil {
		return nil, err
	}
	ok := make(map[string]bool, len(within))
	for _, p := range within {
		ok[p] = true
	}
	var outside []string
	for _, p := range all {
		if !ok[p] {
			outside = append(outside, p)
		}
	}
	sort.Strings(outside)
	return outside, nil
}

// diffNames lists the paths one revision range touches, optionally bounded by pathspecs.
func (w *Workspace) diffNames(from, to string, includes []string) ([]string, error) {
	args := append([]string{"diff", "--name-only", from, to}, includes...)
	res, err := w.git.Run(nil, w.root, args...)
	if err != nil {
		return nil, fmt.Errorf("cannot compare %s with %s: %w", from, to, gitOutputError(res, err))
	}
	var out []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

func (w *Workspace) PathsOutsideMask(dir, base string, mask []string) ([]string, error) {
	allowed := maskPathspecs(mask)
	if len(allowed) == 0 {
		return nil, nil
	}
	all, err := w.changedPaths(dir, base, nil)
	if err != nil {
		return nil, err
	}
	within, err := w.changedPaths(dir, base, allowed)
	if err != nil {
		return nil, err
	}
	ok := make(map[string]bool, len(within))
	for _, p := range within {
		ok[p] = true
	}
	var outside []string
	for _, p := range all {
		if !ok[p] {
			outside = append(outside, p)
		}
	}
	return outside, nil
}
