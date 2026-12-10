package main

import (
	"fmt"
	"sort"
	"strings"
	"waypoint/internal/graph"
)

// A node that wp next does not offer is not idle: something is holding it. Before this list existed
// the reader had to reconstruct the reason from three reports - a status row, the running section and
// the graph - and that reconstruction is exactly what an agent gets wrong. The causes are a closed
// set, checked against the code by a test the same way the journal kind registry is: a new reason for
// blocking a node has to be named here or the test fails.

type blockCode string

const (
	// blockDepsOpen: a parent is not proved, so the base this node would be built on does not exist.
	blockDepsOpen blockCode = "deps_open"
	// blockParentDrift: a parent is VERIFIED but stands on snapshots that moved. Separate on purpose:
	// saying "a parent is not verified" about a green parent is an almost-true sentence that sends the
	// reader to the wrong command.
	blockParentDrift blockCode = "parent_drift"
	// blockReviewGate: the node proved itself and waits for a human answer.
	blockReviewGate blockCode = "review_gate"
	// blockAttemptsSpent: the healing budget is gone, so nothing can be attempted until a person
	// hands it back.
	blockAttemptsSpent blockCode = "attempts_spent"
	// blockFamilyElection: two verified hypotheses of one step still compete.
	blockFamilyElection blockCode = "family_election"
	// blockStreamMerged: the stream is closed, so nothing in it is work at all.
	blockStreamMerged blockCode = "stream_merged"
)

// blockCodes is the registry in report order: the reason a reader is most likely to act on first.
func blockCodes() []blockCode {
	return []blockCode{
		blockStreamMerged, blockReviewGate, blockAttemptsSpent, blockFamilyElection,
		blockDepsOpen, blockParentDrift,
	}
}

func blockCodesList() []string {
	codes := blockCodes()
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		out = append(out, string(c))
	}
	return out
}

// blockDetail explains one reason in the words a report prints, and the command is the next
// keystroke. A reason without a runnable command is a dead end, and a dead end in a report is what
// sends a reader to 'wp docs' in the middle of a task.
func blockDetail(code blockCode, h string) (string, string) {
	switch code {
	case blockStreamMerged:
		return "the stream is merged", ""
	case blockReviewGate:
		return "waiting for a human approval", "wp approve " + h
	case blockFamilyElection:
		return "another verified hypothesis of this step is still competing", "wp pick <winner>"
	case blockDepsOpen:
		// The command is filled in by the caller, which knows which parent is open: the answer is
		// never "wait", it is the next keystroke on the parent.
		return "a parent is not verified yet", "wp next"
	case blockParentDrift:
		return "a parent stands on snapshots that moved", "wp replay <parent>"
	case blockAttemptsSpent:
		return "the healing budget is spent", "wp edit " + h + " --reset-attempts"
	}
	return "unexplained", ""
}

// blockedSet is the reasons that hold one node, in registry order.
func blockedSet(s *streamState, n *graph.Node, parents []*graph.Node, parentsOpen []string, families map[string]bool) []blockCode {
	var codes []blockCode
	add := func(c blockCode) {
		if !hasCode(codes, c) {
			codes = append(codes, c)
		}
	}
	if s.graph.Merged() {
		add(blockStreamMerged)
		return codes
	}
	if s.graph.Status(n) == graph.StatusReview {
		add(blockReviewGate)
	}
	if families[n.ID.String()] {
		add(blockFamilyElection)
	}
	if len(parentsOpen) > 0 {
		add(blockDepsOpen)
	}
	if s.graph.Status(n) == graph.StatusBlocked {
		add(blockAttemptsSpent)
	}
	// A drifted green parent is not an open parent: the node under it cannot be built on settled
	// ground either, but the work to do is above it and the sentence must say which of the two it is.
	for _, p := range parents {
		if s.graph.Status(p) == graph.StatusVerified && s.graph.NeedsRebase(p) {
			add(blockParentDrift)
		}
	}
	return codes
}

// blockedNodes answers "why is nothing here workable" for the whole graph. A node that is workable is
// absent, and a node that is running is absent too: its owner is named by wp next --json running[],
// and a claim somebody holds is a different fact from a claim nobody can take.
func blockedNodes(s *streamState) []map[string]any {
	if s == nil || s.graph == nil || s.graph.Len() == 0 {
		return nil
	}
	// A family with two proved hypotheses blocks every variant in it, not only the ones that won:
	// none of them may proceed until 'wp pick' closes the question.
	families := map[string]bool{}
	for _, root := range unresolvedFamilies(s) {
		for _, v := range s.graph.Variants(root) {
			families[v.ID.String()] = true
		}
	}
	type row struct {
		n     *graph.Node
		codes []blockCode
		open  []string
		pend  []*graph.Node
		all   []*graph.Node
	}
	var rows []row
	for _, n := range s.graph.Nodes() {
		if graph.Workable(s.graph.Status(n)) || s.graph.Status(n) == graph.StatusRunning {
			continue
		}
		var open []string
		var pend []*graph.Node
		all := s.graph.Parents(n)
		for _, p := range all {
			if s.graph.Status(p) != graph.StatusVerified {
				open = append(open, handle(p))
				pend = append(pend, p)
			}
		}
		codes := blockedSet(s, n, all, open, families)
		if len(codes) == 0 {
			continue
		}
		rows = append(rows, row{n: n, codes: codes, open: open, pend: pend, all: all})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].n.ID.String() < rows[j].n.ID.String()
	})

	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		codes := make([]string, 0, len(r.codes))
		var words []string
		command := ""
		for _, code := range r.codes {
			codes = append(codes, string(code))
			detail, cmd := blockDetail(code, handle(r.n))
			if code == blockParentDrift {
				// Replace the placeholder with the parent that actually drifted, in the order the
				// graph lists them: a reader must be able to type what the report printed.
				for _, p := range r.all {
					if s.graph.Status(p) == graph.StatusVerified && s.graph.NeedsRebase(p) {
						cmd = "wp replay " + handle(p)
						break
					}
				}
			}
			if code == blockDepsOpen && len(r.open) > 0 {
				detail = fmt.Sprintf("%s (%s)", detail, strings.Join(r.open, ", "))
				// Name the work that actually unblocks it, in the order the graph offers it: the
				// first open parent that can be started now, else the parent itself as the reader
				// will find it through wp next.
				for _, p := range r.pend {
					status := s.graph.Status(p)
					if status == graph.StatusVerified && s.graph.NeedsRebase(p) &&
						strings.HasPrefix(cmd, "wp replay <parent>") {
						// The placeholder exists so the registry can prove every reason carries a
						// command; here it becomes the real one.
						cmd = "wp replay " + handle(p)
					}
					if graph.Workable(status) {
						cmd = "wp start " + handle(p)
						break
					}
					if status == graph.StatusRunning {
						// The parent is claimed by a worker that has not come back. The release is a
						// command, not a wait state, and wp already says so everywhere else.
						cmd = "wp replay " + handle(p)
					}
				}
			}
			words = append(words, detail)
			if command == "" {
				command = cmd
			}
		}
		out = append(out, map[string]any{
			"handle":  handle(r.n),
			"status":  string(s.graph.Status(r.n)),
			"codes":   codes,
			"reason":  strings.Join(words, "; "),
			"command": command,
		})
	}
	return out
}

// codeList reads the codes of a reported node in either shape they are built in.
func codeList(value any) []string {
	switch codes := value.(type) {
	case []string:
		return codes
	case []any:
		out := make([]string, 0, len(codes))
		for _, code := range codes {
			out = append(out, fmt.Sprint(code))
		}
		return out
	}
	return nil
}

// blockedReport splits the list into what a reader can act on per node and what is one fact about
// the plan. In a linear stream every unstarted node waits on its parent: nineteen rows saying
// "a parent is not verified yet" are one sentence about the shape of the graph, and a report that
// repeats a fact once per node teaches the reader to skip it. The per-node rows stay for the reasons
// that are each different - a gate, a spent budget, an unelected family - and the full list stays in
// --json, where a machine can use all of it.
func blockedReport(s *streamState) (individual []map[string]any, waiting []string) {
	for _, row := range blockedNodes(s) {
		codes := codeList(row["codes"])
		if len(codes) == 1 && codes[0] == string(blockDepsOpen) {
			if handle, _ := row["handle"].(string); handle != "" {
				waiting = append(waiting, handle)
			}
			continue
		}
		individual = append(individual, row)
	}
	return individual, waiting
}

func hasCode(codes []blockCode, want blockCode) bool {
	for _, c := range codes {
		if c == want {
			return true
		}
	}
	return false
}
