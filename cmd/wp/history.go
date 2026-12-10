package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"uuid"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

// cmdHistory reads the journal back to a human.
//
// 'wp inspect' answers "what happened to this node"; the stream-level questions — "when did the
// budget run out", "which node did the parent edit invalidate", "what did the merge actually apply"
// — were answerable only by tailing a JSONL file through python. The journal is the durable artefact
// of this tool, so reading it should be one of the tool's commands.
func cmdHistory(a *app, in *invocation) error {
	if len(in.args) > 1 {
		return errf(CodeBadArgs, "wp history takes at most one node id").
			withHint("wp history | wp history <id> [--since <when>]")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	// The repository is only asked for, not used: the answer lives in the journal, but a command
	// that reads history outside a repository would print numbers detached from any worktree.
	if _, err := a.repo(); err != nil {
		return err
	}

	var only uuid.UUID
	nodeFilter := ""
	if len(in.args) == 1 {
		id, rerr := s.resolveID(in.args[0])
		if rerr != nil {
			return rerr
		}
		only, nodeFilter = id, handle(mustNodeView(s, id))
	}
	since, serr := parseSince(in.String("since"))
	if serr != nil {
		return serr
	}

	records, rerr := s.ledger.ReplayAll()
	if rerr != nil {
		if ledger.IsCorrupt(rerr) {
			return errf(CodeJournal, "%v", rerr).
				withHint("the journal is append-only: 'wp fsck' audits it, repair by hand, never through wp")
		}
		return errf(CodeIO, "%v", rerr)
	}

	rows := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		if only != uuid.Nil() && rec.Node != only && rec.Node != uuid.Nil() {
			continue // stream-wide records (STREAM_CREATED, GRAPH_MERGED) still frame a node view
		}
		if !since.IsZero() && rec.TS.Before(since) {
			continue
		}
		rows = append(rows, historyRow(s, rec))
	}

	if a.json {
		return a.emit("history", map[string]any{
			"stream": s.feature, "stream_source": a.streamSource, "journal": a.rel(s.path),
			"node": nodeFilter, "records": len(records), "shown": len(rows),
			"events": rows, "summary": s.graph.Summary(),
			"next_command": historyNext(s, nodeFilter),
		})
	}
	if len(rows) == 0 {
		fmt.Fprintf(a.stdout, "no records in stream %s%s\n", s.feature,
			orEmpty(where(nodeFilter, " for "+nodeFilter), ""))
		fmt.Fprint(a.stdout, "next: wp status\n")
		return nil
	}
	fmt.Fprintf(a.stdout, "%s - %d record(s) shown of %d\n",
		historyTitle(s, nodeFilter), len(rows), len(records))
	printHistoryTable(a.stdout, rows)
	fmt.Fprintf(a.stdout, "\njournal %s\n", a.rel(s.path))
	fmt.Fprintf(a.stdout, "next: %s\n", historyNext(s, nodeFilter))
	return nil
}

// mustNodeView resolves a node for the header line, tolerating a node that the journal names but the
// graph no longer holds (a removed node keeps its records).
func mustNodeView(s *streamState, id uuid.UUID) *graph.Node {
	if n, ok := s.graph.Get(id); ok {
		return n
	}
	return &graph.Node{ID: id}
}

// historyRow is one journal record in the shape both outputs read from: the sequence number, the
// moment, the kind, who it is about, and the detail line eventDetail renders for it.
func historyRow(s *streamState, rec ledger.Event) map[string]any {
	node, target := "", ""
	if rec.Node != uuid.Nil() {
		node = graph.Short(rec.Node)
		if n, ok := s.graph.Get(rec.Node); ok {
			target = handle(n)
		} else {
			target = node
		}
	}
	return map[string]any{
		"seq": rec.Seq, "ts": timestamp(rec.TS), "type": string(rec.Kind),
		"node": node, "handle": target, "detail": eventDetail(rec),
	}
}

// eventDetail renders the facts of one journal record as the detail line both reports quote. It is
// the one journal grammar: 'wp history' and 'wp inspect' show the same words for the same record,
// so a line found in one report can be searched for in the other, and a new record kind is
// translated in exactly one place instead of drifting apart into dialects.
func eventDetail(rec ledger.Event) string {
	switch d := rec.Data.(type) {
	case *ledger.StreamCreated:
		return "base " + shortCommit(d.BaseCommit)
	case *ledger.NodeAdded:
		return d.Intent + " | " + d.Invariant
	case *ledger.NodeEdited:
		return optionalChange(d.Intent, d.Invariant)
	case *ledger.NodeStale:
		return d.Note
	case *ledger.NodeForked:
		family := ""
		if d.Family != nil {
			family = " family " + graph.Short(*d.Family)
		}
		from := ""
		if d.From != nil {
			from = " from " + graph.Short(*d.From)
		}
		return strings.TrimSpace(family + from)
	case *ledger.WorkSaved:
		return d.Ref + " at " + shortCommit(d.Commit)
	case *ledger.NodeStarted:
		return d.Worktree + " from " + shortCommit(d.BaseCommit)
	case *ledger.NodeCommitted:
		if d.Amended {
			return shortCommit(d.Commit) + " (amended)"
		}
		return shortCommit(d.Commit)
	case *ledger.CheckPassed:
		return fmt.Sprintf("%s in %s", d.Cmd, millis(d.DurationMS))
	case *ledger.CheckFailed:
		outcome := "exit " + strconv.Itoa(d.ExitCode)
		if d.TimedOut {
			outcome = "killed after the deadline"
		}
		return fmt.Sprintf("attempt %d, %s, %s: %s",
			d.Attempt, millis(d.DurationMS), outcome, firstLineOf(d.Log))
	case *ledger.CheckRan:
		return fmt.Sprintf("%s %s in %s (no snapshot)", d.Cmd, passWord(d.Passed), millis(d.DurationMS))
	case *ledger.NodeApproved:
		return shortCommit(d.Commit)
	case *ledger.NodeReplayed:
		if d.Conflict {
			return "conflict: " + firstLineOf(d.Log)
		}
		return shortCommit(d.Commit) + " onto " + shortCommit(d.BaseCommit)
	case *ledger.AttemptsReset:
		return fmt.Sprintf("%d spent, %s", d.From, orEmpty(d.Reason, "budget handed back"))
	case *ledger.WorktreeRemoved:
		return d.Worktree
	case *ledger.NodeAborted:
		detail := orEmpty(d.Reason, "the running attempt was abandoned")
		if d.Discarded {
			detail += " (sandbox discarded)"
		}
		if d.Commit != "" {
			detail += ", snapshot " + shortCommit(d.Commit)
		}
		return detail
	case *ledger.NodeRemoved:
		detail := orEmpty(d.Reason, "removed")
		if len(d.Descendants) > 0 {
			detail += fmt.Sprintf(" (+%d cascaded)", len(d.Descendants))
		}
		return detail
	case *ledger.GraphMerged:
		detail := fmt.Sprintf("%s tree %s nodes %d%s", d.Branch, shortCommit(d.Tree),
			len(d.Nodes), mergedSizeText(d))
		if d.Partial {
			detail += " (partial)"
		}
		return detail
	}
	return ""
}

// mergedSizeText states what the assembly applied, the numbers this release records.
func mergedSizeText(d *ledger.GraphMerged) string {
	if d.Files == 0 && d.Additions == 0 && d.Deletions == 0 {
		return ""
	}
	return fmt.Sprintf(" files %d +%d -%d", d.Files, d.Additions, d.Deletions)
}

func passWord(passed bool) string {
	if passed {
		return "passed"
	}
	return "FAILED"
}

// printHistoryTable renders the timeline one record per line: a sequence number a repair can be
// quoted by, the time, the kind, who it is about, then the detail.
func printHistoryTable(w io.Writer, rows []map[string]any) {
	// Nothing is padded into columns, because the alignment only exists on a monospace display and
	// is noise everywhere else. Nothing is clipped: a timeline row has to be readable on its own,
	// and the row a reader stops on is usually the one with the long detail. The leading "#" is gone
	// for the same reason the status canvas gave up its indent - a journal is pasted into issues and
	// commit messages, where markdown reads it as a heading per record.
	for _, row := range rows {
		seq, _ := row["seq"].(int64)
		target := stringOf(row["handle"])
		if target == "" {
			target = "-"
		}
		fmt.Fprintf(w, "seq %d %s %s %s %s\n", seq, clockOf(row["ts"]), stringOf(row["type"]),
			target, strings.TrimRight(stringOf(row["detail"]), " \t"))
	}
}

// clockOf keeps the time of day of a timestamp: the date is the same for every record of a stream,
// and a reader of a timeline wants the minute and the second.
func clockOf(value any) string {
	text := stringOf(value)
	if len(text) >= 19 {
		return text[11:19]
	}
	return text
}

func stringOf(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

func where(text, formatted string) string {
	if text == "" {
		return ""
	}
	return formatted
}

func historyTitle(s *streamState, node string) string {
	title := fmt.Sprintf("stream %s", s.feature)
	if node != "" {
		title += " node " + node
	}
	if summary := s.graph.Summary(); summary != "" {
		title += " - " + summary
	}
	return title
}

func historyNext(s *streamState, node string) string {
	if node != "" {
		return "wp inspect " + node
	}
	if s.graph.Merged() {
		return "wp stream list"
	}
	return "wp status"
}

// parseSince takes either a duration ("90m", "24h" - how far back) or an RFC3339 timestamp, which is
// what 'wp history' prints and can therefore be fed straight back.
func parseSince(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, nil
	}
	if spent, err := time.ParseDuration(trimmed); err == nil {
		if spent > 0 {
			return time.Now().Add(-spent), nil
		}
		return time.Time{}, errf(CodeBadArgs, "--since takes a positive duration or a timestamp").
			withHint("wp history --since 2h, or --since 2026-12-08T18:00:00Z")
	}
	if when, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return when, nil
	}
	return time.Time{}, errf(CodeBadArgs, "cannot read --since %q", raw).
		withHint("a duration (45m, 24h) or an RFC3339 timestamp, e.g. 2026-12-08T18:00:00Z")
}
