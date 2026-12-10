package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The patch is the resource wp inspect has to protect: one vendored file is 400+ lines of an
// agent's context window for a fact that costs three numbers per file. So the counted form is the
// default and the text of the diff costs an explicit --diff - in the human output and in --json,
// where a caller that never asked for a patch must never pay for one.

// inspectProject leaves a node with one small change and one fat vendored file, verified.
func inspectProject(t *testing.T) (*harness, string, string) {
	t.Helper()
	c := newGoProject(t)
	c.ok("init")
	node := addNode(t, c, "trim the vendored copy", "test -f vendor/heavy.txt && test -f notes.md")
	sandbox := strings.TrimSpace(c.ok("start", node))

	write := func(rel string, lines int) {
		t.Helper()
		var b strings.Builder
		for i := range lines {
			fmt.Fprintf(&b, "vendor line %d of %s\n", i, rel)
		}
		path := filepath.Join(sandbox, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("notes.md", 2)
	write("vendor/heavy.txt", 400)

	if doc := c.json("verify", "--json", node); doc["status"] != "VERIFIED" {
		t.Fatalf("the node did not verify: %v", doc["status"])
	}
	return c, node, sandbox
}

// rowsOf reads the diff_files array back out of a JSON view.
func rowsOf(t *testing.T, view map[string]any) []map[string]any {
	t.Helper()
	raw, ok := view["diff_files"].([]any)
	if !ok {
		t.Fatalf("diff_files = %T, want an array", view["diff_files"])
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		rows = append(rows, item.(map[string]any))
	}
	return rows
}

func TestScenarioInspectDefaultsToStat(t *testing.T) {
	c, node, _ := inspectProject(t)

	text := c.ok("inspect", node)
	for _, want := range []string{
		"change size:", "diff vs base",
		"notes.md  +2 -0", "vendor/heavy.txt  +400 -0",
		"2 file(s), +402 -0, 402 line(s) touched",
		"use --diff",
		// The parts an agent reads most survive the flip.
		"trim the vendored copy", "invariant test -f vendor/heavy.txt",
		"no recorded failure", "history:", "NODE_STARTED", "CHECK_PASSED", "next:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wp inspect is missing %q:\n%s", want, text)
		}
	}
	for _, absent := range []string{"+vendor line 0", "@@", "--- /dev/null"} {
		if strings.Contains(text, absent) {
			t.Errorf("the default output leaked the patch (%q):\n%s", absent, text)
		}
	}

	view := c.json("inspect", "--json", node)["node"].(map[string]any)
	if view["diff"] != "" {
		t.Error("--json without --diff must not carry the patch")
	}
	if view["diff_source"] != "worktree" {
		t.Errorf("diff_source = %v, want the live sandbox", view["diff_source"])
	}
	if view["diff_bytes"] == float64(0) {
		t.Error("the size of the full patch must be reported even when it is withheld")
	}
	if view["diff_truncated"] != false {
		t.Errorf("diff_truncated = %v, the withheld patch is not a partial one", view["diff_truncated"])
	}
	// The human line and the machine number must agree about what the patch would cost.
	if !strings.Contains(text, "full patch: "+formatPatchBytes(int(view["diff_bytes"].(float64)))+",") {
		t.Errorf("the size line must name the byte count --json reports:\n%s", text)
	}

	// Every key that existed before the flip is still there, and diff_files is the stat as data.
	for _, key := range []string{
		"diff_stat", "diff_numstat", "diff_summary", "diff_source", "diff_bytes",
		"files", "history", "log", "config", "excluded", "unblocked",
	} {
		if _, present := view[key]; !present {
			t.Errorf("inspect --json lost the key %q", key)
		}
	}
	rows := rowsOf(t, view)
	if len(rows) != 2 {
		t.Fatalf("diff_files = %v, want one row per changed path", rows)
	}
	byPath := map[string]map[string]any{}
	for _, row := range rows {
		byPath[row["path"].(string)] = row
	}
	for path, added := range map[string]float64{"notes.md": 2, "vendor/heavy.txt": 400} {
		row, ok := byPath[path]
		if !ok {
			t.Errorf("diff_files has no row for %s: %v", path, rows)
			continue
		}
		if row["added"] != added || row["deleted"] != float64(0) || row["binary"] != false {
			t.Errorf("%s = %v, want +%d -0, not binary", path, row, int(added))
		}
		if _, ok := row["binary"]; !ok {
			t.Errorf("%s row must say whether it is binary: %v", path, row)
		}
	}
	if len(view["history"].([]any)) != 4 {
		t.Errorf("history = %v, want the four records the node produced", view["history"])
	}
	if view["diff_stat"].(string) == "" || !strings.Contains(view["diff_stat"].(string), "vendor/heavy.txt") {
		t.Error("diff_stat must still report the git summary")
	}

	// --stat names the default now: numbers, and no patch.
	stat := c.json("inspect", "--json", node, "--stat")["node"].(map[string]any)
	if stat["diff"] != "" || len(stat["diff_files"].([]any)) != 2 || stat["diff_bytes"] == float64(0) {
		t.Errorf("--stat must stay the counted view: %v", stat["diff_bytes"])
	}
	if !strings.Contains(c.ok("inspect", node, "--stat"), "change size:") {
		t.Error("wp inspect --stat must still show the counted change")
	}
}

func TestScenarioInspectDiffFlag(t *testing.T) {
	c, node, _ := inspectProject(t)

	text := c.ok("inspect", node, "--diff")
	for _, want := range []string{
		"diff vs base:", "diff --git a/vendor/heavy.txt b/vendor/heavy.txt",
		"+vendor line 0", "--- /dev/null", "+++ b/notes.md",
		"change size:", "2 file(s), +402 -0",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wp inspect --diff is missing %q:\n%s", want, text)
		}
	}
	// The history, the log and the invariant stay printed in this mode too.
	for _, want := range []string{
		"invariant test -f vendor/heavy.txt", "no recorded failure",
		"history:", "NODE_COMMITTED", "CHECK_PASSED", "next:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("wp inspect --diff dropped %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "use --diff") {
		t.Error("the patch is on screen, so the offer to show it must not be")
	}

	view := c.json("inspect", "--json", node, "--diff")["node"].(map[string]any)
	if view["diff"] == "" || !strings.Contains(view["diff"].(string), "+vendor line 399") {
		t.Error("--diff must hand the whole patch over")
	}
	if view["diff_bytes"] != float64(len(view["diff"].(string))) || view["diff_bytes"] == float64(0) {
		t.Errorf("diff_bytes = %v, want the size of the patch that was returned", view["diff_bytes"])
	}
	if view["diff_truncated"] != false {
		t.Error("the patch is returned whole, never a part of it")
	}
	if len(view["diff_files"].([]any)) != 2 {
		t.Errorf("--diff must still carry the stat rows: %v", view["diff_files"])
	}
	if view["diff_stat"] == "" || !strings.Contains(view["diff_stat"].(string), "vendor/heavy.txt") {
		t.Error("--diff must still report the git stat block")
	}

	// --exclude narrows the patch, the rows and the price in the same call.
	filtered := c.json("inspect", "--json", node, "--diff", "--exclude", "vendor")["node"].(map[string]any)
	if strings.Contains(filtered["diff"].(string), "vendor/heavy.txt") {
		t.Error("--exclude must keep the path out of the patch")
	}
	if !strings.Contains(filtered["diff"].(string), "notes.md") {
		t.Error("--exclude must not drop the change the caller kept")
	}
	if len(rowsOf(t, filtered)) != 1 ||
		filtered["diff_bytes"].(float64) >= view["diff_bytes"].(float64) {
		t.Errorf("filtered view = %v rows, %v bytes: the stat and the size must follow --exclude",
			filtered["diff_files"], filtered["diff_bytes"])
	}

	// Both modes read the snapshot once the sandbox is gone, and say so.
	c.ok("merge", "--json")
	after := c.ok("inspect", node)
	if !strings.Contains(after, "from the snapshot") || !strings.Contains(after, "use --diff") {
		t.Errorf("the counted view must name its source:\n%s", after)
	}
	if strings.Contains(after, "+vendor line 0") {
		t.Error("the snapshot default must not leak the patch either")
	}
	patched := c.json("inspect", "--json", node, "--diff")["node"].(map[string]any)
	if patched["diff_source"] != "snapshot" ||
		!strings.Contains(patched["diff"].(string), "vendor line 0") {
		t.Errorf("--diff after a merge = %v / %v bytes, want the snapshot patch",
			patched["diff_source"], patched["diff_bytes"])
	}
	if !strings.Contains(c.ok("inspect", node, "--diff"), "from the snapshot") ||
		!strings.Contains(c.ok("inspect", node, "--diff"), "vendor line 399") {
		t.Error("--diff must show the snapshot patch and name its source")
	}
}
