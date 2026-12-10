package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A node snapshot is the repository's tracked content and nothing else: what .gitignore hides
// stays out, and wp's own state directory stays out whether or not anything ignores it.

func TestSnapshotRespectsGitignore(t *testing.T) {
	git, dir, base := fixtureRepo(t)
	w := New(git, dir)
	sandbox := prepareSandbox(t, w, dir, "feat-ig", "aa11bb22")

	write(t, sandbox, ".gitignore", "*.log\n!important.log\n/build/\n")
	write(t, sandbox, "feature.go", "package feature\n")
	write(t, sandbox, "important.log", "kept by a negation\n")
	write(t, sandbox, "debug.log", "noise\n")
	write(t, sandbox, filepath.Join("build", "artifact.o"), "binary noise\n")
	write(t, sandbox, filepath.Join("nested", "deep.log"), "noise\n")
	write(t, sandbox, "base.txt", "base, edited by the node\n")

	commit, err := w.Snapshot(sandbox, "wp(feat-ig/aa11bb22): snapshot attempt 1", false)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	in := treePaths(t, git, sandbox, commit)
	for _, want := range []string{"feature.go", "important.log", "base.txt", ".gitignore"} {
		if !contains(in, want) {
			t.Errorf("the snapshot is missing tracked work %q, has %v", want, in)
		}
	}
	for _, unwanted := range []string{"debug.log", "build/artifact.o", "nested/deep.log"} {
		if contains(in, unwanted) {
			t.Errorf("the snapshot took an ignored file %q: %v", unwanted, in)
		}
	}
	if got := showFile(t, git, sandbox, commit, "base.txt"); got != "base, edited by the node" {
		t.Errorf("a modified tracked file was not staged: %q", got)
	}

	// Ignoring is not deleting: the artefacts are still in the sandbox, merely outside the commit.
	for _, kept := range []string{"debug.log", filepath.Join("build", "artifact.o")} {
		if _, err := os.Stat(filepath.Join(sandbox, kept)); err != nil {
			t.Errorf("%s was written out of the sandbox instead of left out of the snapshot: %v", kept, err)
		}
	}
	if count := mustGit(t, git, sandbox, "rev-list", "--count", base+"..HEAD"); count != "1" {
		t.Errorf("the branch is %s commits ahead of the base, want 1", count)
	}
}

func TestSnapshotNeverTakesWaypointState(t *testing.T) {
	requireGit(t)
	git := cliGit()
	dir := t.TempDir()
	mustGit(t, git, dir, "init", "-q", "-b", "main", dir)

	// A repository where wp is at home: the journal and the contract are tracked files, and
	// nothing here says that .waypoint is to be ignored - the exclusion may not lean on one.
	write(t, dir, ".gitignore", "*.test\n")
	write(t, dir, "base.txt", "base\n")
	write(t, dir, filepath.Join(waypointDir, "AGENTS.md"), "# contract\n")
	write(t, dir, filepath.Join(waypointDir, "streams", "feat-wp.jsonl"), `{"kind":"node_added"}`+"\n")
	mustGit(t, git, dir, "add", "-A", "--")
	mustGit(t, git, dir, "commit", "-qm", "project and wp state")

	w := New(git, dir)
	base, err := w.HeadCommit()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	sandbox := prepareSandbox(t, w, dir, "feat-wp", "cc33dd44")

	// The node's own work, and the state a stray 'wp' run inside the sandbox would leave behind:
	// journals, an archive, a selection file, a nested sandbox - plus a record appended to the
	// journal the base commit already tracks.
	write(t, sandbox, "feature.go", "package feature\n")
	write(t, sandbox, filepath.Join(waypointDir, "streams", "stray.jsonl"), `{"kind":"node_started"}`+"\n")
	write(t, sandbox, filepath.Join(waypointDir, "streams", "feat-wp.jsonl"),
		`{"kind":"node_added"}`+"\n"+`{"kind":"node_started"}`+"\n")
	write(t, sandbox, filepath.Join(waypointDir, "archive", "old.jsonl"), "{}\n")
	write(t, sandbox, filepath.Join(waypointDir, "active"), "feat-wp\tmain\n")
	write(t, sandbox, filepath.Join(waypointDir, "worktrees", "feat-wp", "deadbeef", "inner.go"), "package inner\n")
	// Below the root a directory of that name is project content, so the pathspec must stay
	// anchored: wp writes its state at the top of the worktree and nowhere else.
	write(t, sandbox, filepath.Join("testdata", waypointDir, "fixture.jsonl"), `{"kind":"node_added"}`+"\n")

	first, err := w.Snapshot(sandbox, "wp(feat-wp/cc33dd44): snapshot attempt 1", false)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	in := treePaths(t, git, sandbox, first)
	for _, want := range []string{"feature.go", "base.txt", ".gitignore",
		filepath.Join("testdata", waypointDir, "fixture.jsonl")} {
		if !contains(in, want) {
			t.Errorf("the snapshot is missing %q, has %v", want, in)
		}
	}
	for _, unwanted := range []string{
		filepath.Join(waypointDir, "streams", "stray.jsonl"),
		filepath.Join(waypointDir, "archive", "old.jsonl"),
		filepath.Join(waypointDir, "active"),
		filepath.Join(waypointDir, "worktrees", "feat-wp", "deadbeef", "inner.go")} {
		if contains(in, unwanted) {
			t.Errorf("the snapshot took wp's own state %q: %v", unwanted, in)
		}
	}
	if got := showFile(t, git, sandbox, first, filepath.Join(waypointDir, "streams", "feat-wp.jsonl")); got !=
		showFile(t, git, dir, base, filepath.Join(waypointDir, "streams", "feat-wp.jsonl")) {
		t.Error("a journal written inside the sandbox reached the snapshot: a tracked file must keep the content the base commit has")
	}

	// wp's state directory is excluded, not emptied: what the repository already tracked is still
	// in the tree of the snapshot.
	for _, tracked := range []string{filepath.Join(waypointDir, "AGENTS.md"),
		filepath.Join(waypointDir, "streams", "feat-wp.jsonl")} {
		if !contains(in, tracked) {
			t.Errorf("excluding %s dropped tracked wp state %q from the snapshot: %v", waypointDir, tracked, in)
		}
	}
	if _, err := os.Stat(filepath.Join(sandbox, waypointDir, "streams", "stray.jsonl")); err != nil {
		t.Errorf("the sandbox journal was deleted instead of left out of the commit: %v", err)
	}

	// The no-change rule survives the exclusion: state-only churn is not work, so an amended
	// snapshot of the same tree and the same message must not move HEAD.
	sleepPastSecond(t)
	write(t, sandbox, filepath.Join(waypointDir, "streams", "second.jsonl"), `{"kind":"check_passed"}`+"\n")
	write(t, sandbox, "noise.test", "ignored junk\n")
	if dirty, err := w.HasChanges(sandbox); err != nil || dirty {
		t.Errorf("HasChanges = %v err %v for state that no snapshot can record, want false", dirty, err)
	}
	again, err := w.Snapshot(sandbox, "wp(feat-wp/cc33dd44): snapshot attempt 1", true)
	if err != nil {
		t.Fatalf("amended snapshot of a state-only change: %v", err)
	}
	if again != first {
		t.Errorf("a state-only change moved the snapshot to %s, want %s", again, first)
	}

	// A real change on top of that state still produces exactly one commit, and still no state.
	sleepPastSecond(t)
	write(t, sandbox, "endpoint.go", "package main\n")
	third, err := w.Snapshot(sandbox, "wp(feat-wp/cc33dd44): snapshot attempt 2", true)
	if err != nil {
		t.Fatalf("amend: %v", err)
	}
	if third == again {
		t.Error("an amended snapshot with new content must produce a different commit")
	}
	if got := mustGit(t, git, sandbox, "rev-list", "--count", base+"..HEAD"); got != "1" {
		t.Errorf("the branch is %s commits ahead of the base, want 1: a node is base + one commit", got)
	}
	// The retry kept the rule: the wp state in the tree is still exactly what the base commit
	// tracked, and nothing the sandbox wrote since then.
	stateTrackedInBase := pathsUnder(treePaths(t, git, sandbox, base), waypointDir)
	for _, path := range pathsUnder(treePaths(t, git, sandbox, third), waypointDir) {
		if !contains(stateTrackedInBase, path) {
			t.Errorf("the snapshot tree carries wp's own state at %q: %v", path, stateTrackedInBase)
		}
	}
	if got := mustGit(t, git, sandbox, "ls-tree", "-r", "--name-only", third); !strings.Contains(got, "endpoint.go") {
		t.Errorf("the real change is missing from the snapshot: %s", got)
	}
}

// pathsUnder keeps the listed paths that sit inside one directory, in the path order the
// 'git ls-tree' listing already has.
func pathsUnder(paths []string, dir string) []string {
	var out []string
	for _, path := range paths {
		if strings.HasPrefix(path, dir+"/") {
			out = append(out, path)
		}
	}
	return out
}

// prepareSandbox opens one node sandbox under the repository's wp layout and returns its path.
func prepareSandbox(t *testing.T, w *Workspace, dir, feature, handle string) string {
	t.Helper()
	sandbox, err := w.Prepare(Sandbox{
		Path:       filepath.Join(dir, waypointDir, "worktrees", feature, handle),
		Branch:     BranchName(feature, handle),
		BaseCommit: mustHead(t, w, dir),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return sandbox.Path
}

func mustHead(t *testing.T, w *Workspace, dir string) string {
	t.Helper()
	head, err := w.HeadCommit()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	return head
}

// write puts a file and any missing parent directory into a working tree.
func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// treePaths lists the files a commit holds, slash-free so tests can compare with filepath paths.
func treePaths(t *testing.T, git CLIGit, dir, rev string) []string {
	t.Helper()
	out := mustGit(t, git, dir, "ls-tree", "-r", "--name-only", rev)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// showFile reads one path out of one commit.
func showFile(t *testing.T, git CLIGit, dir, rev, path string) string {
	t.Helper()
	res, err := git.Run(nil, dir, "show", rev+":"+filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("git show %s:%s: %v\n%s", rev, path, err, res.Stderr)
	}
	return res.Out()
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == filepath.ToSlash(needle) {
			return true
		}
	}
	return false
}
