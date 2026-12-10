package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 'wp fsck' is the diagnostic for the state between two commands: a run that died after the git call
// and before the journal append, a hand edit of a record, a merge interrupted halfway through its
// cleanup. Every other command either reads the journal or writes it; this one reads the store, and
// its promise is that it hurts nothing while doing so.

// fsckRows reads one of the orphan arrays of the document.
func fsckRows(t *testing.T, doc map[string]any, group string) []map[string]any {
	t.Helper()
	orphans, ok := doc["orphans"].(map[string]any)
	if !ok {
		t.Fatalf("the report has no orphans object: %v", docKeys(doc))
	}
	raw, ok := orphans[group].([]any)
	if !ok {
		t.Fatalf("orphans.%s is %T, want an array", group, orphans[group])
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		rows = append(rows, item.(map[string]any))
	}
	return rows
}

// fsckStreams reads streams[] of the report.
func fsckStreams(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	raw, ok := doc["streams"].([]any)
	if !ok {
		t.Fatalf("the report has no streams array: %v", docKeys(doc))
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		rows = append(rows, item.(map[string]any))
	}
	return rows
}

// journalBytes is the whole file, so a test can say out loud that the audit did not repair it.
func journalBytes(t *testing.T, c *harness, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	return raw
}

func appendToJournal(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatalf("append: %v", err)
	}
}

// fsckJSON runs the audit with --json and accepts the code of a report: a diagnostic that found
// something leaves with 1, and the document on stdout is still the contract.
func fsckJSON(t *testing.T, c *harness, args ...string) map[string]any {
	t.Helper()
	code, stdout, stderr := c.run(append([]string{"--json", "fsck"}, args...)...)
	if code != exitOK && code != exitUser {
		t.Fatalf("wp fsck %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, stdout, stderr)
	}
	return decode(t, stdout)
}

func TestScenarioFsckCleanPasses(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	id := addNode(t, c, "parse the header", "test -f go.mod")
	handle := handleOf(t, c, id)

	// A stream with planned work and no sandbox is consistent, and the audit says so in one line and
	// exits 0: the check had nothing to speak about.
	code, stdout, stderr := c.run("fsck")
	if code != exitOK {
		t.Fatalf("a clean store must exit %d, got %d\n%s", exitOK, code, stderr)
	}
	if stdout != "no problems found\n" {
		t.Errorf("a clean store prints nothing else, got:\n%q", stdout)
	}
	if stderr != "" {
		t.Errorf("a clean store stays quiet on stderr:\n%s", stderr)
	}
	doc := c.json("fsck", "--json")
	if doc["clean"] != true || doc["finding_count"] != float64(0) {
		t.Errorf("clean report = %v/%v, want true and 0", doc["clean"], doc["finding_count"])
	}
	if rows := fsckStreams(t, doc); len(rows) != 1 {
		t.Fatalf("streams = %v, want the one journal", rows)
	} else {
		row := rows[0]
		if row["feature"] != "main" || row["archived"] != false {
			t.Errorf("stream row = %v, want main and not archived", row)
		}
		if row["journal"] != ".waypoint/streams/main.jsonl" {
			t.Errorf("journal = %v, want the store path", row["journal"])
		}
		if row["records"] != float64(2) || row["nodes"] != float64(1) {
			t.Errorf("row = %v, want 2 records and 1 node", row)
		}
		if findings, ok := row["findings"].([]any); !ok || len(findings) != 0 {
			t.Errorf("findings = %v, want an empty array", row["findings"])
		}
		if row["fixable"] != false {
			t.Errorf("nothing about a healthy stream is fixable: %v", row)
		}
	}
	for _, group := range []string{"worktrees", "branches", "locks"} {
		if rows := fsckRows(t, doc, group); len(rows) != 0 {
			t.Errorf("orphans.%s = %v, want none", group, rows)
		}
	}

	// A started node owns its sandbox and its branch: the audit must not call them orphans.
	sandbox := strings.TrimSpace(c.ok("start", id))
	if code, stdout, stderr := c.run("fsck"); code != exitOK {
		t.Errorf("a live sandbox is not an orphan: exit %d\n%s\n%s", code, stdout, stderr)
	}
	// Precondition for the orphan scenario below: the sandbox really is under the store.
	if !strings.HasPrefix(sandbox, filepath.Join(c.dir, dirName, "worktrees", "main")) {
		t.Fatalf("precondition: %s is not a sandbox of stream main", sandbox)
	}
	if strings.Contains(c.ok("fsck"), handle) {
		t.Error("the report must not name a live node")
	}

	// The archive of a finished stream is audited too, and a store that only holds finished work is
	// clean. The journal is placed by hand because 'wp merge' is the writer of that file, and this
	// test is about reading what it left behind.
	archived := filepath.Join(c.dir, dirName, "archive", "done-plan.jsonl")
	if err := os.MkdirAll(filepath.Dir(archived), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	idOne := "01a23e00-0000-7000-8000-0000000000b2"
	if err := os.WriteFile(archived, []byte(
		`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","data":{"feature":"done-plan"}}`+"\n"+
			`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"`+idOne+
			`","data":{"intent":"finished work","invariant":"true"}}`+"\n"+
			`{"v":1,"seq":3,"ts":"2026-01-01T00:00:02Z","type":"CHECK_PASSED","node":"`+idOne+
			`","data":{"cmd":"true","duration_ms":1}}`+"\n"+
			`{"v":1,"seq":4,"ts":"2026-01-01T00:00:03Z","type":"GRAPH_MERGED","data":{"branch":"main","nodes":["`+
			idOne+`"]}}`+"\n"), 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	if code, out, stderr := c.run("fsck"); code != exitOK || out != "no problems found\n" {
		t.Errorf("an archived stream must read as consistent: exit %d\n%s\n%s", code, out, stderr)
	}
	rows := fsckStreams(t, fsckJSON(t, c))
	if len(rows) != 2 {
		t.Fatalf("streams = %v, want the live one and the archived one", rows)
	}
	archivedRow := rows[1]
	if archivedRow["feature"] != "done-plan" || archivedRow["archived"] != true ||
		archivedRow["journal"] != ".waypoint/archive/done-plan.jsonl" ||
		archivedRow["records"] != float64(4) {
		t.Errorf("the archived stream is reported where it lives: %v", archivedRow)
	}
}

func TestScenarioFsckReportsOrphanSandbox(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	id := addNode(t, c, "parse the header", "test -f go.mod")
	handle := handleOf(t, c, id)
	live := strings.TrimSpace(c.ok("start", id))
	journal := filepath.Join(c.dir, dirName, "streams", "main.jsonl")
	before := journalBytes(t, c, journal)

	// The orphan with a branch: what a run that died between 'git worktree add' and the journal
	// append leaves behind.
	orphan := filepath.Join(c.dir, dirName, "worktrees", "main", "deadbeef")
	gitIn(t, c.dir, "worktree", "add", "-q", "-b", "wp/main/deadbeef", orphan, "HEAD")
	// The orphan that is not even a registered worktree any more: a directory from a crash, or from
	// a hand cleanup that stopped halfway.
	plain := filepath.Join(c.dir, dirName, "worktrees", "main", "cafe1234")
	if err := os.MkdirAll(filepath.Join(plain, "inner"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// A directory of a stream that does not exist at all.
	gone := filepath.Join(c.dir, dirName, "worktrees", "never-planned", "abcabc12")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// A lock whose journal is gone.
	lock := filepath.Join(c.dir, dirName, "streams", ".ghost.jsonl.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}

	code, stdout, stderr := c.run("fsck")
	// The check spoke: that is exit 1, not a crash, and it is not exit 2 either.
	if code != exitUser {
		t.Fatalf("findings must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	if strings.Contains(stderr, "wp:") {
		t.Errorf("the report goes to stdout, and nothing else to stderr:\n%s", stderr)
	}
	for _, want := range []string{
		"deadbeef", "wp/main/deadbeef", "cafe1234", "never-planned", ".ghost.jsonl.lock",
		"5 finding(s)", "run 'wp fsck --fix'",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report must contain %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, handle) || strings.Contains(stdout, "wp/main/"+handle) {
		t.Errorf("the live sandbox and its branch are not orphans:\n%s", stdout)
	}
	// One flat line per finding: stream, kind, detail. Padded columns would align a report whose
	// widths change with every run, and the alignment is the first thing lost when it is pasted.
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "5 finding") || strings.HasPrefix(line, "run ") ||
			strings.HasPrefix(line, "no findings") {
			continue
		}
		if strings.HasPrefix(line, " ") {
			t.Errorf("a finding must not be indented, got %q", line)
		}
		fields := strings.SplitN(line, " ", 3)
		if len(fields) < 3 || !strings.Contains("lock branch worktree stream journal config", fields[1]) {
			t.Errorf("a finding reads '<stream> <kind> <detail>', got %q", line)
		}
	}

	doc := fsckJSON(t, c)
	if doc["clean"] != false || doc["finding_count"] != float64(5) {
		t.Errorf("report = %v/%v, want false and 5", doc["clean"], doc["finding_count"])
	}
	if worktrees := fsckRows(t, doc, "worktrees"); len(worktrees) != 3 {
		t.Errorf("orphans.worktrees = %d, want the three directories", len(worktrees))
	} else {
		for _, row := range worktrees {
			if row["kind"] != "worktree" || row["fixable"] != true {
				t.Errorf("an orphan sandbox of a projectable stream is fixable: %v", row)
			}
			if _, ok := row["stream"].(string); !ok {
				t.Errorf("a finding must name its stream: %v", row)
			}
		}
	}
	if branches := fsckRows(t, doc, "branches"); len(branches) != 1 ||
		!strings.Contains(branches[0]["message"].(string), "wp/main/deadbeef") {
		t.Errorf("orphans.branches = %v, want the branch no node references", branches)
	}
	if locks := fsckRows(t, doc, "locks"); len(locks) != 1 || locks[0]["stream"] != "ghost" {
		t.Errorf("orphans.locks = %v, want the lock of the missing ghost journal", locks)
	}
	if doc["next_command"] != "wp fsck --fix" {
		t.Errorf("next_command = %v, want the remedy", doc["next_command"])
	}
	// The live node is still reported as part of a healthy graph, not as damage.
	if rows := fsckStreams(t, doc); rows[0]["fixable"] != true || rows[0]["nodes"] != float64(1) {
		t.Errorf("stream row = %v, want main fixable with its one node", rows[0])
	}

	// --fix removes those orphans and nothing else.
	fixedCode, fixedOut, fixedErr := c.run("fsck", "--fix")
	if fixedCode != exitOK {
		t.Fatalf("a store that is clean after the fix must exit %d, got %d\n%s\n%s",
			exitOK, fixedCode, fixedOut, fixedErr)
	}
	for _, want := range []string{"deadbeef", "cafe1234", "never-planned", ".ghost.jsonl.lock", "removed"} {
		if !strings.Contains(fixedOut, want) {
			t.Errorf("--fix must report what it removed (%q):\n%s", want, fixedOut)
		}
	}
	for _, path := range []string{orphan, plain, gone, lock} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived 'wp fsck --fix'", path)
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("the fix deleted the sandbox of a live node: %v", err)
	}
	if out := gitIn(t, c.dir, "branch", "--list", "wp/main/"+handle); !strings.Contains(out, handle) {
		t.Errorf("the fix deleted the branch of a live node: %q", out)
	}
	if out := gitIn(t, c.dir, "branch", "--list", "wp/main/deadbeef"); strings.TrimSpace(out) != "" {
		t.Errorf("the orphan branch survived:\n%s", out)
	}
	// The journal is the state, and the audit does not rewrite it: same bytes, same records.
	if after := journalBytes(t, c, journal); string(after) != string(before) {
		t.Error("'wp fsck --fix' rewrote the journal")
	}
	if len(c.json("status", "--json")["nodes"].([]any)) != 1 {
		t.Error("'wp fsck --fix' touched a node")
	}
	// And the store is now clean, said in the one line a clean store gets.
	if code, out, _ := c.run("fsck"); code != exitOK || out != "no problems found\n" {
		t.Errorf("after the fix: exit %d\n%s", code, out)
	}
}

func TestScenarioFsckDamagedJournal(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "parse the header", "test -f go.mod")
	main := filepath.Join(c.dir, dirName, "streams", "main.jsonl")

	// An interrupted write: the record is there in pieces.
	appendToJournal(t, main, `{"v":1,"seq":3,"ts":"2026-01-01T00:00:00Z","type":"NODE_ADDED","node":"`+
		`01a23e00-0000-7000-8000-0000000000a1","data":{"intent":"half a re`+"\n")
	// A record the build has no name for, left without its newline: the file ends where the process
	// stopped, and the next append would glue itself to it.
	appendToJournal(t, main, `{"v":1,"seq":4,"ts":"2026-01-01T00:00:01Z","type":"NODE_TELEPORTED",`+
		`"node":"01a23e00-0000-7000-8000-0000000000a1","data":{}}`)
	// The audit never rewrites the journal, so the bytes it reads are the bytes a --fix run leaves.
	before := journalBytes(t, c, main)

	// A stream whose journal projects to nothing at all: an approval that no review gate was waiting
	// for, which only the projection knows about.
	gate := filepath.Join(c.dir, dirName, "streams", "hand-plan.jsonl")
	if err := os.WriteFile(gate, []byte(
		`{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","data":{"feature":"hand-plan"}}`+"\n"+
			`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"`+
			`01a23e00-0000-7000-8000-0000000000b2","data":{"intent":"a gateless approval","invariant":"true"}}`+"\n"+
			`{"v":1,"seq":3,"ts":"2026-01-01T00:00:02Z","type":"NODE_APPROVED","node":"`+
			`01a23e00-0000-7000-8000-0000000000b2","data":{}}`+"\n"), 0o644); err != nil {
		t.Fatalf("write journal: %v", err)
	}
	// An orphan-looking sandbox of that stream: with a readable graph it would be removed, and the
	// audit cannot read the graph.
	sandbox := filepath.Join(c.dir, dirName, "worktrees", "hand-plan", "beef1234")
	if err := os.MkdirAll(sandbox, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// A selection file left behind by an older wp is inert now: the audit does not read it, and the
	// journal it names is judged only by what the journal itself says.
	if err := os.WriteFile(filepath.Join(c.dir, dirName, "active"), []byte("hand-plan\tmain\n"), 0o644); err != nil {
		t.Fatalf("write selection: %v", err)
	}

	code, stdout, stderr := c.run("fsck")
	if code != exitUser {
		t.Fatalf("a damaged journal must exit %d, got %d\n%s", exitUser, code, stderr)
	}
	// Every damaged line is named, with its number: the audit does not stop at the first.
	for _, want := range []string{"line 3", "line 4", "NODE_TELEPORTED", "not a JSON object", "newline"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report must contain %q:\n%s", want, stdout)
		}
	}
	// The message of the projection reaches the user verbatim, because it names the node.
	if !strings.Contains(stdout, "approval without a review gate") {
		t.Errorf("an unprojectable journal must be reported with the projection's own words:\n%s", stdout)
	}
	if !strings.Contains(stdout, "hand-plan") || !strings.Contains(stdout, "beef1234") {
		t.Errorf("the report must name the stream and the sandbox it will not touch:\n%s", stdout)
	}
	if !strings.Contains(stdout, "cannot be projected") {
		t.Errorf("the report must say why the sandbox stays:\n%s", stdout)
	}

	doc := fsckJSON(t, c)
	byFeature := map[string]map[string]any{}
	for _, row := range fsckStreams(t, doc) {
		byFeature[row["feature"].(string)] = row
	}
	if row := byFeature["hand-plan"]; row["fixable"] != false {
		t.Errorf("a stream whose journal cannot be projected has nothing fixable: %v", row)
	}
	if row := byFeature["main"]; row["fixable"] != false {
		// Its records are damaged, and only the owner of a record can say what it should have said.
		t.Errorf("damaged records are never fixable: %v", row)
	}
	if rows := fsckRows(t, doc, "worktrees"); len(rows) != 1 || rows[0]["fixable"] != false {
		t.Errorf("the sandbox of an unprojectable stream is reported and left alone: %v", rows)
	}
	// The damaged stream is still reported for the damage, and not for the file nobody reads.
	if !strings.Contains(stdout, "hand-plan") {
		t.Errorf("the damaged stream must still be reported:\n%s", stdout)
	}
	if strings.Contains(stdout, "selection file") || strings.Contains(stdout, "selects") {
		t.Errorf("the audit still cares about the retired selection file:\n%s", stdout)
	}

	// --fix removes orphans of readable streams. It never repairs, trims or rewrites a journal, and
	// it does not delete what it cannot prove dead.
	fixedCode, fixedOut, fixedErr := c.run("fsck", "--fix")
	if fixedCode != exitUser {
		t.Fatalf("--fix must still report what it cannot fix: exit %d\n%s\n%s",
			fixedCode, fixedOut, fixedErr)
	}
	if string(journalBytes(t, c, main)) != string(before) {
		t.Error("'wp fsck --fix' rewrote the journal it was auditing")
	}
	if _, err := os.Stat(gate); err != nil {
		t.Errorf("the journal of a damaged stream must survive the fix: %v", err)
	}
	if _, err := os.Stat(sandbox); err != nil {
		t.Errorf("--fix deleted the sandbox of a stream it cannot project: %v", err)
	}
	if !strings.Contains(fixedOut, "line 3") || !strings.Contains(fixedOut, "approval without a review gate") {
		t.Errorf("the findings that cannot be fixed stay in the report:\n%s", fixedOut)
	}
	if strings.Contains(fixedOut, "run 'wp fsck --fix'") {
		t.Errorf("a run that already fixed what it could must not send the user to the same command:\n%s", fixedOut)
	}
}

// TestScenarioAskingForAStreamThatDoesNotExist is the hand-edit case the store cannot answer for:
// the retired selection file used to be able to point every command at a feature nobody created. The
// claim lives in a journal now, so the only way to ask for a missing stream is to name it - and the
// answer must be a refusal, not an empty graph.
func TestScenarioAskingForAStreamThatDoesNotExist(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "parse the header", "test -f go.mod")
	gitOut(t, c, "checkout", "-qb", "planned/elsewhere")
	if err := os.WriteFile(filepath.Join(c.dir, dirName, "active"), []byte("typo-plan\tplanned/elsewhere\n"), 0o644); err != nil {
		t.Fatalf("write selection: %v", err)
	}

	// The leftover file decides nothing: this branch answers with its own name, as if the file were
	// not there.
	here := c.json("--json", "status")
	if here["stream"] != "planned-elsewhere" {
		t.Errorf("stream = %v, want the branch name: a retired file must not select a stream", here["stream"])
	}

	// A leftover selection is not a finding either. The audit reports the store, not the debris of an
	// older interface.
	_, report, _ := c.run("fsck", "--fix")
	if strings.Contains(report, "selection file") || strings.Contains(report, "typo-plan") {
		t.Errorf("the audit invented a finding about a file it does not read:\n%s", report)
	}

	// Naming a stream that has no journal is honest about the absence in a read, and refused where a
	// write would invent one.
	missing := c.json("--json", "status", "-s", "typo-plan")
	if missing["exists"] != false || missing["stream"] != "typo-plan" {
		t.Errorf("status of a nameless stream = exists:%v stream:%v, want the absence reported",
			missing["exists"], missing["stream"])
	}
	if code, _, stderr := c.run("--json", "fsck", "typo-plan"); code == exitOK ||
		!strings.Contains(stderr, string(CodeNoStream)) {
		t.Errorf("'wp fsck' for a stream that does not exist must refuse: %d\n%s", code, stderr)
	}
	// --fix does not create it either.
	if _, err := os.Stat(filepath.Join(c.dir, dirName, "streams", "typo-plan.jsonl")); err == nil {
		t.Error("'wp fsck --fix' created a journal for a name it found in a retired file")
	}
}

// TestScenarioFsckOneFeatureScopesTheAudit keeps the named form honest: it reads one stream, and the
// orphans of other streams stay out of its report - which is what makes 'wp fsck <feature>' usable
// from a script that fixed one thing and wants to know about that one thing.
func TestScenarioFsckOneFeatureScopesTheAudit(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	c.ok("stream", "new", "plan-a")
	c.ok("stream", "new", "plan-b")
	other := filepath.Join(c.dir, dirName, "worktrees", "plan-b", "ffff1111")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	out := c.ok("fsck", "plan-a")
	if strings.Contains(out, "plan-b") || strings.Contains(out, "ffff1111") {
		t.Errorf("the audit of one stream must not report another one's orphan:\n%s", out)
	}
	if code, out, _ := c.run("fsck", "plan-b"); code != exitUser || !strings.Contains(out, "ffff1111") {
		t.Errorf("the named audit must find the orphan of that stream: exit %d\n%s", code, out)
	}
	doc := fsckJSON(t, c, "plan-b")
	rows := fsckStreams(t, doc)
	if len(rows) != 1 || rows[0]["feature"] != "plan-b" {
		t.Errorf("streams = %v, want only the named one", rows)
	}
	findings, ok := doc["findings"].([]any)
	if !ok || len(findings) != 1 {
		t.Fatalf("findings = %v, want the one orphan of this stream", doc["findings"])
	}
	if next, _ := doc["next_command"].(string); !strings.Contains(next, "plan-b") {
		t.Errorf("next_command = %q, want the remedy for the named stream", next)
	}
}
