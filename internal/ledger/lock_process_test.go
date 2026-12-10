package ledger

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"uuid"
)

// TestAppendSurvivesConcurrentProcesses proves the stream lock works across processes, not
// only across goroutines: two wp runs on one feature must never mint the same record number,
// because the journal is the state and a collision would silently rewrite history.
//
// It uses the standard re-exec pattern: the test binary runs itself as a writer while the
// parent waits for all of them and then replays the journal.
func TestAppendSurvivesConcurrentProcesses(t *testing.T) {
	const (
		processes = 4
		perWriter = 10
	)

	if helper := os.Getenv("WP_LOCK_HELPER_PATH"); helper != "" {
		// Child: append our share of records and exit.
		id := os.Getenv("WP_LOCK_HELPER_ID")
		l := New("feat-proc", helper, NewJSONL(helper))
		for i := 0; i < perWriter; i++ {
			if _, err := l.Record(KindNodeAdded, uuid.NewV7(), NodeAdded{
				Intent:    fmt.Sprintf("process %s record %d", id, i),
				Invariant: "go test ./internal/ledger -run TestAppendSurvivesConcurrentProcesses",
			}); err != nil {
				fmt.Fprintf(os.Stderr, "child %s: %v\n", id, err)
				os.Exit(1)
			}
		}
		return
	}

	path := filepath.Join(t.TempDir(), "streams", "feat-proc.jsonl")
	cmds := make([]*exec.Cmd, 0, processes)
	for i := 0; i < processes; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=TestAppendSurvivesConcurrentProcesses", "-test.count=1")
		cmd.Env = append(os.Environ(),
			"WP_LOCK_HELPER_PATH="+path,
			fmt.Sprintf("WP_LOCK_HELPER_ID=%d", i))
		out, err := os.Create(filepath.Join(t.TempDir(), fmt.Sprintf("child-%d.log", i)))
		if err != nil {
			t.Fatalf("create log: %v", err)
		}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatalf("start child %d: %v", i, err)
		}
		cmds = append(cmds, cmd)
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child %d failed: %v\njournal: %s", i, err, readOrFail(t, path))
		}
	}

	events, err := New("feat-proc", path, NewJSONL(path)).ReplayAll()
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	total := processes * perWriter
	if len(events) != total {
		t.Fatalf("the journal holds %d records, want %d: concurrent processes lost writes",
			len(events), total)
	}
	seen := make(map[int64]int, total)
	for _, e := range events {
		seen[e.Seq]++
	}
	for seq, count := range seen {
		if count > 1 {
			t.Errorf("sequence number %d was minted by %d processes: the file lock did not serialise them",
				seq, count)
		}
	}
	for i := int64(1); i <= int64(total); i++ {
		if seen[i] == 0 {
			t.Errorf("sequence number %d is missing: cross-process numbering must be gapless", i)
		}
	}
}

func readOrFail(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("unreadable journal: %v", err)
	}
	return string(raw)
}
