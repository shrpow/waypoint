package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The contract is one screen because the rest of the reference moved here. That only holds if the
// material actually exists: a command an agent may type has to appear either in the contract or in a
// docs topic, and the topics the contract points at must be the topics that answer.

func TestScenarioDocsListsTopics(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	index := c.ok("docs")
	for _, name := range docsTopicNames() {
		if !strings.Contains(index, name) {
			t.Errorf("wp docs must list the topic %q:\n%s", name, index)
		}
	}
	if !strings.Contains(index, "wp docs <topic>") {
		t.Errorf("the index must say how to use it:\n%s", index)
	}

	// Each topic answers with prose of its own, and the four the contract names are present.
	for _, name := range []string{"json", "config", "merge", "streams"} {
		body := c.ok("docs", name)
		if len(strings.TrimSpace(body)) < 200 {
			t.Errorf("wp docs %s is thinner than the reference it replaces:\n%s", name, body)
		}
	}

	doc := c.json("docs", "json", "--json")
	if doc["topic"] != "json" || doc["lines"].(float64) < 10 {
		t.Errorf("wp docs --json = %v", doc)
	}
	if body, _ := doc["body"].(string); !strings.Contains(body, "nodeView") {
		t.Error("the json topic must describe nodeView, the shape every document shares")
	}

	// An unknown topic is refused with the list, not with an empty page.
	code, _, stderr := c.run("docs", "nonsense")
	if code == exitOK || !strings.Contains(stderr, "json") || !strings.Contains(stderr, "merge") {
		t.Errorf("an unknown topic must list the real ones: %d\n%s", code, stderr)
	}
	// Reading the reference is a read: no journal, no record, nothing created.
	journal := filepath.Join(c.dir, ".waypoint", "streams", "main.jsonl")
	c.ok("docs", "contract")
	c.json("docs", "--json")
	if _, err := os.Stat(journal); err == nil {
		t.Errorf("wp docs created the journal %s, which a read must never do", journal)
	}
}

// TestEveryCommandIsDocumented is the guard that keeps the contract short without making the tool
// unexplainable: a verb is either in the contract an agent reads, in a docs topic, or it is marked
// experimental and says so in its own help.
func TestEveryCommandIsDocumented(t *testing.T) {
	c := newGoProject(t)
	c.ok("init")

	reference := c.ok("docs")
	for _, topic := range docsTopics {
		reference += "\n" + topic.body
	}
	contract := agentsMarkdown

	for name, cmd := range commands {
		if name == "help" {
			continue
		}
		inContract := strings.Contains(contract, "wp "+name) || strings.Contains(contract, "`"+name+"`")
		inDocs := strings.Contains(reference, "wp "+name)
		if inContract && inDocs {
			continue
		}
		if cmd.experimental {
			// An experimental verb is documented where a human looks: --help, not the contract.
			out := runIn(t.TempDir(), nil, binary(t), "help", name).exec(t)
			if !strings.Contains(out.stdout, "Experimental") {
				t.Errorf("wp %s is experimental and must say so in its help:\n%s", name, out.stdout)
			}
			continue
		}
		if !inDocs {
			t.Errorf("wp %s is in neither the agent contract nor 'wp docs': %s", name, cmd.summary)
		}
	}

	// The duty of "every parsed option is documented, and nothing undocumented is offered" belongs to
	// TestEveryFlagIsDocumented, which compares each command's row against the registry in both
	// directions. The containment check that used to sit here could not see a flag missing from its
	// own row as long as the word appeared in a sentence, and it forbade the reference from ever
	// naming a retired spelling - so it is gone rather than kept in two places.
}
