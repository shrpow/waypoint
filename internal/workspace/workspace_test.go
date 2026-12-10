package workspace

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitOrSkip returns a CLIGit for tests that shell out, skipping environments
// without git.
func gitOrSkip(t *testing.T) CLIGit {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	return CLIGit{Env: []string{
		"GIT_AUTHOR_NAME=wp test", "GIT_AUTHOR_EMAIL=wp@example.invalid",
		"GIT_COMMITTER_NAME=wp test", "GIT_COMMITTER_EMAIL=wp@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	}}
}

// newRepo creates a throwaway repository with one commit.
func newRepo(t *testing.T, git CLIGit) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := git.Run(nil, dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	run("init", "-q", "-b", "main", dir)
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	run("add", "file.txt")
	run("commit", "-qm", "first")
	return dir
}

func TestDiscoverAndReadonlyQueries(t *testing.T) {
	git := gitOrSkip(t)
	dir := newRepo(t, git)
	nested := filepath.Join(dir, "missing", "subdir")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	ws, err := Discover(git, nested)
	if err != nil {
		t.Fatalf("discover from a subdirectory: %v", err)
	}
	if ws.Root() != filepath.Clean(dir) && ws.Root() != dir {
		t.Errorf("root = %q, want %q", ws.Root(), dir)
	}
	branch, err := ws.CurrentBranch()
	if err != nil || branch != "main" {
		t.Fatalf("branch = %q err = %v, want main", branch, err)
	}
	head, err := ws.HeadCommit()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if len(head) != 40 || strings.ContainsAny(head, "ghijklmnopqrstuvwxyz") {
		t.Errorf("head commit = %q, want a 40 character hex id", head)
	}
	clean, err := ws.IsClean()
	if err != nil || !clean {
		t.Fatalf("IsClean = %v, %v", clean, err)
	}
	if ok, err := ws.HasMergeTree(); err != nil || !ok {
		t.Errorf("the test git should support merge-tree --write-tree (ok=%v err=%v)", ok, err)
	}
}

func TestIsCleanAndStatusShortSeeChanges(t *testing.T) {
	git := gitOrSkip(t)
	dir := newRepo(t, git)
	ws := New(git, dir)

	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	clean, err := ws.IsClean()
	if err != nil || clean {
		t.Fatalf("a dirty tree reported clean = %v err = %v", clean, err)
	}
	lines, err := ws.StatusShort()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "untracked.txt") {
		t.Errorf("StatusShort = %q, want the untracked file", lines)
	}
}

func TestDetachedAndUnbornRepositories(t *testing.T) {
	git := gitOrSkip(t)
	dir := t.TempDir()
	if _, err := git.Run(nil, dir, "init", "-q", "-b", "main", dir); err != nil {
		t.Fatalf("init: %v", err)
	}
	ws := New(git, dir)
	// A branch exists before its first commit, so the stream name is available.
	if branch, err := ws.CurrentBranch(); err != nil || branch != "main" {
		t.Errorf("unborn branch: %q, %v, want main", branch, err)
	}
	if _, err := ws.HeadCommit(); !errors.Is(err, ErrUnborn) {
		t.Errorf("empty repo: HeadCommit err = %v, want ErrUnborn", err)
	}

	if _, err := git.Run(nil, dir, "commit", "-q", "--allow-empty", "-m", "empty"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if _, err := git.Run(nil, dir, "checkout", "-q", "--detach"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := ws.CurrentBranch(); !errors.Is(err, ErrDetached) {
		t.Errorf("detached HEAD: err = %v, want ErrDetached", err)
	}
	if head, err := ws.HeadCommit(); err != nil || len(head) != 40 {
		t.Errorf("detached HEAD still has a commit: %q, %v", head, err)
	}
}

func TestDiscoverOutsideRepository(t *testing.T) {
	git := gitOrSkip(t)
	ws, err := Discover(git, t.TempDir())
	if !errors.Is(err, ErrNotRepo) {
		t.Errorf("err = %v, want ErrNotRepo (ws %v)", err, ws)
	}
}

// fakeGit replays canned answers, so version parsing and error mapping are tested
// without depending on an old git binary.
type fakeGit struct {
	answers map[string]Result
	errs    map[string]error
}

func (f fakeGit) Run(env []string, dir string, args ...string) (Result, error) {
	key := strings.Join(args, " ")
	for prefix, res := range f.answers {
		if strings.HasPrefix(key, prefix) {
			return res, f.errs[prefix]
		}
	}
	return Result{}, errors.New("unexpected git call: " + key)
}

func TestVersionParsing(t *testing.T) {
	tests := []struct {
		out      string
		want     [2]int
		mergeTre bool
		wantErr  bool
	}{
		{out: "git version 2.47.3\n", want: [2]int{2, 47}, mergeTre: true},
		{out: "git version 2.38.0", want: [2]int{2, 38}, mergeTre: true},
		{out: "git version 2.37.5", want: [2]int{2, 37}, mergeTre: false},
		{out: "git version 2.39.0.rc2", want: [2]int{2, 39}, mergeTre: true},
		{out: "git version 3.0.0", want: [2]int{3, 0}, mergeTre: true},
		{out: "git version sugar", wantErr: true},
		{out: "nonsense", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.out, func(t *testing.T) {
			git := fakeGit{
				answers: map[string]Result{"--version": {Stdout: tc.out}},
				errs:    map[string]error{},
			}
			ws := New(git, "/repo")
			v, err := ws.Version()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("version %q parsed as %v, want an error", tc.out, v)
				}
				return
			}
			if err != nil {
				t.Fatalf("version %q: %v", tc.out, err)
			}
			if v != tc.want {
				t.Errorf("version %q parsed as %v, want %v", tc.out, v, tc.want)
			}
			ok, err := ws.HasMergeTree()
			if err != nil || ok != tc.mergeTre {
				t.Errorf("HasMergeTree = %v (err %v), want %v for %s", ok, err, tc.mergeTre, tc.out)
			}
		})
	}
}

func TestGitErrorCarriesOutput(t *testing.T) {
	git := fakeGit{
		answers: map[string]Result{
			"rev-parse --show-toplevel": {Stderr: "fatal: not a git repository", Code: 128},
			"status --porcelain":        {Stdout: " M file.go\n"},
		},
		errs: map[string]error{
			"rev-parse --show-toplevel": &GitError{Code: 128, Stderr: "fatal: not a git repository"},
		},
	}
	if _, err := Discover(git, "/tmp"); err == nil {
		t.Fatal("discover must fail when git fails")
	}
	ws := New(git, "/repo")
	if clean, err := ws.IsClean(); err != nil || clean {
		t.Errorf("IsClean = %v, %v, want false for a modified file", clean, err)
	}
	msg := (&GitError{Args: []string{"worktree", "add"}, Code: 1, Stderr: "fatal: already checked out"}).Error()
	if !strings.Contains(msg, "git worktree add") || !strings.Contains(msg, "already checked out") {
		t.Errorf("GitError message lost context: %q", msg)
	}
}
