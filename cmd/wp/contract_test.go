package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The four things an upgraded binary owes an agent: a contract that says which build wrote it,
// a diff that survives the deletion of its sandbox, honest counts for a noisy change, and a JSON
// document without empty placeholders.

func TestScenarioContractHashTravelsWithTheBinary(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	path := filepath.Join(c.dir, ".waypoint", "AGENTS.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	body := string(raw)
	if !strings.HasPrefix(body, "---\n") || !strings.Contains(body, "revision: "+agentsRevision()+"\n") {
		t.Fatalf("the generated contract must carry its revision (<version>+<template hash>):\n%s", firstLines(body, 5))
	}
	if strings.Contains(body, "template:") {
		t.Error("the one-line revision replaced the two-key frontmatter")
	}
	if !strings.Contains(body, agentsMarker) {
		t.Error("the contract body must follow the frontmatter")
	}

	// A fresh repository agrees with the binary, and says so without nagging.
	doc := c.json("status", "--json")
	if doc["contract_outdated"] != false {
		t.Errorf("contract_outdated = %v, want false after a fresh init", doc["contract_outdated"])
	}
	if _, _, stderr := c.run("status"); strings.Contains(stderr, "warning") {
		t.Errorf("an up to date contract must stay quiet:\n%s", stderr)
	}

	// An old contract (same tool, older template) is reported, not silently obeyed.
	stale := strings.Replace(body, "revision: "+agentsRevision(), "revision: 0.1.0+00000000", 1)
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, stderr := c.run("status")
	if code != exitOK {
		t.Fatalf("a stale contract must not break the command: %d\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "older than this wp build") || !strings.Contains(stderr, "wp init --force") {
		t.Errorf("status must warn about the stale contract:\n%s", stderr)
	}
	if c.json("status", "--json")["contract_outdated"] != true {
		t.Error("status --json must report the drift")
	}
	if _, _, stderr := c.run("next"); !strings.Contains(stderr, "wp init --force") {
		t.Errorf("wp next must warn too:\n%s", stderr)
	}
	if c.json("next", "--json")["contract_outdated"] != true {
		t.Error("next --json must report the drift")
	}

	// init without --force keeps the file and names both hashes; --force refreshes it.
	held := c.ok("init")
	if !strings.Contains(held, "outdated (0.1.0+00000000") || !strings.Contains(held, agentsRevision()) {
		t.Errorf("init must state what it refused to overwrite:\n%s", held)
	}
	if again, _ := os.ReadFile(path); !strings.Contains(string(again), "0.1.0+00000000") {
		t.Error("wp init without --force changed the contract")
	}
	c.ok("init", "--force")
	refreshed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(refreshed), "revision: "+agentsRevision()) {
		t.Error("wp init --force did not rewrite the contract")
	}
	if c.json("status", "--json")["contract_outdated"] != false {
		t.Error("the drift must be gone after the refresh")
	}

	// A contract written by a different build of the same rules is current, not stale: the version
	// is provenance, the hash is the fact. init must not offer to overwrite what it would write
	// byte-for-byte the same apart from that line.
	sibling := strings.Replace(body, "revision: "+agentsRevision(), "revision: 0.0.9+"+agentsTemplateHash(), 1)
	if err := os.WriteFile(path, []byte(sibling), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if c.json("status", "--json")["contract_outdated"] != false {
		t.Error("a matching template hash from another version must not be reported as stale")
	}
	state := c.json("init", "--json")
	if !strings.HasPrefix(state["agents"].(string), "up to date (0.0.9+") || state["already"] != true {
		t.Errorf("init must call the file current and report no work: %v / %v", state["agents"], state["already"])
	}
	if _, _, stderr := c.run("init"); strings.Contains(stderr, "outdated") ||
		strings.Contains(stderr, "wp init --force") {
		t.Errorf("init nagged about a current contract:\n%s", stderr)
	}
	if !strings.Contains(c.ok("init"), "Already initialized") {
		t.Error("an up to date contract from another build must still count as initialized")
	}

	// The two-key frontmatter an earlier build wrote is still understood: same template hash means
	// no complaint, a different one means a warning.
	legacy := "---\nwp: 0.2.0\ntemplate: sha256:" + agentsTemplateHash() + "\n---\n\n" + agentsMarkdown
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if c.json("status", "--json")["contract_outdated"] != false {
		t.Error("a legacy contract with the current template hash must not be reported")
	}
	// The version the old format kept on its own key must survive into the message: a reader needs
	// to know which build wrote the file, not only that it was not this one.
	if state := c.json("init", "--json")["agents"].(string); !strings.Contains(state, "up to date (0.2.0+") {
		t.Errorf("init lost the version of a legacy contract: %v", state)
	}
	staleLegacy := strings.Replace(legacy, "wp: 0.2.0", "wp: 0.1.0", 1)
	if err := os.WriteFile(path, []byte(strings.Replace(staleLegacy, agentsTemplateHash(), "00000000", 1)), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if c.json("status", "--json")["contract_outdated"] != true {
		t.Error("a legacy contract with an older template hash must be reported")
	}
	warned := func() string { _, _, stderr := c.run("status"); return stderr }()
	if !strings.Contains(warned, "0.1.0+00000000") || !strings.Contains(warned, agentsRevision()) {
		t.Errorf("the warning must name both revisions, versions included:\n%s", warned)
	}
	wantState := "outdated (0.1.0+00000000, this build is " + agentsRevision()
	// The header of that run must not claim work that did not happen.
	if _, out, _ := c.run("init"); !strings.Contains(out, "already initialized .waypoint in") {
		t.Errorf("a refused overwrite must not be announced as initialized:\n%s", out)
	}
	if state := c.json("init", "--json")["agents"].(string); !strings.HasPrefix(state, wantState) {
		t.Errorf("init state = %v, want the full legacy revision", state)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(renderAgentsMarkdown(), "revision: "+agentsRevision(), "revision: 0.1.0+00000000", 1)), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// A contract the tool did not write is left alone and never reported as stale.
	if err := os.WriteFile(path, []byte("# our own rules\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if doc := c.json("status", "--json"); doc["contract_outdated"] != false {
		t.Errorf("a hand written contract is not wp's business: %v", doc["contract_outdated"])
	}
	if _, _, stderr := c.run("status"); strings.Contains(stderr, "wp init --force") {
		t.Errorf("wp warned about a file it did not generate:\n%s", stderr)
	}
	if state := c.json("init", "--json"); state["agents"] != "present, not wp generated, left alone" {
		t.Errorf("init state = %v", state["agents"])
	}
}

func TestScenarioInspectFallsBackToTheSnapshot(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "write the helper", "test -f helper.txt")
	sandbox := strings.TrimSpace(c.ok("start", node))
	if err := os.WriteFile(filepath.Join(sandbox, "helper.txt"), []byte("helper\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(sandbox, "vendor"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for i := range 12 {
		path := filepath.Join(sandbox, "vendor", fmt.Sprintf("dep%d.txt", i))
		if err := os.WriteFile(path, []byte(strings.Repeat("generated\n", 20)), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if doc := c.json("verify", "--json", node); doc["status"] != "VERIFIED" {
		t.Fatalf("the node did not verify: %v", doc["status"])
	}

	live := c.json("inspect", "--json", node)["node"].(map[string]any)
	if live["diff_source"] != "worktree" {
		t.Errorf("diff_source = %v, want worktree while the sandbox exists", live["diff_source"])
	}
	if live["diff_summary"].(map[string]any)["files"] != float64(13) {
		t.Errorf("files = %v, want the helper plus 12 vendored ones", live["diff_summary"])
	}

	// A merge deletes the sandbox, but the snapshot of the node is durable content in git.
	c.ok("merge", "--json")
	if _, err := os.Stat(sandbox); !os.IsNotExist(err) {
		t.Fatalf("the merge kept the sandbox: %v", err)
	}
	doc := c.json("inspect", "--json", node)
	view := doc["node"].(map[string]any)
	if view["diff_source"] != "snapshot" {
		t.Fatalf("diff_source = %v, want the snapshot fallback", view["diff_source"])
	}
	if view["worktree"] != "" {
		t.Error("the removed sandbox must not be reported as present")
	}
	if shown := c.json("inspect", "--json", node, "--diff")["node"].(map[string]any); shown["diff"] == "" ||
		!strings.Contains(shown["diff"].(string), "helper.txt") {
		t.Error("--diff must carry the snapshot patch")
	}
	if view["diff"] != "" {
		t.Error("the snapshot view must withhold the patch until --diff asks for it")
	}
	if view["diff_summary"].(map[string]any)["files"] != float64(13) {
		t.Errorf("snapshot counts = %v, want the same 13 files", view["diff_summary"])
	}
	if !strings.Contains(c.ok("inspect", node), "from the snapshot") {
		t.Error("the human output must say where the diff came from")
	}

	// --stat and --exclude work on the snapshot too: that is how a finished node gets audited.
	quiet := c.json("inspect", "--json", node, "--diff", "--exclude", "vendor")["node"].(map[string]any)
	summary := quiet["diff_summary"].(map[string]any)
	if summary["files"] != float64(1) || summary["additions"] != float64(1) {
		t.Errorf("filtered snapshot = %v, want only helper.txt with one line", summary)
	}
	if strings.Contains(quiet["diff"].(string), "vendor/dep1.txt") {
		t.Error("--exclude must also filter the snapshot patch")
	}
	statOnly := c.json("inspect", "--json", node, "--stat")["node"].(map[string]any)
	if statOnly["diff"] != "" || len(statOnly["diff_numstat"].([]any)) != 13 {
		t.Errorf("--stat on a snapshot must still count every file: %v", statOnly["diff_summary"])
	}
	if filtered := c.json("inspect", "--json", node, "--stat", "--exclude", "vendor/**"); len(
		filtered["node"].(map[string]any)["diff_numstat"].([]any)) != 1 {
		t.Errorf("--exclude with a ** glob must narrow the numstat: %v", filtered["node"].(map[string]any)["diff_numstat"])
	}
}

func TestScenarioStatusOmitsUnsetFields(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	addNode(t, c, "parse the header", "test -f shared.txt")

	entry := firstUnfinished(t, c)
	if entry["status"] != "READY" {
		t.Fatalf("precondition: %v", entry)
	}
	for _, key := range []string{"alias", "sandbox", "started_at", "elapsed"} {
		if _, present := entry[key]; present {
			t.Errorf("unfinished[] carries %q with nothing in it: %v", key, entry)
		}
	}
	for _, key := range []string{"id", "short", "handle", "status", "reason", "needs_human"} {
		if _, present := entry[key]; !present {
			t.Errorf("unfinished[] must always carry %q: %v", key, entry)
		}
	}

	// A running node does carry the fields a pending one has no value for.
	c.ok("start", entry["id"].(string))
	held := firstUnfinished(t, c)
	if held["sandbox"] == "" || held["started_at"] == "" || held["elapsed"] == "" {
		t.Errorf("a RUNNING node must report the sandbox and its clock: %v", held)
	}
}

// firstUnfinished reads the first element of status.unfinished as a decoded object.
func firstUnfinished(t *testing.T, c *harness) map[string]any {
	t.Helper()
	list, _ := c.json("status", "--json")["unfinished"].([]any)
	if len(list) == 0 {
		t.Fatal("status.unfinished is empty")
	}
	return list[0].(map[string]any)
}

// The identity of a contract has exactly one reader: every message wp prints about it - the init
// state line, the status and next warnings - is formatted from contractMeta, so a revision cannot
// lose a part of itself between the parser and the user.
func TestContractMetaIsTheOnlyReaderOfTheIdentity(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		version   string
		hash      string
		revision  string
		generated bool
	}{
		{
			name:      "current form",
			body:      "---\nrevision: 0.2.0+d2183770\n---\n\n" + agentsMarker + "\n",
			version:   "0.2.0",
			hash:      "d2183770",
			revision:  "0.2.0+d2183770",
			generated: true,
		},
		{
			// The bug this table exists for: the two-key format kept the version on a line of its
			// own, and reading only the hash threw the provenance away.
			name:      "two-key form",
			body:      "---\nwp: 0.1.0\ntemplate: sha256:deadbeef\n---\n\n" + agentsMarker + "\n",
			version:   "0.1.0",
			hash:      "deadbeef",
			revision:  "0.1.0+deadbeef",
			generated: true,
		},
		{
			name:      "prefixed hash",
			body:      "---\nrevision: 1.2.3+sha256:abcdef01\n---\n\n" + agentsMarker + "\n",
			version:   "1.2.3",
			hash:      "abcdef01",
			revision:  "1.2.3+abcdef01",
			generated: true,
		},
		{
			name:      "hash without a version",
			body:      "---\nrevision: +0011223\n---\n\n" + agentsMarker + "\n",
			hash:      "0011223",
			revision:  "+0011223",
			generated: true,
		},
		{
			name:      "generated, no identity",
			body:      "# " + agentsMarker + "\nread it before acting\n",
			revision:  "no revision",
			generated: true,
		},
		{
			// The parser reports what the header says even for a file wp did not write; only the
			// display refuses to claim an identity for it.
			name:     "written by hand",
			body:     "---\nrevision: 9.9.9+ffffffff\n---\n\nour own rules\n",
			version:  "9.9.9",
			hash:     "ffffffff",
			revision: "no revision",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := parseContractMeta([]byte(tc.body))
			if m.Generated != tc.generated {
				t.Errorf("Generated = %v, want %v", m.Generated, tc.generated)
			}
			if m.Version != tc.version {
				t.Errorf("Version = %q, want %q", m.Version, tc.version)
			}
			if m.Hash != tc.hash {
				t.Errorf("Hash = %q, want %q", m.Hash, tc.hash)
			}
			if got := m.revision(); got != tc.revision {
				t.Errorf("revision() = %q, want %q", got, tc.revision)
			}
			if tc.hash == agentsTemplateHash() && !m.current() {
				t.Error("a file holding the current template hash must read as current")
			}
		})
	}

	// A contract that is not there reads as nothing, and that is not an error: it is the state of
	// a repository right after a clone.
	if m, err := readContractMeta(filepath.Join(t.TempDir(), "absent.md")); err != nil || m.Present || m.Generated {
		t.Errorf("a missing contract = %+v, %v", m, err)
	}

	// What the tool writes is what the tool reads.
	m := parseContractMeta([]byte(renderAgentsMarkdown()))
	if !m.current() || m.revision() != agentsRevision() {
		t.Errorf("a freshly rendered contract reads as %+v, want %s", m, agentsRevision())
	}
	if !strings.HasPrefix(renderAgentsMarkdown(), "---\nrevision: "+agentsRevision()+"\n---\n") {
		t.Error("the rendered file must start with the revision line")
	}
}
