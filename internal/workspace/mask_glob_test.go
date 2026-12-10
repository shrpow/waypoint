package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The mask grammar is git's glob pathspec, and the two wildcards differ in a way that costs time when
// it is not written down: '*' stops at a directory separator, '**' crosses it. A node declared with
// --touches 'cmd/wp/*' does not own cmd/wp/testdata/, and the refusal that says so is worth more than
// the surprise at merge time.

func TestMaskDoubleStarReachesSubdirectories(t *testing.T) {
	const tree = "pkg/a.go pkg/deep/b.go pkg/deep/deeper/c.go other/d.go"
	cases := []struct {
		name    string
		pattern string
		inside  []string // paths the mask admits, so they are never reported outside
		outside []string // paths the mask does not reach
	}{
		{
			name:    "one star stops at the separator",
			pattern: "pkg/*",
			inside:  []string{"pkg/a.go"},
			outside: []string{"pkg/deep/b.go", "pkg/deep/deeper/c.go", "other/d.go"},
		},
		{
			name:    "double star crosses it",
			pattern: "pkg/**",
			inside:  []string{"pkg/a.go", "pkg/deep/b.go", "pkg/deep/deeper/c.go"},
			outside: []string{"other/d.go"},
		},
		{
			name:    "a directory prefix is not recursive either",
			pattern: "pkg/deep/*",
			inside:  []string{"pkg/deep/b.go"},
			outside: []string{"pkg/a.go", "pkg/deep/deeper/c.go", "other/d.go"},
		},
		{
			name:    "double star in the middle reaches a suffix at any depth",
			pattern: "pkg/**/*_test.go",
			inside:  nil,
			outside: []string{"pkg/a.go", "pkg/deep/b.go", "pkg/deep/deeper/c.go", "other/d.go"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := maskedTree(t, tree)
			ws := New(CLIGit{}, dir)
			// Touch every file in the tree, then ask which of them the declared mask does not own.
			for _, path := range strings.Fields(tree) {
				writeAt(t, dir, path, "// touched\n")
			}
			out, err := ws.PathsOutsideMask(dir, "HEAD", []string{tc.pattern})
			if err != nil {
				t.Fatalf("PathsOutsideMask: %v", err)
			}
			sort.Strings(out)
			got := strings.Join(out, " ")
			for _, path := range tc.outside {
				if !strings.Contains(got, path) {
					t.Errorf("%q should be outside the mask %q, got: %v", path, tc.pattern, out)
				}
			}
			for _, path := range tc.inside {
				if strings.Contains(got, path) {
					t.Errorf("%q should be inside the mask %q, got: %v", path, tc.pattern, out)
				}
			}
		})
	}

	// The pathspec form is the reason both behaviours hold: git's own glob magic, not a hand-rolled
	// matcher that would have to be kept in step with the two wildcards.
	specs := maskPathspecs([]string{"pkg/**", " src/* ", ""})
	if strings.Join(specs, " ") != ":(glob)pkg/** :(glob)src/*" {
		t.Errorf("maskPathspecs = %v, want glob pathspecs with blanks dropped", specs)
	}
}

// maskedTree builds a repository with the given space-separated file list committed.
func maskedTree(t *testing.T, files string) string {
	t.Helper()
	dir := t.TempDir()
	gitRun := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitRun("init", "-q", "-b", "main")
	gitRun("config", "user.email", "wp@test")
	gitRun("config", "user.name", "wp test")
	for _, path := range strings.Fields(files) {
		writeAt(t, dir, path, "package x\n")
	}
	gitRun("add", "-A")
	gitRun("commit", "-qm", "tree")
	return dir
}

func writeAt(t *testing.T, dir, path, body string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
