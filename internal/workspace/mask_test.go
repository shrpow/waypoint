package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

// The mask is the scope of a node stated before the work: a change that reaches outside it is refused
// at the node that made it, not at the merge where nobody can untangle it.

func TestPathsOutsideMask(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	sandbox := prepareSandbox(t, w, dir, "feat-mask", "aa11bb22")

	// The shapes a real sandbox collects: a file the mask names, a file it does not, a file in a
	// subtree a single-star pattern does not reach, and a tracked file the node edited.
	write(t, sandbox, "auth/parse.go", "package auth\n")
	write(t, sandbox, "auth/parse_test.go", "package auth\n")
	write(t, sandbox, "nested/deep/log.go", "package deep\n")
	write(t, sandbox, "coverage.out", "noise\n")
	write(t, sandbox, "base.txt", "the base file, edited\n")

	cases := []struct {
		name    string
		mask    []string
		outside []string
		inside  []string
		none    bool
	}{
		{
			name: "no mask guards nothing",
			mask: nil,
			none: true,
		},
		{
			name: "blank patterns are not a wildcard",
			mask: []string{"  "},
			none: true,
		},
		{
			name:    "one subtree",
			mask:    []string{"auth/**"},
			outside: []string{"base.txt", "coverage.out", "nested/deep/log.go"},
			inside:  []string{"auth/parse.go", "auth/parse_test.go"},
		},
		{
			name:    "several patterns",
			mask:    []string{"auth/**", "base.txt"},
			outside: []string{"coverage.out", "nested/deep/log.go"},
			inside:  []string{"auth/parse.go", "base.txt"},
		},
		{
			name:    "a single star does not cross a directory",
			mask:    []string{"*"},
			outside: []string{"nested/deep/log.go", "auth/parse.go"},
			inside:  []string{"base.txt", "coverage.out"},
		},
		{
			name:    "a deep pattern and an extension",
			mask:    []string{"auth/**", "nested/**", "*.out"},
			outside: []string{"base.txt"},
			inside:  []string{"auth/parse.go", "nested/deep/log.go", "coverage.out"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := w.PathsOutsideMask(sandbox, base, tc.mask)
			if err != nil {
				t.Fatalf("mask check: %v", err)
			}
			if tc.none {
				// An empty mask is the absence of a guard: no answer, no error.
				if len(got) != 0 {
					t.Errorf("an unbounded mask reported %v, want nothing", got)
				}
				return
			}
			for _, want := range tc.outside {
				if !contains(got, want) {
					t.Errorf("mask %v does not cover %q, so it must be reported; got %v", tc.mask, want, got)
				}
			}
			for _, keep := range tc.inside {
				if contains(got, keep) {
					t.Errorf("mask %v covers %q, it must not be reported; got %v", tc.mask, keep, got)
				}
			}
		})
	}
}

// TestPathsOutsideMaskGuardsTheSnapshot covers the case a mask exists to stop: the stray file was
// committed in an earlier attempt, so it is no longer in the working tree but it is still in the
// snapshot the node would merge.
func TestPathsOutsideMaskGuardsTheSnapshot(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	sandbox := prepareSandbox(t, w, dir, "feat-snap", "bb22cc33")

	write(t, sandbox, "auth/parse.go", "package auth\n")
	if _, err := w.Snapshot(sandbox, "wp(feat-snap/bb22cc33): snapshot attempt 1", false); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// The junk is inside that snapshot, and then it is deleted from the tree: what is left to notice
	// is only the change the branch already carries.
	write(t, sandbox, "notes.tmp", "noise\n")
	if _, err := w.Snapshot(sandbox, "wp(feat-snap/bb22cc33): snapshot attempt 2", true); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if err := os.Remove(filepath.Join(sandbox, "notes.tmp")); err != nil {
		t.Fatalf("remove: %v", err)
	}

	outside, err := w.PathsOutsideMask(sandbox, base, []string{"auth/**"})
	if err != nil {
		t.Fatalf("mask check: %v", err)
	}
	if !contains(outside, "notes.tmp") {
		t.Errorf("a path committed into the snapshot escaped the mask: %v", outside)
	}
	if contains(outside, "auth/parse.go") {
		t.Errorf("the allowed path was reported: %v", outside)
	}
}
