package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReleaseScenario is the invariant of the whole tool: one continuous walk through the
// lifecycle on a real Go module, driven through the built binary, with real `go test`
// invariants. Parallel branches, a healing cycle, a review gate, an upstream change with a
// replay, and a merge that must leave a working tree a human can simply test and commit.

func TestReleaseScenario(t *testing.T) {
	if testing.Short() {
		t.Skip("the release scenario runs go test; skipped in -short mode")
	}
	h := newBinaryHarness(t)
	write(t, h.dir, "go.mod", "module demo\n\ngo 1.27\n")
	write(t, h.dir, "token/token.go", "package token\n\n// Parse returns the header of a dotted token.\nfunc Parse(value string) string { return \"\" }\n")
	write(t, h.dir, "token/token_test.go", "package token\n\nimport \"testing\"\n\nfunc TestParse(t *testing.T) {\n\tif got := Parse(\"abc.def\"); got != \"abc\" {\n\t\tt.Fatalf(\"Parse = %q, want %q\", got, \"abc\")\n\t}\n}\n")
	write(t, h.dir, "store/store.go", "package store\n\nimport \"errors\"\n\n// Open reads a record by key.\nfunc Open(path string) (string, error) { return \"\", errors.New(\"not implemented\") }\n")
	write(t, h.dir, "store/store_test.go", "package store\n\nimport \"testing\"\n\nfunc TestOpen(t *testing.T) {\n\tif got, err := Open(\"demo\"); err != nil {\n\t\tt.Fatalf(\"Open: %v\", err)\n\t} else if got == \"\" {\n\t\tt.Fatal(\"Open returned nothing\")\n\t}\n}\n")
	write(t, h.dir, "api/api.go", "package api\n")
	write(t, h.dir, "api/api_test.go", "package api\n\nimport (\n\t\"testing\"\n\n\t\"demo/store\"\n\t\"demo/token\"\n)\n\nfunc TestWiring(t *testing.T) {\n\tif token.Parse(\"abc.def\") != \"abc\" {\n\t\tt.Fatal(\"the router needs a working parser\")\n\t}\n\tif _, err := store.Open(\"demo\"); err != nil {\n\t\tt.Fatalf(\"the router needs a working store: %v\", err)\n\t}\n}\n")
	h.git("add", "-A")
	h.git("commit", "-qm", "demo module with failing behaviour tests")

	h.wp("init").mustOK(t)

	// --- plan: two independent atoms, an integration node that waits for both, plus a
	// self-contained fourth node that can run in parallel with everything.
	parseID, parseHandle := planNode(t, h, "make token.Parse return the header", "go test ./token -run 'TestParse$|TestParseHeader' -count=1")
	storeID, storeHandle := planNode(t, h, "make store.Open read a record", "go test ./store -run TestOpen -count=1")
	nonceID, nonceHandle := planNode(t, h, "add token.Nonce for replay protection", "go test ./token -run TestNonce -count=1")
	wireID, wireHandle := planNode(t, h, "wire token and store into the router", "go test ./api -run TestWiring -count=1",
		"--after", parseID, "--after", storeID, "--review")

	// The integration node is not offered until both parents are green.
	first := decode(t, h.wp("next", "--json").mustOK(t))
	if first["count"].(float64) != 3 {
		t.Fatalf("wp next offered %v nodes, want the three independent ones", first["count"])
	}
	if listed := nodeHandlesOf(first["nodes"]); !slices.Contains(listed, parseHandle) ||
		!slices.Contains(listed, storeHandle) || !slices.Contains(listed, nonceHandle) ||
		slices.Contains(listed, wireHandle) {
		t.Errorf("wp next = %v, want the three roots and not the join node", listed)
	}
	t.Logf("planned: parse=%s store=%s nonce=%s wire=%s", parseHandle, storeHandle, nonceHandle, wireHandle)

	// --- parallel work: three sandboxes exist at once and do not see each other.
	parseDir := strings.TrimSpace(h.wp("start", parseID).mustOK(t))
	storeDir := strings.TrimSpace(h.wp("start", storeID).mustOK(t))
	nonceDir := strings.TrimSpace(h.wp("start", nonceID).mustOK(t))
	if parseDir == storeDir || storeDir == nonceDir || parseDir == nonceDir {
		t.Fatal("parallel nodes were given the same sandbox")
	}
	write(t, parseDir, "token/parse.go", "package token\n\nimport \"strings\"\n\n// Split returns the header of a dotted token.\nfunc Split(value string) string { return strings.Split(value, \".\")[0] }\n")
	if _, err := os.Stat(filepath.Join(storeDir, "token", "parse.go")); !os.IsNotExist(err) {
		t.Error("work of one node leaked into a sibling sandbox")
	}

	// --- healing: store.Open is implemented wrongly, the invariant goes red twice, then green.
	write(t, storeDir, "store/open.go", "package store\n\n// Read is a first attempt that does not return anything yet.\nfunc Read(key string) string { return \"\" }\n")
	bad := h.wp("verify", storeID)
	if bad.code != exitCheck {
		t.Fatalf("a wrong implementation must exit %d, got %d\n%s", exitCheck, bad.code, bad.stderr)
	}
	if st := statusOf(t, h, storeID); st != "HEALING" {
		t.Errorf("after a failed check status = %s, want HEALING", st)
	}
	inspected := decode(t, h.wp("inspect", storeID, "--json").mustOK(t))
	if log := inspected["node"].(map[string]any)["log"].(string); !strings.Contains(log, "Open: not implemented") {
		t.Errorf("the stored log must carry the failure the agent needs:\n%s", log)
	}
	write(t, storeDir, "store/open.go", "package store\n\n// Read returns the stored record for a key.\nfunc Read(key string) string { return \"record:\" + key }\n")
	// The node replaces the stub in store.go rather than shadowing it: two declarations of
	// Open in one package would not even compile.
	write(t, storeDir, "store/store.go", "package store\n\n// Open reads a record by key.\nfunc Open(path string) (string, error) { return Read(path), nil }\n")
	healed := h.wp("verify", storeID, "--json")
	if healed.code != exitOK {
		t.Fatalf("after the fix the invariant must pass: %d\n%s\n%s", healed.code, healed.stdout, healed.stderr)
	}
	if st := statusOf(t, h, storeID); st != "VERIFIED" {
		t.Errorf("status after healing = %s, want VERIFIED", st)
	}

	// --- the two ordinary nodes finish with their own tests added to the codebase.
	write(t, parseDir, "token/header_test.go", "package token\n\nimport \"testing\"\n\nfunc TestParseHeader(t *testing.T) {\n\tif got := Parse(\"a.b.c\"); got != \"a\" {\n\t\tt.Fatalf(\"Parse = %q, want %q\", got, \"a\")\n\t}\n}\n")
	write(t, parseDir, "token/token.go", "package token\n\nimport \"strings\"\n\n// Parse returns the header of a dotted token.\nfunc Parse(value string) string { return strings.Split(value, \".\")[0] }\n")
	h.wp("verify", parseID).mustOK(t)

	write(t, nonceDir, "token/nonce.go", "package token\n\n// Nonce returns a replay-protection marker for a request id.\nfunc Nonce(id string) string { return \"nonce-\" + id }\n")
	write(t, nonceDir, "token/nonce_test.go", "package token\n\nimport \"testing\"\n\nfunc TestNonce(t *testing.T) {\n\tif got := Nonce(\"7\"); got != \"nonce-7\" {\n\t\tt.Fatalf(\"Nonce = %q\", got)\n\t}\n}\n")
	h.wp("verify", nonceID).mustOK(t)

	// --- the join node becomes workable only now, and its base holds both parents.
	if len(handlesOfWorkable(decode(t, h.wp("next", "--json").mustOK(t)))) != 1 {
		t.Fatalf("after both parents verified, wp next = %v, want only the join node",
			handlesOfWorkable(decode(t, h.wp("next", "--json").mustOK(t))))
	}
	wireDir := strings.TrimSpace(h.wp("start", wireID).mustOK(t))
	if _, err := os.Stat(filepath.Join(wireDir, "store", "open.go")); err != nil {
		t.Errorf("the join sandbox is missing the store snapshot: %v", err)
	}
	if content, err := os.ReadFile(filepath.Join(wireDir, "token", "token.go")); err != nil ||
		!strings.Contains(string(content), "strings.Split") {
		t.Errorf("the join sandbox is missing the token snapshot: %v\n%s", err, content)
	}
	write(t, wireDir, "api/router.go", "package api\n\nimport (\n\t\"demo/store\"\n\t\"demo/token\"\n)\n\n// Handle renders the auth summary for a token.\nfunc Handle(value string) (string, error) {\n\theader := token.Parse(value)\n\trecord, err := store.Open(header)\n\tif err != nil {\n\t\treturn \"\", err\n\t}\n\treturn header + \"/\" + record, nil\n}\n")
	review := h.wp("verify", wireID)
	if review.code != exitOK || !strings.Contains(review.stdout, "REVIEW") {
		t.Fatalf("a --review node must stop at REVIEW, got exit %d: %s", review.code, review.stdout)
	}
	if human := decode(t, h.wp("next", "--json").mustOK(t))["needs_human"].([]any); len(human) != 1 {
		t.Errorf("REVIEW must be reported as needing a human: %v", human)
	}
	if len(handlesOfWorkable(decode(t, h.wp("next", "--json").mustOK(t)))) != 0 {
		t.Error("a REVIEW node must not be offered as work")
	}
	approved := decode(t, h.wp("approve", wireID, "--json").mustOK(t))
	if approved["status"] != "VERIFIED" {
		t.Fatalf("after approve status = %v", approved["status"])
	}

	// --- the graph is green: nothing left to do, and a merge is what remains.
	before := strings.TrimSpace(h.git("rev-parse", "HEAD"))
	if text := h.wp("status").mustOK(t); !strings.Contains(text, "4 verified") {
		t.Errorf("status before merge:\n%s", text)
	}
	if !strings.Contains(h.wp("next").mustOK(t), "all nodes verified") {
		t.Error("wp next should say the graph is finished")
	}

	// --- reactivity: the requirement of an early node changes, the join node is invalidated
	// and has to be moved onto the new parent state.
	cascade := decode(t, h.wp("edit", parseID, "make token.Parse trim whitespace as well", "--json").mustOK(t))
	if len(cascade["invalidated"].([]any)) != 2 || len(cascade["needs_replay"].([]any)) != 2 {
		t.Errorf("the edit invalidated %v / needs replay %v, want the parse node and the join node",
			cascade["invalidated"], cascade["needs_replay"])
	}
	if st := statusOf(t, h, wireID); st != "STALE" {
		t.Fatalf("the dependent node = %s, want STALE", st)
	}
	write(t, parseDir, "token/token.go", "package token\n\nimport (\n\t\"strings\"\n)\n\n// Parse returns the trimmed header of a dotted token.\nfunc Parse(value string) string {\n\treturn strings.TrimSpace(strings.Split(value, \".\")[0])\n}\n")
	write(t, parseDir, "token/trim_test.go", "package token\n\nimport \"testing\"\n\nfunc TestParseTrimsWhitespace(t *testing.T) {\n\tif got := Parse(\" abc.def\"); got != \"abc\" {\n\t\tt.Fatalf(\"Parse = %q, want %q\", got, \"abc\")\n\t}\n}\n")
	h.wp("verify", parseID).mustOK(t)

	replayed := decode(t, h.wp("replay", wireID, "--json").mustOK(t))
	// The replay re-ran the invariant and it passed; the node still stops at REVIEW because
	// it carries --review: an agent may replay work, a human still approves it.
	if replayed["conflict"] != false || replayed["status"] != "REVIEW" {
		t.Fatalf("replay = conflict %v status %v, want a clean replay ending at the REVIEW gate",
			replayed["conflict"], replayed["status"])
	}
	if replayed["passed"] != true {
		t.Errorf("replay passed = %v, want the re-run invariant to be green", replayed["passed"])
	}
	if final := decode(t, h.wp("approve", wireID, "--json").mustOK(t)); final["status"] != "VERIFIED" {
		t.Fatalf("after the second approval status = %v, want VERIFIED", final["status"])
	}
	if carried := replayed["carried"].(float64); carried != 1 {
		t.Errorf("carried = %v, want the single commit of the node", carried)
	}
	if content, err := os.ReadFile(filepath.Join(wireDir, "token", "token.go")); err != nil ||
		!strings.Contains(string(content), "TrimSpace") {
		t.Errorf("the replayed sandbox must hold the new parent code: %v\n%s", err, content)
	}

	// --- dry run changes nothing, then the real merge assembles everything.
	dry := h.wp("merge", "--dry-run").mustOK(t)
	for _, want := range []string{"token/token.go", "store/open.go", "api/router.go", "token/nonce.go", "store/store.go"} {
		if !strings.Contains(dry, want) {
			t.Errorf("the dry run is missing %s:\n%s", want, dry)
		}
	}
	if stagedFilesOf(t, h) != "" {
		t.Error("--dry-run staged changes")
	}

	merged := h.wp("merge")
	merged.mustOK(t)
	for _, want := range []string{"merged 4 node(s)", "staged, nothing was committed"} {
		if !strings.Contains(merged.stdout, want) {
			t.Errorf("merge output is missing %q:\n%s", want, merged.stdout)
		}
	}

	// No commit, the whole graph applied, and it actually works.
	if got := strings.TrimSpace(h.git("rev-parse", "HEAD")); got != before {
		t.Errorf("HEAD moved from %s to %s: wp must not commit", before[:8], got[:8])
	}
	staged := stagedFilesOf(t, h)
	for _, want := range []string{"token/token.go", "token/header_test.go", "token/trim_test.go",
		"token/nonce.go", "token/nonce_test.go", "store/open.go", "store/store.go",
		"api/router.go"} {
		if !strings.Contains(staged, want) {
			t.Errorf("%s is not part of the assembled change:\n%s", want, staged)
		}
	}
	out, err := runIn(h.dir, nil, "go", "test", "./...", "-count=1").combined(t)
	if err != nil {
		t.Fatalf("the merged working tree must pass the project tests on the first try:\n%s", out)
	}
	if strings.Contains(out, "FAIL") {
		t.Fatalf("the merged tree fails its own tests:\n%s", out)
	}

	// Cleanup and archiving: no sandboxes, no temporary branches, journal in the archive.
	if n := worktreeEntries(t, h); n != 1 {
		t.Errorf("worktrees after merge = %d, want only the main checkout", n)
	}
	if branches := strings.TrimSpace(h.git("branch", "--list", "wp/*")); branches != "" {
		t.Errorf("temporary branches survived: %q", branches)
	}
	if _, err := os.Stat(filepath.Join(h.dir, ".waypoint", "streams", "main.jsonl")); !os.IsNotExist(err) {
		t.Error("the merged stream should no longer be active")
	}
	archived, err := os.ReadFile(filepath.Join(h.dir, ".waypoint", "archive", "main.jsonl"))
	if err != nil {
		t.Fatalf("the journal was not archived: %v", err)
	}
	if !strings.Contains(string(archived), `"type":"NODE_EDITED"`) ||
		!strings.Contains(string(archived), `"type":"NODE_REPLAYED"`) ||
		!strings.Contains(string(archived), `"type":"GRAPH_MERGED"`) {
		t.Error("the archived journal must hold the whole history of the stream")
	}
	last := strings.TrimSpace(string(archived))
	last = last[strings.LastIndex(last, "\n")+1:]
	if !strings.Contains(last, "GRAPH_MERGED") {
		t.Errorf("GRAPH_MERGED must be the final record, got: %s", last)
	}
	if listing := h.wp("stream", "list").mustOK(t); !strings.Contains(listing, "archived") ||
		!strings.Contains(listing, "merged") {
		t.Errorf("stream list should show the finished stream:\n%s", listing)
	}
	// And it refuses to be worked on any further.
	again := h.wp("--json", "merge")
	if again.code == exitOK || !strings.Contains(again.stderr, "already merged") {
		t.Errorf("merging twice must be refused: %d %s", again.code, again.stderr)
	}
}

// planNode adds a node and returns the two names it carries: the full uuid, which is what an id
// argument must be, and the handle, which is what the CLI prints and a reader recognises.
func planNode(t *testing.T, h *harness, intent, invariant string, extra ...string) (id, handle string) {
	t.Helper()
	args := append([]string{"add", intent, "--invariant", invariant}, extra...)
	out := h.wp(args...).mustOK(t)
	handle = strings.Fields(strings.SplitN(out, "\n", 2)[0])[0]
	return idBehind(t, h, handle), handle
}

// stagedFilesOf reads what the merge staged, as one string the caller greps.
func stagedFilesOf(t *testing.T, h *harness) string {
	t.Helper()
	return strings.Join(stagedFilesIn(t, h.dir), "\n")
}

// worktreeEntries counts the worktrees git knows about, the checkout itself included.
func worktreeEntries(t *testing.T, h *harness) int {
	t.Helper()
	return worktreeEntriesIn(t, h.dir)
}

func nodeHandlesOf(raw any) []string {
	nodes, _ := raw.([]any)
	out := make([]string, 0, len(nodes))
	for _, item := range nodes {
		out = append(out, item.(map[string]any)["short"].(string))
	}
	return out
}

// handlesOfWorkable reads the open work straight off ".workable", which holds node objects exactly
// like ".running" does - the shape an agent loop parses first.
func handlesOfWorkable(doc map[string]any) []string { return nodeHandlesOf(doc["workable"].([]any)) }

func statusOf(t *testing.T, h *harness, handle string) string {
	t.Helper()
	doc := decode(t, h.wp("status", "--json").mustOK(t))
	for _, item := range doc["nodes"].([]any) {
		n := item.(map[string]any)
		if n["short"] == handle || n["id"] == handle {
			return n["status"].(string)
		}
	}
	t.Fatalf("no node %s in the status output", handle)
	return ""
}
