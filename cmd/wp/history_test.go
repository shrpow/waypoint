package main

import (
	"regexp"
	"strings"
	"testing"
)

// The journal is the durable artefact of wp, and until now reading it meant tailing a JSONL file
// through python. These tests pin the two things a timeline has to keep: the sequence numbers the
// journal itself uses, and the frame of the stream around a single node's story.

func TestScenarioHistoryListsEvents(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	parent := addNode(t, c, "fix the parser", "test -f auth/parse.go")
	child := addNode(t, c, "cover the expiry", "test -f auth/parse.go", parent)
	ps := strings.TrimSpace(c.ok("start", parent))
	writeFile(t, ps+"/auth/parse.go", "package auth\n")
	c.ok("verify", parent)
	c.ok("start", child)
	c.ok("verify", child)

	out := c.ok("history")
	if !strings.Contains(out, "STREAM_CREATED") || !strings.Contains(out, "NODE_STARTED") {
		t.Fatalf("the timeline must show the stream's own frames:\n%s", out)
	}
	for _, want := range []string{"NODE_ADDED", "NODE_COMMITTED", "CHECK_PASSED"} {
		if !strings.Contains(out, want) {
			t.Errorf("the timeline is missing %s", want)
		}
	}
	if !strings.Contains(out, "journal .waypoint/streams/main.jsonl") {
		t.Errorf("the document must name the file it read:\n%s", out)
	}
	// Sequence numbers are the journal's own, so a repair request can quote them.
	if !strings.Contains(out, "seq 1 ") {
		t.Errorf("the first record must be numbered seq 1:\n%s", firstLines(out, 4))
	}

	// The timeline is written to be pasted: a leading '#' turns every record into a markdown heading,
	// and padded columns lose their alignment the moment the text moves. Neither may appear.
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			t.Errorf("a history row starts with a heading marker:\n%q", line)
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			t.Errorf("a history row is indented:\n%q", line)
		}
		if !strings.HasPrefix(line, "seq ") && !strings.HasPrefix(line, "stream ") &&
			!strings.HasPrefix(line, "journal ") && !strings.HasPrefix(line, "no records") &&
			!strings.HasPrefix(line, "next:") && !strings.HasPrefix(line, "filtered") {
			t.Errorf("a history row does not start with its sequence number:\n%q", line)
		}
	}
	// A row reads: seq, time, type, handle, detail.
	if !regexp.MustCompile(`seq [0-9]+ [0-9]{2}:[0-9]{2}:[0-9]{2} [A-Z_]+ \S+ `).MatchString(out) {
		t.Errorf("the row grammar changed:\n%s", firstLines(out, 6))
	}

	doc := c.json("history", "--json")
	events, _ := doc["events"].([]any)
	if len(events) == 0 {
		t.Fatalf("no events in the document: %v", keysOf(doc))
	}
	for _, field := range []string{"seq", "ts", "type", "detail"} {
		if events[0].(map[string]any)[field] == nil {
			t.Errorf("events[0] is missing %q: %v", field, events[0])
		}
	}
	if doc["stream"] != "main" || doc["records"] != doc["shown"] {
		t.Errorf("unfiltered history = %v/%v, want the whole journal", doc["records"], doc["shown"])
	}
	if got := doc["next_command"]; got != "wp status" {
		t.Errorf("next_command = %v, want the stream question answered", got)
	}

	// A history read is a read: the journal does not grow and no file appears.
	before := c.journalLineCount("main")
	c.ok("history")
	c.json("history", "--json")
	if after := c.journalLineCount("main"); after != before {
		t.Errorf("wp history wrote %d records, want none", after-before)
	}

	// --since cuts the timeline, and refuses nonsense instead of showing everything.
	recent := c.json("history", "--since", "1h", "--json")
	if recent["shown"].(float64) == 0 {
		t.Errorf("--since 1h hid every record of a stream made seconds ago: %v", recent["shown"])
	}
	// A window that ends before the first record shows nothing; a wide one shows everything. The
	// direction matters: --since is a duration BACK from now, and a timestamp is the lower bound.
	if wide := c.json("history", "--since", "100000h", "--json"); wide["shown"] != wide["records"] {
		t.Errorf("--since 100000h shows %v of %v, want the whole journal", wide["shown"], wide["records"])
	}
	if gone := c.json("history", "--since", "2099-01-01T00:00:00Z", "--json"); gone["shown"].(float64) != 0 {
		t.Errorf("a window starting in the future still shows %v records, want none", gone["shown"])
	}
	if code, _, stderr := c.run("history", "--since", "yesterday"); code == exitOK ||
		!strings.Contains(stderr, "--since") {
		t.Errorf("an unreadable --since must be refused: %d\n%s", code, stderr)
	}
}

func TestScenarioHistoryForOneNode(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")
	first := addNode(t, c, "fix the parser", "test -f auth/parse.go")
	second := addNode(t, c, "cover the expiry", "test -f auth/cover.go", first)
	s1 := strings.TrimSpace(c.ok("start", first))
	writeFile(t, s1+"/auth/parse.go", "package auth\n")
	c.ok("verify", first)
	// The second node fails once, then heals: the timeline is what makes that legible.
	s2 := strings.TrimSpace(c.ok("start", second))
	// First the failure, then the fix: the timeline has to show both, in order.
	if code, _, _ := c.run("verify", second); code == exitOK {
		t.Fatal("precondition: the node must fail before it heals")
	}
	writeFile(t, s2+"/auth/cover.go", "package auth\n")
	c.ok("verify", second)

	taken := handleOf(t, c, second)
	doc := c.json("history", second, "--json")
	events, _ := doc["events"].([]any)
	if len(events) == 0 {
		t.Fatalf("no events for the node: %v", keysOf(doc))
	}
	for _, item := range events {
		row := item.(map[string]any)
		if row["node"] != "" && row["handle"] != taken {
			t.Errorf("the filtered timeline carries another node: %v", row)
		}
	}
	kinds := map[string]bool{}
	for _, item := range events {
		kinds[item.(map[string]any)["type"].(string)] = true
	}
	if !kinds["CHECK_FAILED"] || !kinds["CHECK_PASSED"] {
		t.Errorf("the healed node's timeline = %v, want both the failure and the pass", kinds)
	}
	if got := doc["next_command"]; got != "wp inspect "+taken {
		t.Errorf("next_command = %v, want the inspect step for this node", got)
	}
	text := c.ok("history", second)
	if !strings.Contains(text, "node ") || !strings.Contains(text, "CHECK_FAILED") {
		t.Errorf("the header and the failure must be in the text output:\n%s", text)
	}
	// The stream's own records still frame a node view, so the base commit is never missing.
	if !strings.Contains(text, "STREAM_CREATED") {
		t.Errorf("a node timeline must keep the stream frame:\n%s", text)
	}
	// An unknown node is refused, not answered with an empty story.
	if code, _, stderr := c.run("history", "zzzzzzzz"); code == exitOK {
		t.Errorf("an unknown node must be refused: %d\n%s", code, stderr)
	}
}
