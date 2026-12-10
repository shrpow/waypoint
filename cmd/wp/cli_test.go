package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"waypoint/internal/ledger"
)

// End to end tests drive the built binary, because the CLI contract (argument
// positions, exit codes, --json shapes, journal files) is what agents depend on.
// They are the invariant of every milestone: run them with
// go test ./cmd/wp -run TestCLI

func TestCLIInitCreatesLayoutAndContract(t *testing.T) {
	h := newBinaryHarness(t)
	out := h.wp("init").mustOK(t)

	for _, want := range []string{".waypoint/streams", ".waypoint/archive", ".waypoint/worktrees"} {
		if _, err := os.Stat(filepath.Join(h.dir, want)); err != nil {
			t.Errorf("init did not create %s: %v", want, err)
		}
	}
	if !strings.Contains(out, "AGENTS.md  written") {
		t.Errorf("unexpected init output:\n%s", out)
	}

	agents, err := os.ReadFile(filepath.Join(h.dir, ".waypoint", "AGENTS.md"))
	if err != nil {
		t.Fatalf("AGENTS.md: %v", err)
	}
	// The contract must teach the loop and the testing rule, or agents will invent their own
	// invariants. These are the guarantees, in the words the approved text uses: an agent that reads
	// only this file knows what to run, where to write, what counts as a test, and what is forbidden.
	contract := string(agents)
	for _, want := range []string{
		"wp next --json", "wp start", "wp verify", "wp inspect", "wp verify <id> --dry-run", "wp replay",
		"wp approve", "wp rm", "wp edit", "wp graph", "wp history", "wp merge --dry-run",
		"--invariant", "--touches", "--recheck", "--review", "needs_rebase", "VERIFIED", "HEALING",
		"*_test.go", "Decomposition & Testing Rules (Mandatory)", "without `wp`, an agent, or network",
		"Exit codes", "wp docs",
	} {
		if !strings.Contains(contract, want) {
			t.Errorf("AGENTS.md is missing %q", want)
		}
	}
	// The prohibitions survive the compression, because they are the expensive lessons.
	for _, forbidden := range []string{"Never run `git commit`", "Never run mutating `wp` commands",
		"Never edit `.waypoint/streams/*.jsonl`", "only on leaf or final integration nodes"} {
		if !strings.Contains(contract, forbidden) {
			t.Errorf("AGENTS.md lost the rule %q", forbidden)
		}
	}
	// Whole-repo checks are still forbidden as an intermediate invariant, now in the approved words.
	if !strings.Contains(contract, "Never run full test suites") {
		t.Error("AGENTS.md must forbid whole-repo build and suites as a node invariant")
	}
	// The experimental surface stays out: a shape listed in the contract is a shape the release
	// promises to keep, and fork / --limit / merge --force are not that.
	for _, absent := range []string{"wp fork", "--limit", "wp merge --force"} {
		if strings.Contains(contract, absent) {
			t.Errorf("AGENTS.md must not advertise the experimental %q", absent)
		}
	}
	// One screen is the whole point of moving the reference to 'wp docs'.
	if lines := strings.Split(strings.TrimRight(contract, "\n"), "\n"); len(lines) > 56 {
		t.Errorf("AGENTS.md is %d lines; the contract is meant to fit one screen", len(lines))
	}
	if bytes := len(contract); bytes > 5000 {
		t.Errorf("AGENTS.md is %d bytes; it is loaded into every agent context", bytes)
	}

	ignore, err := os.ReadFile(filepath.Join(h.dir, ".gitignore"))
	if err != nil {
		t.Fatalf(".gitignore: %v", err)
	}
	// One block, not four names: the sandboxes fall under ".waypoint/*", and the two durable parts
	// are opened back up by the negations.
	for _, want := range []string{".waypoint/*", "!.waypoint/AGENTS.md", "!.waypoint/archive/"} {
		if !strings.Contains(string(ignore), want) {
			t.Errorf(".gitignore is missing %q:\n%s", want, ignore)
		}
	}
	if strings.Contains(string(ignore), ".waypoint/worktrees/") {
		t.Errorf("the legacy rule list must not be written:\n%s", ignore)
	}

	// init never commits (SPEC.md: no implicit commits).
	if status := strings.TrimSpace(h.git("status", "--porcelain")); status == "" {
		t.Error("init should leave the new files unstaged for review")
	}
	// Re-running says so plainly, in one line that names the contract, and keeps the files.
	second := h.wp("init").mustOK(t)
	if !strings.Contains(second, "Already initialized (contract "+agentsRevision()+"). Nothing changed; use --force to overwrite AGENTS.md.") {
		t.Errorf("second init must report that the repository is already set up:\n%s", second)
	}
	if strings.Contains(second, "AGENTS.md  written") {
		t.Errorf("a repeated init must not claim it wrote the contract:\n%s", second)
	}
	doc := decode(t, h.wp("--json", "init").mustOK(t))
	if doc["agents"] != "unchanged" || doc["gitignore"] != "already ignored" || doc["already"] != true {
		t.Errorf("init --json must still report each state: %v / %v / %v",
			doc["agents"], doc["gitignore"], doc["already"])
	}
	if doc["contract"].(string) != agentsRevision() || doc["contract_outdated"] != false {
		t.Errorf("the fresh contract must report its hash and no drift: %v", doc["contract"])
	}
	if lines := strings.Count(h.git("log", "--oneline"), "\n"); lines != 1 {
		t.Errorf("init created commits, want none")
	}
}

func TestCLIInitJSONIsMachineReadable(t *testing.T) {
	h := newBinaryHarness(t)
	out := h.wp("init", "--json").mustOK(t)
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("init --json: %v\n%s", err, out)
	}
	for _, key := range []string{"ok", "command", "root", "agents", "gitignore", "stream", "wp_version"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("missing key %q in %v", key, doc)
		}
	}
	if doc["stream"] != "main" {
		t.Errorf("stream = %v, want the branch name main", doc["stream"])
	}
}

// idBehind reads the full uuid of the node that prints a given handle, so a test can address it:
// the handle itself is a label, and wp resolves only an alias or a whole uuid.
func idBehind(t *testing.T, h *harness, handle string) string {
	t.Helper()
	for _, n := range statusNodes(t, h.wp("--json", "status").decoded(t)) {
		if n["short"] == handle || n["alias"] == handle {
			return n["id"].(string)
		}
	}
	t.Fatalf("no node prints the handle %s", handle)
	return ""
}

func TestCLIAddAndStatusGraph(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)

	first := h.wp("add", "parse the token header", "--invariant", "go test ./auth -run TestParse").mustOK(t)
	idA := strings.Fields(strings.SplitN(first, "\n", 2)[0])[0]
	if len(idA) != 8 {
		t.Fatalf("add printed %q as the node handle, want 8 characters", idA)
	}
	// The handle is what the CLI prints and what a reader recognises; the uuid is what a caller
	// types back, because a node is addressed by alias or by its full uuid.
	uuidA := idBehind(t, h, idA)

	second := h.wp("add", "validate expiry", "--invariant", "go test ./auth -run TestExpiry",
		"--after", uuidA).mustOK(t)
	idB := strings.Fields(strings.SplitN(second, "\n", 2)[0])[0]
	uuidB := idBehind(t, h, idB)

	h.wp("add", "sign tokens", "--invariant", "go test ./auth -run TestSign", "--after", uuidA).mustOK(t)
	join := h.wp("add", "wire handlers", "--invariant", "go test ./api -run TestWiring",
		"--after", uuidA, "--after", uuidB, "--review").mustOK(t)
	joinID := strings.Fields(strings.SplitN(join, "\n", 2)[0])[0]

	doc := h.wp("status", "--json").decoded(t)
	nodes := statusNodes(t, doc)
	if doc["node_count"] != float64(len(nodes)) {
		t.Errorf("node_count = %v, want the length of the nodes array", doc["node_count"])
	}
	if _, stale := doc["graph"]; stale {
		t.Error("status --json must not keep the old graph key next to nodes")
	}
	if len(nodes) != 4 {
		t.Fatalf("status shows %d nodes, want 4", len(nodes))
	}
	byID := map[string]map[string]any{}
	for _, n := range nodes {
		byID[n["short"].(string)] = n
	}
	if byID[joinID] == nil {
		t.Fatalf("join node %s missing from status", joinID)
	}
	// Topological order: the join node comes last, parents before children.
	if nodes[len(nodes)-1]["short"].(string) != joinID {
		t.Errorf("status order = %v, want the integration node last",
			func() []string {
				out := make([]string, 0, len(nodes))
				for _, n := range nodes {
					out = append(out, n["short"].(string))
				}
				return out
			}())
	}
	joinNode := byID[joinID]
	if len(joinNode["parents"].([]any)) != 2 {
		t.Errorf("join node has %d parents, want 2 (--after is repeatable)", len(joinNode["parents"].([]any)))
	}
	// The parents print as the handles a reader recognises - not as UUIDv7 strings that share their
	// leading characters because the batch was added in the same millisecond. The uuids are there too.
	if got := joinNode["parents"]; fmt.Sprint(got) != fmt.Sprint([]any{idA, idB}) {
		t.Errorf("join node parents = %v, want the two parent handles [%s %s]", got, idA, idB)
	}
	if ids := byID[idA]["parent_ids"]; fmt.Sprint(ids) != "[]" {
		t.Errorf("a root carries parent_ids %v, want none", ids)
	}
	if got, want := joinNode["parent_ids"].([]any)[0].(string), byID[idA]["id"].(string); got != want {
		t.Errorf("join parent_ids[0] = %v, want the parent uuid %v", got, want)
	}
	if joinNode["status"] != "PENDING" {
		t.Errorf("join node status = %v, want PENDING while parents are unverified", joinNode["status"])
	}
	if joinNode["review"] != true {
		t.Error("--review was not recorded")
	}
	if byID[idA]["status"] != "READY" {
		t.Errorf("root node status = %v, want READY", byID[idA]["status"])
	}
	if byID[idB]["status"] != "PENDING" {
		t.Errorf("child status = %v, want PENDING until its parent verifies", byID[idB]["status"])
	}
	// ".workable" is a list of node objects in every document, so the loop a worker writes against
	// 'wp next' also reads 'wp status'; the plain names stay under ".workable_handles".
	if open := workableEntries(t, doc["workable"]); len(open) != 1 || open[0]["short"] != idA {
		t.Errorf("workable = %v, want only the root node %s", open, idA)
	}
	if fmt.Sprint(doc["workable_handles"]) != fmt.Sprint([]any{idA}) {
		t.Errorf("workable_handles = %v, want [%s]", doc["workable_handles"], idA)
	}
	if doc["stream"] != "main" || doc["merged"] != false {
		t.Errorf("stream metadata = %v/%v", doc["stream"], doc["merged"])
	}
	if doc["base_commit"].(string) == "" {
		t.Error("the stream must record the commit it started from")
	}

	text := h.wp("status").mustOK(t)
	// One flat line per node: handle, status, the intent in full. Dependencies and the invariant are
	// reported by wp graph and wp next, not by the status canvas.
	for _, want := range []string{"parse the token header", "wire handlers", "READY", idA} {
		if !strings.Contains(text, want) {
			t.Errorf("status text is missing %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Errorf("status indents a line, so it reads as a code block:\n%q", line)
		}
	}
	invariants := 0
	for _, n := range statusNodes(t, h.wp("--json", "status").decoded(t)) {
		if strings.Contains(fmt.Sprint(n["invariant"]), "go test ./api") {
			invariants++
		}
	}
	if invariants == 0 {
		t.Error("the invariant of the join node is missing from the document")
	}
	edges := h.wp("--json", "graph").decoded(t)["edges"].([]any)
	if len(edges) == 0 {
		t.Error("wp graph lost the dependency edges")
	}

	// A full uuid addresses a node, and so does the handle printed for it: every command line wp
	// suggests is written with that handle, so it has to be typeable back.
	full := byID[idB]["id"].(string)
	h.wp("add", "reject weak keys", "--invariant", "go test ./auth -run TestWeak", "--after", full).mustOK(t)
	if len(statusNodes(t, h.wp("status", "--json").decoded(t))) != 5 {
		t.Error("resolving a dependency by full uuid failed")
	}
	h.wp("add", "printed handle works", "--invariant", "go test ./auth -run TestHandle", "--after", idB).
		mustOK(t)
	// A fragment of an id is not an address: the head of a UUIDv7 is a millisecond timestamp, so a
	// batch of nodes added together shares it.
	h.wp("add", "orphan", "--invariant", "go test ./auth -run TestOrphan",
		"--after", strings.ReplaceAll(full, "-", "")[:12]).mustFail(t, exitUser)
}

func TestCLIAddRequiresIntentAndInvariant(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)

	stderr := h.wp("add", "no invariant here").mustFail(t, exitUser)
	if !strings.Contains(stderr, "invariant") {
		t.Errorf("the message should name the missing invariant:\n%s", stderr)
	}
	if code := errorCode(t, h.wp("--json", "add", "x").decodedError(t)); code != string(CodeInvariant) {
		t.Errorf("error code = %s, want %s", code, CodeInvariant)
	}
	h.wp("add").mustFail(t, exitUser)
	h.wp("add", "one", "two").mustFail(t, exitUser)
	h.wp("add", "   ", "--invariant", "true").mustFail(t, exitUser)

	// The intent is positional and the option may come before it.
	out := h.wp("add", "--invariant", "go test ./x -run TestFlagFirst", "flag order does not matter").mustOK(t)
	if !strings.Contains(out, "flag order does not matter") {
		t.Errorf("unexpected add output:\n%s", out)
	}
}

// TestCLIUnknownAndAmbiguousIDs is the id contract in one place: an <id> is an alias or the full
// uuid, and the printed handle stays a label. The ids of one run share their uuidv7 head, which
// used to make a short prefix ambiguous; such an input is now simply unknown, and the refusal says
// what it accepts instead of listing candidates.
func TestCLIUnknownAndAmbiguousIDs(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("add", "first node", "--invariant", "true", "--as", "named").mustOK(t)
	added := h.wp("--json", "add", "second node", "--invariant", "true").decoded(t)
	node := added["node"].(map[string]any)
	id, short := node["id"].(string), node["short"].(string)
	head := strings.ReplaceAll(id, "-", "")[:8]

	// The three accepted forms address a node: alias, full uuid, printed handle.
	h.wp("add", "dependent", "--invariant", "true", "--after", "named", "--after", id).mustOK(t)
	h.wp("add", "by handle", "--invariant", "true", "--after", short).mustOK(t)

	for _, input := range []string{head, "deadbeef", "never-named", strings.ReplaceAll(id, "-", "")[:12]} {
		stderr := h.wp("--json", "add", "dependent", "--invariant", "true", "--after", input).
			mustFail(t, exitUser)
		if !strings.Contains(stderr, "no node matches") || !strings.Contains(stderr, input) {
			t.Errorf("the refusal must name %q:\n%s", input, stderr)
		}
		if code := errorCode(t, h.wp("--json", "add", "dependent", "--invariant", "true",
			"--after", input).decodedError(t)); code != string(CodeUnknownNode) {
			t.Errorf("error code = %s, want %s for %q", code, CodeUnknownNode, input)
		}
	}

	// A hex fragment is the form that stopped working, so the refusal names the accepted ones, points
	// at wp status and says which form is gone.
	dashless := strings.ReplaceAll(id, "-", "")
	stderr := h.wp("add", "dependent", "--invariant", "true", "--after", dashless[:12]).mustFail(t, exitUser)
	for _, want := range []string{"alias", "handle", "full 36 character uuid", "wp status", "not resolved"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the refusal of a hex fragment must say %q:\n%s", want, stderr)
		}
	}
	// The shared head of a batch is 8 characters long, the same length as a printed handle, and is
	// still nothing to address: it is reported as an unknown node rather than as a near miss.
	if stderr := h.wp("add", "dependent", "--invariant", "true", "--after", head).mustFail(t, exitUser); !strings.Contains(stderr, "no node matches") {
		t.Errorf("the shared head of a batch must be an ordinary unknown: \n%s", stderr)
	}
	if strings.Contains(stderr, "ambiguous") {
		t.Errorf("an id that matches several nodes is unknown now, not ambiguous:\n%s", stderr)
	}

	// A word that cannot be a fragment of an id is refused without the lesson about prefixes.
	stderr = h.wp("add", "dependent", "--invariant", "true", "--after", "never-named").mustFail(t, exitUser)
	if strings.Contains(stderr, "no longer resolved") {
		t.Errorf("no prefix lesson for a name that never was one:\n%s", stderr)
	}

	// An unknown stream is not an error: status reports an empty graph, which is what
	// an agent needs before the first add on a new branch.
	empty := h.wp("--json", "status", "-s", "no-such-stream-at-all").mustOK(t)
	var doc map[string]any
	if err := json.Unmarshal([]byte(empty), &doc); err != nil {
		t.Fatalf("status --json on an unknown stream: %v", err)
	}
	if doc["exists"] != false || len(statusNodes(t, doc)) != 0 {
		t.Errorf("unknown stream should report an empty graph, got %v", doc)
	}
}

func TestCLIStreamSelectionAndListing(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("add", "on the main branch", "--invariant", "true").mustOK(t)

	// A feature branch maps to its own stream file.
	h.branch("feat/auth-refactor")
	h.wp("add", "on the feature branch", "--invariant", "true").mustOK(t)
	if _, err := os.Stat(filepath.Join(h.dir, ".waypoint", "streams", "feat-auth-refactor.jsonl")); err != nil {
		t.Fatalf("the branch name was not mapped to a stream file: %v", err)
	}

	status := h.wp("status").mustOK(t)
	if !strings.Contains(status, "stream feat-auth-refactor") || strings.Contains(status, "on the main branch") {
		t.Errorf("status shows the wrong stream:\n%s", status)
	}

	// --stream overrides the branch.
	other := h.wp("-s", "main", "status").mustOK(t)
	if !strings.Contains(other, "on the main branch") {
		t.Errorf("--stream did not select the stream:\n%s", other)
	}

	h.wp("stream", "new", "spike/wal-research").mustOK(t)
	if _, err := os.Stat(filepath.Join(h.dir, ".waypoint", "streams", "spike-wal-research.jsonl")); err != nil {
		t.Errorf("stream new did not create the journal: %v", err)
	}
	h.wp("stream", "new", "spike/wal-research").mustFail(t, exitUser)

	listing := h.wp("stream", "list").mustOK(t)
	for _, want := range []string{"main", "feat-auth-refactor", "spike-wal-research"} {
		if !strings.Contains(listing, want) {
			t.Errorf("stream list is missing %q:\n%s", want, listing)
		}
	}
	rows := h.wp("stream", "list", "--json").decoded(t)["streams"].([]any)
	if len(rows) != 3 {
		t.Fatalf("stream list returned %d rows, want 3", len(rows))
	}
	first := rows[0].(map[string]any)
	if first["feature"] != "feat-auth-refactor" || first["state"] != "active" {
		t.Errorf("unexpected row %v", first)
	}
}

func TestCLIStreamValidationAndDetachedHead(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("--json", "stream", "new", "../escape").mustFail(t, exitUser)
	h.wp("stream", "new", "bad name").mustFail(t, exitUser)

	h.git("checkout", "-q", "--detach")
	stderr := h.wp("status").mustFail(t, exitUser)
	if !strings.Contains(stderr, "detached") {
		t.Errorf("detached HEAD should be explained:\n%s", stderr)
	}
	if code := errorCode(t, h.wp("--json", "status").decodedError(t)); code != string(CodeNoBranch) {
		t.Errorf("error code = %s, want %s", code, CodeNoBranch)
	}
	// Even detached, an explicit stream still works.
	h.wp("-s", "main", "status").mustOK(t)
}

func TestCLIEmptyAndUnbornRepositories(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// No repository at all.
	out := runIn(t.TempDir(), nil, binary(t), "status").exec(t)
	if out.code != exitUser || !strings.Contains(out.stderr, "git repository") {
		t.Errorf("outside a repository: code %d, stderr:\n%s", out.code, out.stderr)
	}
	if code := errorCode(t, runIn(t.TempDir(), nil, binary(t), "--json", "init").exec(t).decodedError(t)); code != string(CodeNoRepo) {
		t.Errorf("error code = %s, want %s", code, CodeNoRepo)
	}

	// Repository without commits.
	dir := t.TempDir()
	h := &harness{dir: dir, t: t, bin: binary(t)}
	h.git("init", "-q", "-b", "main", dir)
	h.wp("init").mustOK(t)
	if !strings.Contains(h.wp("status").mustOK(t), "no nodes yet") {
		t.Error("an empty repository should still report an empty graph")
	}
}

func TestCLIJournalFileIsAppendOnlyNumbered(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("add", "first", "--invariant", "true").mustOK(t)
	h.wp("add", "second", "--invariant", "true").mustOK(t)
	h.wp("add", "third", "--invariant", "true").mustOK(t)

	raw, err := os.ReadFile(filepath.Join(h.dir, ".waypoint", "streams", "main.jsonl"))
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 4 { // STREAM_CREATED + three nodes
		t.Fatalf("journal has %d records, want 4:\n%s", len(lines), raw)
	}
	var last float64
	for i, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("record %d: %v", i+1, err)
		}
		seq := rec["seq"].(float64)
		if seq != last+1 {
			t.Errorf("record %d has seq %v, want %v: sequence numbers must be gapless", i+1, seq, last+1)
		}
		last = seq
		if rec["v"].(float64) != float64(ledger.Version) {
			t.Errorf("record %d has version %v, want %v", i+1, rec["v"], ledger.Version)
		}
		if node, ok := rec["node"].(string); ok && i > 0 && len(node) != 36 {
			t.Errorf("record %d stores node id %q, want the full uuid", i+1, node)
		}
	}
}

func TestCLIDamagedJournalIsReported(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("add", "first", "--invariant", "true").mustOK(t)

	path := filepath.Join(h.dir, ".waypoint", "streams", "main.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := os.WriteFile(path, append(raw, []byte("{ not json }\n")...), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := h.wp("--json", "status")
	if out.code != exitInternal {
		t.Fatalf("a corrupt journal must not exit 0: %d\n%s", out.code, out.stderr)
	}
	if code := errorCode(t, out.decodedError(t)); code != string(CodeJournal) {
		t.Errorf("error code = %s, want %s", code, CodeJournal)
	}
}

// TestCLIContractIsComplete pins the command surface of SPEC.md section 5: every verb
// exists, is implemented, and nothing outside the contract crept in. `graph` is the read-only tree
// view added for 0.3.0, `diff` for the 0.5.0 applied-state split; the spec section and the README
// list are refreshed by the release node that
// is allowed to edit them, so the pin is what keeps the two from drifting silently.
func TestCLIContractIsComplete(t *testing.T) {
	want := []string{
		"init", "stream", "fsck", "add", "rm", "edit", "link", "fork", "pick",
		"next", "start", "verify", "replay",
		"status", "graph", "inspect", "history", "logs", "approve", "merge", "version", "docs",
		"diff",
	}
	for _, name := range want {
		cmd, ok := commands[name]
		if !ok {
			t.Errorf("wp %s is missing from the CLI", name)
			continue
		}
		if cmd.run == nil {
			t.Errorf("wp %s is declared but not implemented", name)
		}
		if cmd.summary == "" {
			t.Errorf("wp %s has no help summary", name)
		}
	}
	for name := range commands {
		if name == "help" {
			continue
		}
		found := false
		for _, w := range want {
			if w == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("wp %s is not part of the specified interface", name)
		}
	}

	// The contract and the surface are allowed to differ in exactly one direction: a command or an
	// option marked experimental is documented in --help and NOT in the agent contract. An agent that
	// reads the contract must never be told about a shape this release has not agreed to keep, and a
	// verb that the contract does promise must exist in the binary.
	contract := agentsMarkdown
	for name, cmd := range commands {
		if cmd.experimental {
			if strings.Contains(contract, "wp "+name) {
				t.Errorf("wp %s is experimental and must not appear in the agent contract", name)
			}
			if !strings.Contains(runIn(t.TempDir(), nil, binary(t), "help", name).exec(t).stdout,
				"Experimental") {
				t.Errorf("wp help %s must say the command is experimental", name)
			}
			continue
		}
	}

	// The spec commands that take an id are all wired, and an id is an alias or a full uuid.
	for _, name := range []string{"start", "verify", "replay", "rm", "edit", "fork", "inspect", "approve"} {
		out := runIn(t.TempDir(), nil, binary(t), "--json", name,
			"01a23e00-1111-7a2b-9c01-000000f00ed1").exec(t)
		if out.code == exitOK {
			t.Errorf("wp %s succeeded outside a repository", name)
		}
		if strings.Contains(out.stderr, string(CodeInternal)) {
			// A verb that is wired answers with the interface's own refusal. An internal error here
			// means the dispatcher fell through, which is what the deleted not_implemented stub
			// machinery used to be able to say.
			t.Errorf("wp %s reports an internal error outside a repository: %s", name, out.stderr)
		}
	}
}

func TestCLIHelpAndVersion(t *testing.T) {
	bin := binary(t)
	out := runIn(t.TempDir(), nil, bin, "--help").exec(t)
	if out.code != exitOK {
		t.Errorf("wp --help exited %d", out.code)
	}
	for _, want := range []string{"wp init", "wp add", "wp status", "wp verify", "wp merge", "AGENTS.md"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("help output is missing %q", want)
		}
	}
	if strings.Contains(out.stdout, "milestone M") {
		t.Error("every specified command is implemented; help should not advertise milestones")
	}
	runIn(t.TempDir(), nil, bin, "help", "add").exec(t).mustOK(t)
	if code := runIn(t.TempDir(), nil, bin, "nope").exec(t).code; code != exitUser {
		t.Errorf("unknown command exit code = %d, want %d", code, exitUser)
	}
	versionOut := runIn(t.TempDir(), nil, bin, "version").exec(t).mustOK(t)
	if !strings.Contains(versionOut, version) {
		t.Errorf("wp version printed %q, want it to contain %s", versionOut, version)
	}
}

func TestCLIStreamListIncludesArchivedJournals(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)
	h.wp("add", "finished work", "--invariant", "true").mustOK(t)

	// A merged stream lands in archive/ (wp merge writes it in M4); listing must read it.
	archive := filepath.Join(h.dir, ".waypoint", "archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	record := `{"v":1,"seq":1,"ts":"2026-01-01T00:00:00Z","type":"STREAM_CREATED","data":{"feature":"old-feature","base_commit":"abc"}}` + "\n" +
		`{"v":1,"seq":2,"ts":"2026-01-01T00:00:01Z","type":"NODE_ADDED","node":"01a23e00-1111-7a2b-9c01-000000f00ed1","data":{"intent":"done","invariant":"true"}}` + "\n" +
		`{"v":1,"seq":3,"ts":"2026-01-01T00:00:02Z","type":"GRAPH_MERGED","data":{"branch":"feat/old","nodes":["01a23e00-1111-7a2b-9c01-000000f00ed1"]}}` + "\n"
	if err := os.WriteFile(filepath.Join(archive, "old-feature.jsonl"), []byte(record), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	rows := h.wp("stream", "list", "--json").decoded(t)["streams"].([]any)
	if len(rows) != 2 {
		t.Fatalf("stream list returned %d rows, want 2: %v", len(rows), rows)
	}
	byFeature := map[string]map[string]any{}
	for _, row := range rows {
		m := row.(map[string]any)
		byFeature[m["feature"].(string)] = m
	}
	old, ok := byFeature["old-feature"]
	if !ok {
		t.Fatalf("the archived stream is missing from the listing: %v", rows)
	}
	if old["state"] != "archived" || old["merged"] != true || old["nodes"].(float64) != 1 {
		t.Errorf("archived row is wrong: %v", old)
	}
	if current := byFeature["main"]; current["state"] != "active" || current["merged"] != false {
		t.Errorf("active row is wrong: %v", current)
	}
	text := h.wp("stream", "list").mustOK(t)
	if !strings.Contains(text, "archived") || !strings.Contains(text, "merged") {
		t.Errorf("listing text should show both states:\n%s", text)
	}
}

func TestCLIPlannedNodesOnAnUnbornBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	h := &harness{dir: dir, t: t, bin: binary(t)}
	h.git("init", "-q", "-b", "feat/unborn", dir)

	h.wp("init").mustOK(t)
	// A branch exists before its first commit, so the graph can be planned already.
	out := h.wp("add", "plan before the first commit", "--invariant", "go test ./x -run TestPlan")
	out.mustOK(t)
	if !strings.Contains(out.stderr, "no commits yet") {
		t.Errorf("planning without commits should be announced:\n%s", out.stderr)
	}
	doc := h.wp("status", "--json").decoded(t)
	if doc["base_commit"] != "" {
		t.Errorf("base_commit = %v, want empty until a commit exists", doc["base_commit"])
	}
	if len(statusNodes(t, doc)) != 1 {
		t.Error("the planned node is missing")
	}
	if doc["stream"] != "feat-unborn" {
		t.Errorf("stream = %v, want the unborn branch mapped to a stream", doc["stream"])
	}

	// Once there is a commit, new streams record the base commit.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	h.git("add", "main.go")
	h.git("commit", "-qm", "first commit")
	h.wp("stream", "new", "after-first-commit").mustOK(t)
	after := h.wp("--json", "-s", "after-first-commit", "status").decoded(t)
	if len(after["base_commit"].(string)) != 40 {
		t.Errorf("base_commit = %q, want a commit id", after["base_commit"])
	}
	if after["exists"] != true {
		t.Error("stream new must create the journal file")
	}
}

func TestCLINextAndStartIsolateParallelNodes(t *testing.T) {
	h := newBinaryHarness(t)
	h.wp("init").mustOK(t)

	leftID, left := planNode(t, h, "add the parser", "go test ./auth -run TestParse")
	rightID, right := planNode(t, h, "add the keystore", "go test ./auth -run TestKeystore")

	listing := h.wp("next", "--json").decoded(t)
	if listing["count"].(float64) != 2 {
		t.Fatalf("wp next returned %v nodes, want both independent nodes offered in parallel", listing["count"])
	}

	leftPath := strings.TrimSpace(h.wp("start", leftID).mustOK(t))
	rightPath := strings.TrimSpace(h.wp("start", rightID).mustOK(t))
	if leftPath == rightPath {
		t.Fatal("two nodes were given the same working directory")
	}
	for _, path := range []string{leftPath, rightPath} {
		if _, err := os.Stat(filepath.Join(path, "a.go")); err != nil {
			t.Errorf("the sandbox %s has no checkout: %v", path, err)
		}
	}

	// Isolation: work in one sandbox must never appear in the other, and neither may
	// touch the developer tree.
	if err := os.WriteFile(filepath.Join(leftPath, "parser.go"), []byte("package auth\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rightPath, "parser.go")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the sibling sandbox sees the work of the other node")
	}
	if _, err := os.Stat(filepath.Join(h.dir, "parser.go")); !errors.Is(err, os.ErrNotExist) {
		t.Error("node work leaked into the developer working tree")
	}
	if out := h.git("-C", leftPath, "status", "--porcelain"); !strings.Contains(out, "parser.go") {
		t.Errorf("the sandbox is not a git working directory: %q", out)
	}

	// Both sandboxes are registered worktrees on their own temporary branches.
	worktrees := h.git("worktree", "list", "--porcelain")
	for _, handle := range []string{left, right} {
		if !strings.Contains(worktrees, "branch refs/heads/wp/main/"+handle) {
			t.Errorf("no temporary branch for %s in:\n%s", handle, worktrees)
		}
	}
	// The developer branch has no commits from wp: no implicit commits.
	log := strings.TrimSpace(h.git("log", "--oneline"))
	if strings.Contains(log, "wp:") {
		t.Errorf("wp committed to the developer branch:\n%s", log)
	}

	doc := h.wp("status", "--json").decoded(t)
	running := 0
	for _, item := range doc["nodes"].([]any) {
		node := item.(map[string]any)
		if node["status"] == "RUNNING" {
			running++
			if node["worktree"] == "" || node["branch"] == "" {
				t.Errorf("running node without a recorded sandbox: %v", node)
			}
		}
	}
	if running != 2 {
		t.Errorf("%d RUNNING nodes, want 2", running)
	}
	if len(h.wp("next", "--json").decoded(t)["nodes"].([]any)) != 0 {
		t.Error("started nodes must leave wp next")
	}

	// Re-running start gives the path again, which is how an agent recovers a shell.
	again := h.wp("start", leftID)
	again.mustOK(t)
	if strings.TrimSpace(again.stdout) != leftPath {
		t.Errorf("second start printed %q, want %q", again.stdout, leftPath)
	}
	if !strings.Contains(again.stderr, "reusing") {
		t.Errorf("second start should say it reused the sandbox:\n%s", again.stderr)
	}
}

// TestSurfaceMatchesGolden pins the whole machine-readable surface in one reviewed file: every
// command, every flag with its kind, and the keys of the node document. A change to the surface is
// a diff in testdata/surface.golden that a human reviews, not a quiet widening of what agents read
// - the shapes grew in 0.4.0 (link, pick, the merge session) and the file is how the next release
// sees them grow or shrink.
func TestSurfaceMatchesGolden(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	plain := addNode(t, c, "the surface node", "test -f x.txt")
	verified := addNode(t, c, "the verified node", "test -f y.txt")
	buildNode(t, c, verified, "y.txt", "one\n")
	forked := forkHandle(t, c, verified, "the forked hypothesis")

	// The node document is the machine surface an agent reads: the union of the keys of a plain
	// node, a verified node and a fork is the shape the golden holds.
	fields := map[string]bool{}
	for _, n := range []string{plain, verified, forked} {
		for k := range nodeFor(t, c, n) {
			fields[k] = true
		}
	}

	var lines []string
	lines = append(lines, "# commands")
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	lines = append(lines, names...)

	lines = append(lines, "", "# flags")
	for _, spec := range flagSpecs {
		kind := "bool"
		if spec.value {
			kind = "value"
		}
		lines = append(lines, spec.name+":"+kind)
	}

	lines = append(lines, "", "# node fields")
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines = append(lines, keys...)
	got := strings.Join(lines, "\n") + "\n"

	path := filepath.Join("testdata", "surface.golden")
	if os.Getenv("WP_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write the golden: %v", err)
		}
		t.Logf("golden written to %s; review it, then run without WP_UPDATE_GOLDEN", path)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the golden %s: %v (update it with WP_UPDATE_GOLDEN=1 after review)", path, err)
	}
	if string(want) != got {
		t.Errorf("the surface differs from the golden file; review the diff, then update with "+
			"WP_UPDATE_GOLDEN=1:\n--- golden ---\n%s\n--- current ---\n%s", want, got)
	}
}
