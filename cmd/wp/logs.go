package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"waypoint/internal/graph"
	"waypoint/internal/ledger"
)

// cmdLogs prints what the last invariant run said.
//
// The failure output is the thing an agent acts on, and reading it meant either scrolling 'wp inspect'
// past the intent, the invariant, the diffstat and the history to reach it, or piping
// 'wp inspect --json' through jq. Both cost the context they describe. This is the one question —
// "what did the check say" — answered on its own.
func cmdLogs(a *app, in *invocation) error {
	if len(in.args) != 1 {
		return errf(CodeBadArgs, "wp logs needs exactly one node id").
			withHint("wp logs <id> [--tail <lines>]")
	}
	s, err := a.openActiveStream()
	if err != nil {
		return err
	}
	if _, err := a.repo(); err != nil {
		return err
	}
	id, err := s.resolveID(in.args[0])
	if err != nil {
		return err
	}
	node, ok := s.graph.Get(id)
	if !ok {
		return errf(CodeUnknownNode, "no node %s in stream %q", in.args[0], s.feature)
	}
	tail, terr := parseTail(in.String("tail"))
	if terr != nil {
		return terr
	}

	records, rerr := s.ledger.ReplayAll()
	if rerr != nil {
		if ledger.IsCorrupt(rerr) {
			return errf(CodeJournal, "%v", rerr).
				withHint("'wp fsck' audits the journal; repair it by hand, never through wp")
		}
		return errf(CodeIO, "%v", rerr)
	}

	// The newest run of the node is the answer, whether it was a check that recorded a failure, a
	// 'wp verify --dry-run' that changed nothing, or a passing run that printed something on the way.
	var last *lastRun
	for _, rec := range records {
		if rec.Node != id {
			continue
		}
		switch d := rec.Data.(type) {
		case *ledger.CheckFailed:
			last = &lastRun{rec.Seq, rec.TS, string(rec.Kind), d.Cmd, d.ExitCode, d.DurationMS, d.Log, d.TimedOut}
		case *ledger.CheckRan:
			outcome := 0
			if !d.Passed {
				outcome = d.ExitCode
			}
			last = &lastRun{rec.Seq, rec.TS, string(rec.Kind), d.Cmd, outcome, d.DurationMS, d.Log, d.TimedOut}
		case *ledger.CheckPassed:
			// A passing run records no output; saying so beats showing an older failure as if it
			// were current.
			last = &lastRun{rec.Seq, rec.TS, string(rec.Kind), d.Cmd, 0, d.DurationMS, "", false}
		}
	}

	if last == nil {
		if a.json {
			return a.emit("logs", map[string]any{
				"stream": s.feature, "node": nodeView(s, node), "run": nil,
				"next_command": "wp verify --dry-run " + handle(node),
			})
		}
		fmt.Fprintf(a.stdout, "no invariant has run on %s yet\n", handle(node))
		fmt.Fprintf(a.stdout, "next: wp verify --dry-run %s, or wp verify %s to record the run\n",
			handle(node), handle(node))
		return nil
	}

	lines := splitLogLines(last.log)
	shown := lines
	truncated := false
	if tail > 0 && len(lines) > tail {
		shown = lines[len(lines)-tail:]
		truncated = true
	}

	if a.json {
		doc := map[string]any{
			"stream": s.feature, "node": nodeView(s, node),
			"run": map[string]any{
				"seq": last.seq, "type": last.kind, "ts": timestamp(last.ts), "cmd": last.cmd,
				"exit_code": last.code, "duration_ms": last.millis, "timed_out": last.timed,
				"lines": len(lines), "shown": len(shown), "log": strings.Join(shown, "\n"),
			},
			"next_command": logsNext(node),
		}
		if truncated {
			doc["run"].(map[string]any)["clipped"] = len(lines) - len(shown)
		}
		return a.emit("logs", doc)
	}

	// The attempt row reads in words: which try, when, what ran, what it cost. A leading '#' would
	// turn the log into markdown headings, and padding is lost the moment the text moves.
	head := fmt.Sprintf("attempt %d %s: %s - %s", last.seq, clockStamp(last.ts), last.cmd, outcomeWord(last))
	fmt.Fprintf(a.stdout, "%s\n", head)
	if len(lines) == 0 {
		fmt.Fprint(a.stdout, "the invariant printed nothing\n")
	} else {
		if truncated {
			fmt.Fprintf(a.stderr, "showing the last %d of %d lines (--tail %d)\n",
				len(shown), len(lines), tail)
		}
		fmt.Fprint(a.stdout, strings.Join(shown, "\n")+"\n")
	}
	fmt.Fprintf(a.stdout, "next: %s\n", logsNext(node))
	return nil
}

// lastRun is the newest invariant record of one node, in whichever shape the journal kept it.
type lastRun struct {
	seq    int64
	ts     time.Time
	kind   string
	cmd    string
	code   int
	millis int64
	log    string
	timed  bool
}

// outcomeWord states how the run ended, in the words the rest of the output uses.
func outcomeWord(last *lastRun) string {
	switch {
	case last.timed:
		return fmt.Sprintf("killed after %s", millis(last.millis))
	case last.kind == string(ledger.KindCheckPassed):
		return "passed in " + millis(last.millis)
	case last.kind == string(ledger.KindCheckRan):
		if last.code == 0 {
			return "check passed in " + millis(last.millis)
		}
		return fmt.Sprintf("check failed, exit %d, in %s", last.code, millis(last.millis))
	default:
		return fmt.Sprintf("exit %d in %s", last.code, millis(last.millis))
	}
}

func clockStamp(when time.Time) string {
	if when.IsZero() {
		return "unknown time"
	}
	return when.Local().Format("2006-01-02 15:04:05")
}

func splitLogLines(log string) []string {
	trimmed := strings.TrimRight(log, "\n")
	if strings.TrimSpace(trimmed) == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func logsNext(node *graph.Node) string {
	if node.Log != "" {
		return "wp inspect " + handle(node)
	}
	return "wp verify " + handle(node)
}

// parseTail reads --tail: a count of lines, where 0 or absent means everything the journal kept.
func parseTail(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	count, err := strconv.Atoi(trimmed)
	if err != nil || count < 0 {
		return 0, errf(CodeBadArgs, "--tail takes a number of lines, got %q", raw).
			withHint("wp logs <id> --tail 40")
	}
	return count, nil
}
