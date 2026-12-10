package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Checking out another branch is not an edit, but it used to behave like one: reading the branch's
// stream opened its journal, which left an empty .waypoint/streams/<branch>.jsonl behind. The user
// saw the graph vanish into a "0 node(s)" header, the repository kept a journal nobody asked for,
// and no command existed to delete it. Two promises replace that:
//
//   - a read-only command never creates a journal for a stream that does not exist;
//   - such a read says so, names the streams that are still open, and still exits 0.

// streamsDir lists the names under .waypoint/streams: journals and the advisory lock files beside
// them, because a read that leaves a lock behind still touched the disk.
func (c *harness) streamsDir(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.dir, ".waypoint", "streams"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read .waypoint/streams: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestScenarioReadOnlyCommandsCreateNoJournal(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// A mutating command creates its journal, and does.
	c.ok("stream", "new", "plan-a")
	if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", "plan-a.jsonl")); err != nil {
		t.Fatalf("'wp stream new' must create its journal: %v", err)
	}
	root := handleOf(t, c, addNode(t, c, "fix the parser", "go test ./auth -run TestParse"))
	addNode(t, c, "cover the expiry", "go test ./auth -run TestExpiry", root)

	// This branch has no stream of its own. Everything below only reads, so nothing may be written.
	gitOut(t, c, "checkout", "-qb", "feature/other")
	before := c.streamsDir(t)
	journal := filepath.Join(c.dir, ".waypoint", "streams", "feature-other.jsonl")
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("checking out a branch created %s", journal)
	}

	reads := [][]string{
		{"status"}, {"status", "--json"},
		{"next"}, {"next", "--json"},
		{"stream", "list"}, {"stream", "list", "--json"},
		// The audit reads every journal of the store, so it is the strongest case of the rule: it must
		// create nothing - no journal for a stream it looked for, no lock beside a journal it read.
		{"fsck"}, {"fsck", "--json"},
		{"-s", "brand-new-name", "status"}, {"-s", "brand-new-name", "status", "--json"},
		{"-s", "brand-new-name", "next"}, {"-s", "brand-new-name", "stream", "list"},
		// Inspecting a node of another stream is a user error, and still must not write a journal.
		{"inspect", root}, {"inspect", "--json", root},
	}
	for _, args := range reads {
		code, stdout, stderr := c.run(args...)
		acceptable := code == exitOK
		if args[0] == "inspect" {
			acceptable = code == exitUser
		}
		if !acceptable {
			t.Errorf("wp %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
		}
		if got := c.streamsDir(t); !reflect.DeepEqual(before, got) {
			t.Fatalf("wp %v wrote into .waypoint/streams:\nbefore %v\nafter  %v", args, before, got)
		}
	}
	for _, junk := range []string{
		"feature-other.jsonl", "feature-other.jsonl.lock",
		"brand-new-name.jsonl", "brand-new-name.jsonl.lock",
	} {
		if _, err := os.Stat(filepath.Join(c.dir, ".waypoint", "streams", junk)); err == nil {
			t.Errorf("reading a stream that does not exist left %s behind", junk)
		}
	}

	// The report of a stream with no journal is honest about both facts.
	doc := c.json("status", "--json")
	if doc["stream"] != "feature-other" || doc["exists"] != false || doc["archived"] != false {
		t.Errorf("status = %v / %v / %v, want feature-other, not existing, not archived",
			doc["stream"], doc["exists"], doc["archived"])
	}
	if doc["node_count"] != float64(0) || doc["records"] != float64(0) {
		t.Errorf("an empty stream reports %v nodes and %v records, want 0 and 0", doc["node_count"], doc["records"])
	}
	if !strings.Contains(c.ok("status"), "no nodes yet") {
		t.Errorf("status must say the stream has no nodes:\n%s", c.ok("status"))
	}

	// Only a mutating command creates the file, and it still does.
	c.ok("add", "a node on the new branch", "--invariant", "test -f go.mod")
	if _, err := os.Stat(journal); err != nil {
		t.Errorf("'wp add' must create the journal of the stream it writes to: %v", err)
	}
	if got := c.json("status", "--json"); got["exists"] != true || got["records"] != float64(2) {
		t.Errorf("after the first add: exists=%v records=%v, want true and 2", got["exists"], got["records"])
	}
}

func TestScenarioOpenStreamWarningOnFreshBranch(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	// An open stream, holding a node that waits for its parent: the warning has to name the wait.
	c.ok("stream", "new", "plan-a")
	root := handleOf(t, c, addNode(t, c, "fix the parser", "go test ./auth -run TestParse"))
	child := handleOf(t, c, addNode(t, c, "cover the expiry", "go test ./auth -run TestExpiry", root))

	// A merged stream is not where the user's work can be, so it stays out of the warning.
	c.ok("stream", "new", "plan-done")
	done := addNode(t, c, "one verified step", "test -f go.mod")
	buildNode(t, c, done, "done.txt", "done\n")
	c.ok("merge")

	gitOut(t, c, "checkout", "-qb", "feature/other")

	// Text: the warning on stderr, the empty report on stdout, the exit code untouched.
	code, stdout, stderr := c.run("status")
	if code != exitOK {
		t.Fatalf("a fresh branch is not an error: exit %d\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "0 node(s)") || strings.Contains(stdout, "plan-a") {
		t.Errorf("stdout stays the report of the selected stream:\n%s", stdout)
	}
	for _, want := range []string{"warning", "plan-a", "2 node(s)", "wp stream list", "wp stream claim plan-a"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the warning must contain %q:\n%s", want, stderr)
		}
	}
	if !strings.Contains(stderr, "blocked: "+child+" pending: waiting for "+root) {
		t.Errorf("the warning must say what the open stream is waiting for:\n%s", stderr)
	}
	if strings.Contains(stderr, "plan-done") {
		t.Errorf("a merged stream must not be listed as an open one:\n%s", stderr)
	}

	// JSON: the same facts as data, with no prose mixed into the document.
	code, _, errOut := c.run("status", "--json")
	if code != exitOK {
		t.Fatalf("status --json on a fresh branch exited %d\n%s", code, errOut)
	}
	if strings.Contains(errOut, "open in this repository") {
		t.Errorf("--json carries the warning as a field, not as prose:\n%s", errOut)
	}
	doc := c.json("status", "--json")
	rows := openStreamRows(t, doc)
	if len(rows) != 1 {
		t.Fatalf("open_streams = %v, want the one unmerged stream", rows)
	}
	row := rows[0]
	if row["feature"] != "plan-a" || row["nodes"] != float64(2) {
		t.Errorf("open_streams[0] = %v, want plan-a with 2 nodes", row)
	}
	if state, _ := row["state"].(string); !strings.Contains(state, "ready") || !strings.Contains(state, "pending") {
		t.Errorf("state = %q, want the status summary of the stream", row["state"])
	}
	if waiting, _ := row["waiting"].(string); !strings.Contains(waiting, "waiting for "+root) {
		t.Errorf("waiting = %q, want the blocked node and what it waits on", row["waiting"])
	}

	// 'wp next' is the document an agent reads first, so it carries the warning too.
	if len(openStreamRows(t, c.json("next", "--json"))) != 1 {
		t.Errorf("wp next --json lost the open streams: %v", c.json("next", "--json")["open_streams"])
	}
	if code, _, stderr := c.run("next"); code != exitOK || !strings.Contains(stderr, "wp stream list") {
		t.Errorf("wp next must warn about the open streams too: exit %d\n%s", code, stderr)
	}

	// 'wp stream list' is the remedy, and it names the same streams.
	if code, _, stderr := c.run("stream", "list"); code != exitOK ||
		!strings.Contains(stderr, "wp stream claim plan-a") {
		t.Errorf("stream list must point at the way back: exit %d\n%s", code, stderr)
	}
	if len(openStreamRows(t, c.json("stream", "list", "--json"))) != 1 {
		t.Error("stream list --json must carry open_streams")
	}

	// Once the selected stream has a journal the warning is gone: it is about the absence, not
	// about other streams existing.
	c.ok("stream", "claim", "plan-a")
	if _, _, stderr := c.run("status"); strings.Contains(stderr, "open in this repository") {
		t.Errorf("a stream that exists must not be warned about:\n%s", stderr)
	}
	if rows := openStreamRows(t, c.json("status", "--json")); len(rows) != 0 {
		t.Errorf("open_streams = %v, want none while the selected stream has a journal", rows)
	}
}

// A repository with nothing to point at stays quiet.
func TestScenarioOpenStreamWarningNeedsAnotherStream(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	gitOut(t, c, "checkout", "-qb", "solo/branch")
	if code, _, stderr := c.run("status"); code != exitOK || strings.Contains(stderr, "warning") {
		t.Errorf("an empty repository must not warn about open streams: exit %d\n%s", code, stderr)
	}
	if rows := openStreamRows(t, c.json("status", "--json")); len(rows) != 0 {
		t.Errorf("open_streams = %v, want an empty list", rows)
	}
}

// A node sandbox is exempt from the warning: its branch is wp/<stream>/<handle>, a name that has
// no journal by design, and telling the worker there that other streams are open - and to switch
// with a command a sandbox refuses - would be advice about a place it is not standing.
func TestScenarioOpenStreamWarningQuietInSandbox(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "plan-a")
	handle := addNode(t, c, "fix the parser", "go test ./auth -run TestParse")
	sandbox := strings.TrimSpace(c.ok("start", handle))

	// Precondition: from the repository root, on a branch with no stream, the warning is there.
	gitOut(t, c, "checkout", "-qb", "feature/other")
	if _, _, stderr := c.run("status"); !strings.Contains(stderr, "plan-a") {
		t.Fatalf("precondition: the root must warn about the open stream:\n%s", stderr)
	}

	// The sandbox stays on its wp/ branch: both of the two facts of sandbox.go identify it here.
	for _, args := range [][]string{{"status"}, {"next"}, {"stream", "list"}, {"--json", "status"}} {
		code, _, stderr := c.runAt(sandbox, args...)
		if code != exitOK {
			t.Errorf("wp %v from the sandbox exited %d\n%s", args, code, stderr)
		}
		if strings.Contains(stderr, "open in this repository") {
			t.Errorf("wp %v from a node sandbox must stay quiet:\n%s", args, stderr)
		}
	}
	if rows := openStreamRows(t, c.jsonAt(sandbox, "--json", "status")); len(rows) != 0 {
		t.Errorf("open_streams = %v from a sandbox, want an empty list", rows)
	}
}

// openStreamRows reads the open_streams field of a document. It must be an array that is present
// even when empty, so a reader never has to tell "no other stream" from "this build says nothing".
func openStreamRows(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	raw, ok := doc["open_streams"]
	if !ok || raw == nil {
		t.Fatalf("the document has no open_streams field, keys: %v", docKeys(doc))
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("open_streams is %T, want an array", raw)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("open_streams holds %T, want objects", item)
		}
		rows = append(rows, row)
	}
	return rows
}

func docKeys(doc map[string]any) string {
	names := make([]string, 0, len(doc))
	for k := range doc {
		names = append(names, k)
	}
	return fmt.Sprint(names)
}
