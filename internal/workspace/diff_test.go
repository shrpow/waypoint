package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The diff view and the sandbox cleanup primitive. Both are the plumbing the CLI builds on:
// wp inspect filters and counts a patch, wp replay --clean hands a sandbox back to the graph.

func TestPathspecRendersGitExcludePatterns(t *testing.T) {
	if (DiffOptions{}).pathspec() != nil {
		t.Error("an empty filter must not add a pathspec")
	}
	if (DiffOptions{Exclude: []string{"", "  "}}).pathspec() != nil {
		t.Error("a blank pattern must not exclude the whole tree")
	}
	if (DiffOptions{Exclude: []string{"vendor"}}).Empty() {
		t.Error("a real filter must not report an empty DiffOptions")
	}
	got := strings.Join((DiffOptions{Exclude: []string{"vendor", "*.pb.go"}}).pathspec(), " ")
	want := "-- . :(exclude)vendor :(exclude)*.pb.go"
	if got != want {
		t.Errorf("pathspec = %q, want %q", got, want)
	}
}

func TestParseNumStatReadsGitRecords(t *testing.T) {
	// The exact "git diff --numstat -z" shape: one record per NUL, and a rename that leaves the
	// path empty and names both sides in the records that follow. Binary blobs carry "-".
	raw := "3\x091\x09a.go\x007\x090\x09\x00old.go\x00new.go\x00-\x09-\x09blob.bin\x00"
	files := parseNumStat(raw)
	if len(files) != 3 {
		t.Fatalf("parsed %d records: %+v", len(files), files)
	}
	if files[0].Path != "a.go" || files[0].Added != 3 || files[0].Deleted != 1 || files[0].Binary {
		t.Errorf("first record = %+v", files[0])
	}
	if files[1].Path != "new.go" || files[1].RenamedFrom != "old.go" {
		t.Errorf("rename = %+v, want new.go carried over from old.go", files[1])
	}
	if !files[2].Binary || files[2].Added != 0 || files[2].Deleted != 0 {
		t.Errorf("binary record = %+v", files[2])
	}
	if files[0].Lines() != 4 || files[2].Lines() != 0 {
		t.Error("a binary file adds no lines to the size of a change")
	}

	summary := summarize(raw)
	if summary.Files != 3 || summary.Binary != 1 {
		t.Errorf("summary = %+v, want 3 files of which 1 binary", summary)
	}
	if summary.Additions != 10 || summary.Deletions != 1 || summary.Lines() != 11 {
		t.Errorf("counted %+v, want 10 added and 1 deleted line", summary)
	}
	if empty := summarize(""); empty.Files != 0 || empty.Lines() != 0 {
		t.Errorf("an empty diff must count as nothing: %+v", empty)
	}
}

// changeSandbox is a repository whose HEAD differs from its base in three places at once:
// source, generated output and documentation.
func changeSandbox(t *testing.T) (*Workspace, string, string) {
	t.Helper()
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	write := func(rel, content string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("auth/parse.go", "package auth\n\nfunc Parse() string {\n\treturn \"\"\n}\n")
	write("vendor/dep/dep.go", "package dep\n\n// Generated, nobody reads it.\nfunc Help() string {\n\treturn \"\"\n}\n")
	write("docs/README.md", "# generated docs\n\nLong enough to matter for the line count.\n")
	mustGit(t, git, dir, "add", "-A", "--")
	mustGit(t, git, dir, "commit", "-qm", "code, vendored copy and docs")
	return w, dir, base
}

func TestDiffExcludesPathsTheCallerNames(t *testing.T) {
	w, dir, base := changeSandbox(t)

	full, err := w.Diff(dir, base, DiffOptions{})
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	for _, want := range []string{"auth/parse.go", "vendor/dep/dep.go", "docs/README.md"} {
		if !strings.Contains(full, want) {
			t.Errorf("the unfiltered diff is missing %s", want)
		}
	}

	filtered, err := w.Diff(dir, base, DiffOptions{Exclude: []string{"vendor", "docs"}})
	if err != nil {
		t.Fatalf("filtered diff: %v", err)
	}
	if !strings.Contains(filtered, "auth/parse.go") {
		t.Errorf("the filter dropped the change the caller asked for:\n%s", filtered)
	}
	if strings.Contains(filtered, "vendor/dep/dep.go") || strings.Contains(filtered, "docs/README.md") {
		t.Errorf("the excluded paths are still in the diff:\n%s", filtered)
	}
	if len(filtered) >= len(full) {
		t.Error("filtering a diff must make it smaller")
	}
}

func TestNumStatMatchesTheSameFilter(t *testing.T) {
	w, dir, base := changeSandbox(t)

	if _, err := w.DiffStat(dir, base, DiffOptions{}); err != nil {
		t.Fatalf("--stat must still work: %v", err)
	}

	all, err := w.NumStat(dir, base, DiffOptions{})
	if err != nil {
		t.Fatalf("numstat: %v", err)
	}
	if all.Files != 3 {
		t.Errorf("files = %d, want the three paths the change touched: %+v", all.Files, all.Entries)
	}
	if all.Additions != 14 || all.Deletions != 0 || all.Lines() != 14 {
		t.Errorf("counted %+v, want the 14 lines of the three new files", all)
	}
	if all.Binary != 0 {
		t.Errorf("binary = %d, want none", all.Binary)
	}

	quiet, err := w.NumStat(dir, base, DiffOptions{Exclude: []string{"vendor", "docs"}})
	if err != nil {
		t.Fatalf("filtered numstat: %v", err)
	}
	if quiet.Files != 1 || quiet.Entries[0].Path != "auth/parse.go" {
		t.Errorf("filtered summary = %+v, want only the source file", quiet)
	}
	if quiet.Additions != 5 || quiet.Deletions != 0 {
		t.Errorf("filtered counts = +%d -%d, want the 5 lines of the source file", quiet.Additions, quiet.Deletions)
	}

	// A base that differs from HEAD by nothing must count as nothing.
	same, err := w.NumStat(dir, base, DiffOptions{Exclude: []string{"*"}})
	if err != nil {
		t.Fatalf("excluded everything: %v", err)
	}
	if same.Files != 0 {
		t.Errorf("excluding every path still counted %d file(s)", same.Files)
	}
}

func TestNumStatBetweenTreesUsesTheFilter(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	summary, err := w.NumStatBetween(base, mustGit(t, git, dir, "rev-parse", "HEAD"), DiffOptions{})
	if err != nil {
		t.Fatalf("between identical commits: %v", err)
	}
	if summary.Files != 0 || summary.Lines() != 0 {
		t.Errorf("a commit compared with itself changed %+v", summary)
	}

	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build.log"), []byte("noise\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, dir, "add", "extra.txt", "build.log")
	mustGit(t, git, dir, "commit", "-qm", "two lines and a log")
	tip := mustGit(t, git, dir, "rev-parse", "HEAD")
	counted, err := w.NumStatBetween(base, tip, DiffOptions{})
	if err != nil {
		t.Fatalf("between two commits: %v", err)
	}
	if counted.Files != 2 || counted.Additions != 3 {
		t.Errorf("summary = %+v, want two files and three added lines", counted)
	}
	filtered, err := w.NumStatBetween(base, tip, DiffOptions{Exclude: []string{"*.log"}})
	if err != nil {
		t.Fatalf("filtered: %v", err)
	}
	if filtered.Files != 1 || filtered.Entries[0].Path != "extra.txt" {
		t.Errorf("filtered summary = %+v, want only extra.txt", filtered)
	}
	if _, err := w.NumStatBetween(base, "definitely-not-a-revision", DiffOptions{}); err == nil {
		t.Error("an unresolvable revision must be an error, not an empty change")
	}
}

func TestNumStatReadsRenamesAndBinaries(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)

	mustGit(t, git, dir, "mv", "base.txt", "renamed.txt")
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), []byte{0x00, 0x01, 0x02, 0x00}, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	mustGit(t, git, dir, "add", "-A", "--")
	mustGit(t, git, dir, "commit", "-qm", "moved a file and added a blob")

	summary, err := w.NumStat(dir, base, DiffOptions{})
	if err != nil {
		t.Fatalf("numstat: %v", err)
	}
	if summary.Files != 2 {
		t.Fatalf("summary = %+v, want the rename and the blob", summary)
	}
	var moved, blob *FileStat
	for i := range summary.Entries {
		switch summary.Entries[i].Path {
		case "renamed.txt":
			moved = &summary.Entries[i]
		case "blob.bin":
			blob = &summary.Entries[i]
		}
	}
	if moved == nil || moved.RenamedFrom != "base.txt" {
		t.Errorf("the rename must name its origin: %+v", summary.Entries)
	}
	if blob == nil || !blob.Binary || blob.Lines() != 0 {
		t.Errorf("a blob must be counted as a path, never as lines: %+v", summary.Entries)
	}
	if summary.Binary != 1 {
		t.Errorf("binary = %d, want 1", summary.Binary)
	}
}

func TestCleanSandboxKeepsBranchAndSnapshot(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	target := Sandbox{
		Path:       filepath.Join(dir, ".waypoint", "worktrees", "feat-clean", "ab12cd34"),
		Branch:     BranchName("feat-clean", "ab12cd34"),
		BaseCommit: base,
	}
	sandbox, err := w.Prepare(target)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	// The wedged worker committed a snapshot and left uncommitted junk behind.
	if err := os.WriteFile(filepath.Join(sandbox.Path, "work.txt"), []byte("snapshot\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	snapshot, err := w.Snapshot(sandbox.Path, "wp(feat-clean/ab12cd34): snapshot attempt 1", false)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sandbox.Path, "half-written.txt"), []byte("junk\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := w.CleanSandbox(Sandbox{Path: sandbox.Path, Branch: sandbox.Branch, BaseCommit: base}); err != nil {
		t.Fatalf("clean: %v", err)
	}
	if _, err := os.Stat(sandbox.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sandbox directory is still there: %v", err)
	}

	// The branch survives, moved back to the base: the next worker starts clean.
	tip, err := w.BranchHead(sandbox.Branch)
	if err != nil {
		t.Fatalf("the branch must still exist: %v", err)
	}
	if tip != base {
		t.Errorf("branch tip = %.12s, want the base %.12s", tip, base)
	}
	// The abandoned snapshot is still a real object, which is what the journal points at.
	mustGit(t, git, dir, "cat-file", "-e", snapshot)

	// Cleaning a sandbox that is already gone is not an error: the command may be retried.
	if err := w.CleanSandbox(Sandbox{Path: sandbox.Path, Branch: sandbox.Branch, BaseCommit: base}); err != nil {
		t.Errorf("a second clean = %v, want it to be idempotent", err)
	}
	// A branch that never existed is skipped rather than fabricated.
	if err := w.CleanSandbox(Sandbox{Path: filepath.Join(dir, "nowhere"), Branch: "wp/no/such", BaseCommit: base}); err != nil {
		t.Errorf("cleaning an unknown sandbox = %v, want no error", err)
	}
}
