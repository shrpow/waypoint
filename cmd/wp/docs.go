package main

import (
	"fmt"
	"sort"
	"strings"
)

// The reference the agent contract no longer carries.
//
// .waypoint/AGENTS.md is loaded into every agent's context, so it holds the loop, the rules and the
// prohibitions - and nothing else. Everything a careful reader wants (document shapes, every flag and
// its default, the stream rules, the merge guards) lives here, typed on demand: reference text that
// costs context only when someone asks for it.

type docsTopic struct {
	name    string
	summary string
	body    string
}

// docsTopics is ordered as a reading order: what the loop does, what it prints, what may be typed,
// how state is chosen and prepared, how a stream ends.
var docsTopics = []docsTopic{
	{name: "contract", summary: "the loop, the gates and what an agent may not do", body: docsContract},
	{name: "json", summary: "the document each command prints with --json", body: docsJSON},
	{name: "text", summary: "the grammar of the human reports: one flat row per node", body: docsText},
	{name: "flags", summary: "every option, its default, and which ones are experimental", body: docsFlags},
	{name: "streams", summary: "how the active stream is chosen, selected, moved and removed", body: docsStreams},
	{name: "config", summary: ".waypoint/config.json: sandbox preparation and the env file", body: docsConfig},
	{name: "merge", summary: "the assembly, its guards and what it refuses", body: docsMerge},
	{name: "blocked", summary: "why a node is not offered as work, and what releases it", body: docsBlocked},
	{name: "journal", summary: "the record types a stream file holds and what each means", body: docsJournal},
	{name: "limits", summary: "the numbers wp enforces, and the flag that moves each one", body: docsLimits},
}

func docsTopicByName(name string) (docsTopic, bool) {
	wanted := strings.ToLower(strings.TrimSpace(name))
	for _, t := range docsTopics {
		if t.name == wanted {
			return t, true
		}
	}
	return docsTopic{}, false
}

func docsTopicNames() []string {
	out := make([]string, 0, len(docsTopics))
	for _, t := range docsTopics {
		out = append(out, t.name)
	}
	sort.Strings(out)
	return out
}

// cmdDocs prints the reference for one topic, or the index of topics.
func cmdDocs(a *app, in *invocation) error {
	if len(in.args) > 1 {
		return errf(CodeBadArgs, "wp docs takes one topic").
			withHint("wp docs, or wp docs <topic>: %s", strings.Join(docsTopicNames(), ", "))
	}
	if len(in.args) == 0 {
		if a.json {
			topics := make([]map[string]any, 0, len(docsTopics))
			for _, t := range docsTopics {
				topics = append(topics, map[string]any{"topic": t.name, "summary": t.summary})
			}
			return a.emit("docs", map[string]any{"topics": topics, "next_command": "wp docs json"})
		}
		fmt.Fprint(a.stdout, "wp docs <topic>\n")
		for _, t := range docsTopics {
			fmt.Fprintf(a.stdout, "wp docs %s - %s\n", t.name, t.summary)
		}
		fmt.Fprint(a.stdout, "next: wp docs <topic>\n")
		return nil
	}

	topic, ok := docsTopicByName(in.args[0])
	if !ok {
		return errf(CodeBadArgs, "no docs topic %q", in.args[0]).
			withHint("topics: %s", strings.Join(docsTopicNames(), ", "))
	}
	lines := len(strings.Split(strings.TrimRight(topic.body, "\n"), "\n"))
	if a.json {
		return a.emit("docs", map[string]any{
			"topic": topic.name, "summary": topic.summary, "body": topic.body,
			"lines": lines, "next_command": "wp docs",
		})
	}
	fmt.Fprint(a.stdout, topic.body)
	if !strings.HasSuffix(topic.body, "\n") {
		fmt.Fprint(a.stdout, "\n")
	}
	return nil
}

const docsContract = `The contract is .waypoint/AGENTS.md, deliberately one screen: the loop, the decomposition and
testing rules, the prohibitions, the exit codes. Everything else is in these topics.

THE LOOP
  wp next --json          workable nodes: READY (start), HEALING (fix, re-verify), STALE (replay),
                          plus .needs_rebase (proved, but the parents moved) and .running (a claim
                          somebody else holds). A node in .running is not yours to pick up.
  wp start <id>           prints the sandbox directory and nothing else on stdout, from the repository
                          root. The setup hook of .waypoint/config.json runs here, once per sandbox.
  (write the change and its tests inside the sandbox, never in the root)
  wp verify <id> --dry-run           run the invariant, record CHECK_RAN, change nothing: no snapshot, no status
                          move, no attempt spent. The one mutating-looking command allowed inside a
                          sandbox, because that is where the work is.
  wp verify <id>          snapshot the sandbox and run the invariant: VERIFIED, REVIEW (a gate),
                          HEALING (exit 2, an attempt spent) or BLOCKED.
  wp verify <id> --recheck   re-snapshot a node that was already accepted - REVIEW after the reviewer
                          asked for one line, VERIFIED after the parents moved - without spending an
                          attempt and without pretending the requirement changed.
  wp replay <id>          carry the node's own commits onto its parents as they are now, then re-run
                          the invariant. STALE, RUNNING, HEALING - and VERIFIED or REVIEW when a parent
                          snapshot drifted. 'wp replay --all' does the whole drift set, parents first.
  wp approve <id>         the only thing that closes a REVIEW gate, and the only writer of NODE_APPROVED.
  wp merge --dry-run      assemble and report; writes nothing.
  wp merge                stage the assembled change; never commits. A human commits.
  wp graph                the dependency tree, joins drawn once; wp status prints the same nodes as
                          one flat row each, and wp inspect, wp logs and --json carry the details.
  wp version              which wp this is: version, contract revision, surface, commit, built, go.

GATES
  --review stops a passing node at REVIEW and its children wait, so put it on leaf or integration
  nodes only. wp edit <id> --no-review takes the gate off without invalidating descendants.
  A node whose snapshot stands on a base that moved cannot be verified: 'wp verify' refuses and names
  'wp replay <handle>', because running the invariant in the old sandbox proves the old ground.
  A node that changed files outside --touches goes to HEALING with the paths named and nothing
  snapshotted; three of those and the node is BLOCKED, which is a human's decision.
  Mask grammar: '**' crosses a directory separator and '*' does not, so 'auth/**' owns everything
  under auth/ while 'auth/*' owns only the files written directly in it. The pattern is git's own
  glob pathspec, unchanged: a mask that had to be guessed at would be a bound nobody can predict.

PROHIBITIONS
  No git commit / merge / rebase / tag anywhere. No mutating wp command from inside a sandbox or on a
  wp/* branch. No hand-editing .waypoint/streams/*.jsonl. No whole-repo suite as an intermediate
  invariant - that belongs in one final integration node.

EXIT CODES
  0 success | 1 user error, conflict, refused write, or a check that found problems | 2 the invariant
  failed (read the JSON document on stdout; it is a report, not a crash) | 3 internal failure.
`

const docsJSON = `Every command accepts --json and answers with one object on stdout. A failure prints one object on
stderr: {"ok":false,"error":{"code","message","hint","note"}}.

ENVELOPE
  ok, command, stream, wp_version. Node fields come from nodeView, everywhere the same.

nodeView
  id (full uuid), short (8 hex tail), alias, handle (alias else short), status (effective, READY
  included), stored_status, workable, intent, invariant, review, parents (handles), parent_ids,
  children (handles), child_ids, layer, attempts, attempts_left, max_attempts, commit, base_commit,
  branch, worktree, sandbox, log, timed_out, created, checked, started_at, elapsed; plus applied (only
  when true), empty_delta (only when the measured snapshot changed no files), touches (only when
  declared), needs_rebase and drifted_from (only when drifted). unfinished[] elements carry the same
  classification in "class": workable, waiting or human.

wp status --json
  stream, stream_source (flag | claim | branch | sandbox), stream_note, branch, journal, exists,
  archived, merged, partial, base_commit, node_count, nodes[], summary, counts, records, workable[],
  needs_rebase[], unfinished[], needs_human[], blocked[{handle,status,codes,reason,command}],
  applied{state,branch,nodes,count,tree,stat},
  open_streams[], contract, contract_outdated, next_command.
  applied.state is computed from the repository - none | staged | committed | superseded - and says
  where the landed work is now, not that a merge once happened.
wp next --json
  the same, plus count, nodes[] (workable objects with action and command), workable_handles[],
  running[] (sandbox, started_at, elapsed, the release command) and needs_rebase[] (each naming
  "wp replay <handle>"). .workable is an array of objects, like every other node list.
wp verify --json   node, passed, status, attempts, attempts_left, snapshot, amended,
  check{cmd,class,exit_code,duration_ms,timed_out,log}, unblocked[]. With --dry-run the document adds
  dry_run and the sequence number of the CHECK_RAN record in "record"; no snapshot, attempt or status
  moves, which is what the mode is for.
wp diff --json     kind, state, branch, tree, head, paths[], changes[], summary{files,additions,
  deletions,binary}, diverged.

wp diff --applied  where the work this stream landed has diverged from the branch. It is bounded to
the paths GRAPH_MERGED recorded, so unrelated commits are not reported as drift; wp status only
computes the state, this is where the file list lives.
wp inspect --json  node{...nodeView, diff_bytes, diff_source (worktree | snapshot), history[],
  diff_files[], diff (only with --diff)}.
wp merge --json    dry_run, staged, partial, confirm_needed, nodes[], tree, changes[], summary, size{},
  guard{}, would_remove[], would_drop[], excluded[], drifted[], unfinished[].
wp fsck --json     streams[{feature,journal,archived,records,findings[],fixable[]}], findings,
  orphans{worktrees,branches,locks}, fixed, next_command.
wp history --json  events[{seq,ts,type,node,handle,detail}], records, shown.
wp logs --json     run{seq,type,ts,cmd,exit_code,duration_ms,timed_out,lines,shown,log,clipped}.
`

const docsFlags = `Globals, accepted by every command: --stream|-s <feature>, --json, --help|-h.

  add      --invariant (required), --after (repeatable), --as, --touches (repeatable), --review,
           --intent-file <path|->
  edit     --invariant, --review | --no-review, --touches (repeatable), --no-touches,
           --reset-attempts
  rm       --dry-run, --force, --discard-work
  link     --after (repeatable), --drop (repeatable)
  pick     <winner>: elects the fork that answers the step; no options
  start    --no-setup
  verify   --timeout (600s), --recheck, --dry-run (prove without snapshotting; allowed in a sandbox)
  replay   --clean, --all, --timeout
  merge    --dry-run, --partial, --yes, --stat, --exclude (repeatable), --max-files, --max-lines,
           --continue, --abort
  fork     --invariant; the whole command is experimental
  inspect  --stat, --diff, --exclude
  diff     --applied (required), --stat

Options that a previous release offered and this one refuses are named by the error they produce,
never by a usage line: the parser still recognises the old spelling so it can say what replaced it,
and the reference lists only what can be typed today.
  history  --since <duration|RFC3339>
  logs     --tail <lines>
  status   (no options: one flat row per node, the intent uncut)
  fsck     --fix
  init     --force, --setup "<cmd>", --env-file <path>
  stream   new | claim <feature> | list | archive <feature> | drop <feature>; --release, --force,
           --all, --branch, --yes, --dry-run, --discard-work, --reason <text>, --setup <cmd>,
           --env-file <path>
  docs     [topic]

Experimental means: it works and 'wp help' says so, but it is absent from the agent contract, so no
agent plan depends on a shape this release has not agreed to keep. Every bound is a flag with a
default, and 0 turns one off.
`

const docsStreams = `ONE RULE, in this order:
  1. --stream <feature> / -s   for this one command; it writes nothing.
  2. the stream that claims this branch   stated by the stream's own journal: STREAM_CREATED
                               carries the branch it was planned on, STREAM_BOUND moves the claim,
                               STREAM_UNBOUND gives it back. Newest claim wins, and a second stream
                               claiming the same branch is named in the report rather than guessed
                               at. There is no selection file: the claim is a record, so a clone, a
                               second worktree and a deleted directory cannot disagree with it.
  3. the branch name           '/' becomes '-', so feat/auth is the stream feat-auth.
Every command reports which one answered: "stream_source" (flag | claim | branch | sandbox) in
--json, and a note in the header of the text output. Inside a node sandbox the branch names its own
stream (wp/<feature>/<handle> is <feature>), so reads there describe the graph the sandbox was cut
from.

There is no .waypoint/active, and nothing reads one that an older wp left behind. A selection kept
outside the journal was a second answer to "which stream is this": a clone lost it, a second worktree
disagreed with it, and deleting one file changed what a whole branch meant with no record that the
decision happened. The migration that used to move such a file into the journal is gone with it: two
releases on, no journal has produced one, and an audit that reports state it cannot find invents
findings about nothing.

  wp stream new <feature>     create the journal, claim the branch here, print the base commit
  wp stream claim <feature>   move this branch's claim to that stream by writing STREAM_BOUND there;
                              a name with no journal is refused rather than invented as an empty stream
  wp stream claim --release   give the claim back: the branch decides by name again
  wp stream list              every stream, active and archived, with node counts and its branch
  wp stream archive <feature>  put a stream away without merging it: the last records (STREAM_UNBOUND,
                               STREAM_ARCHIVED) go into its journal, the journal moves to archive/, the
                               branch claim is released, and every node is insured to a
                               wp/survive ref before its sandbox and branch are taken. It needs --yes,
                               because shelving a plan that never landed is a decision, not a cleanup.
  wp stream archive --dry-run  the same counts (nodes, open, applied, what would be destroyed), writing
                               nothing
  wp stream drop <feature>     remove a stream with no nodes; --force deletes nodes and says how many.
                              An archived journal needs --force too: it is history, not junk.

One session, exactly as the rule reads:

  $ wp init
  → ok
  $ wp stream new plan-two
  → ok
  $ wp add "parse the header" --invariant "go test ./auth -run TestParse" --as parse
  → ok
  $ wp status
  → ok
  $ wp merge
  → refuse invalid_state

The merge refuses because the plan is unfinished: that refusal is the promise, and --partial is the
sentence that says what landing half of it would mean.

Every removal and every archive is insured first: the work of a node is committed to
refs/wp/survive/<stream>/<handle> and recorded as WORK_SAVED before its sandbox or branch is taken,
and a failure to write that insurance refuses the operation instead of skipping it. 'wp fsck' audits
the refs against the journals that own them.

A merge archives streams/<feature>.jsonl into archive/<feature>.jsonl and keeps archives tracked,
which is why .gitignore ignores .waypoint/* and then opens .waypoint/AGENTS.md and .waypoint/archive/
back up. Live journals, sandboxes and config.local stay local.
`

const docsConfig = `.waypoint/config.json prepares a sandbox. It is tracked, so a clone and a subagent get the same
environment. Every field is optional; no file, or no field, means no preparation and no change.

  {
    "setup":         "ln -s /repo/node_modules node_modules && uv sync --offline",
    "env_file":      ".env",
    "setup_timeout": "120s"
  }

setup
  One shell line, run with sh -c INSIDE the sandbox after wp start creates it. Once per sandbox: a
  reused sandbox is not prepared again, because its environment is either still there or the agent
  changed it on purpose. wp start --no-setup skips it. Default timeout 120s; the whole process group
  is killed when it passes. A failing hook is a warning, not a lost node: the sandbox, the branch and
  the RUNNING claim stay, the output tail is printed, and the run is recorded.
  Chaining is the point (symlink deps, copy an env file, "test -d .venv || uv sync"), which is why this
  is a shell line and not an argv list.

env_file
  Every VAR=value pair is exported into the invariant process and into the setup hook, on top of the
  real environment; a variable already set in the environment wins. A missing file is a warning, never
  a failure. This replaces "sh -c 'set -a; . ../.env; pytest'" inside an invariant: a relative path in
  an invariant resolves in the sandbox, which is not where the developer's env file lives.

wp init --setup "<cmd>" --env-file <path>  writes the file and reports what changed; wp stream new takes
the same options for one stream.
`

const docsMerge = `wp merge assembles the verified nodes onto the branch: each node's snapshot is applied in
topological order and the result is STAGED. It never commits - the commit, its message and its shape
belong to the developer.

  wp merge --dry-run     the same computation, writing nothing: nodes, files, +added/-deleted, tree,
                         what would be removed, what would be dropped, which nodes drifted
  wp merge --stat        the change set as rows instead of a patch
  wp merge               apply and stage
  wp merge --partial     land what is VERIFIED while the rest stays open: the stream is not closed,
                         the journal is not archived, and the nodes that applied are reported
  wp merge --yes         stage over files the graph does not produce, and report what was dropped
  --exclude <glob>       narrows the report and the measurement, never the assembled tree

A graph that is not finished is refused, and the example below is executed by the test suite, so the
words and the binary are the same age:

  $ wp init
  → ok
  $ wp add "one proved step" --invariant "test -f done.txt" --as one
  → ok
  $ wp add "a step nobody took" --invariant "test -f later.txt" --as two
  → ok
  $ wp start one
  → ok
  $ wp merge
  → refuse invalid_state
  $ wp merge --partial
  → refuse invalid_state

Both refusals are the same fact seen from two commands: nothing is VERIFIED, so there is nothing to
land halfway either. 'wp merge --partial' is for a graph where some work is proved and some is not.

What it refuses, and why:
  merge_conflict   two nodes changed the same lines. Working tree, index, sandboxes and journal are
                   left exactly as they were. Fix the graph, not the conflict: 'wp replay --all'
                   moves the nodes whose parents moved, or 'wp edit' re-describes the atom.
  merge_too_large  the change passes --max-files or --max-lines. Look at it with --dry-run --stat,
                   drop generated paths with --exclude, or pass --yes.
  merge_would_drop staged files no node produces. Commit them to keep them, or pass --yes: wp names
                   the loss instead of causing it.
  invalid_state    a file the merge must write has uncommitted edits in the working tree.
  invalid_state    a node is not VERIFIED. The whole graph is the unit of a merge; 'wp merge
                   --partial' lands what is proven now and leaves the stream open, and a node that
                   sits on the wrong edge gets 'wp link'.

A conflicted assembly leaves three things behind: the conflicted index, the ref
refs/wp/merge/<feature>, and the MERGE_STARTED record that is the plan itself. 'wp merge --continue'
reads that plan, so deleting .waypoint/merge does not strand the work; 'wp merge --abort' restores the
index the record names and writes MERGE_ABORTED, closing the session in history rather than only in
the working copy. A session ref whose journal holds no unfinished session is litter, and 'wp fsck
--fix' removes it - the same duty it performs for orphan worktrees, branches and lock files.

After a merge the stream is archived, its sandboxes and wp/* branches are removed, and GRAPH_MERGED
records the tree, the nodes and the size of what landed. A partial assembly (--partial) keeps the
stream open and records which nodes applied, so 'wp rm' can say when a node's content is already in
the branch. It confirms nothing on its own: a dropped file and a change above the guard still need
--yes, each on a line the operator reads.
`

// docsBlocked is the closed list of reasons a node is not offered as work. The codes are checked
// against the implementation by a test, because a report naming a reason the code cannot produce is
// the same class of lie as a help page advertising a flag that does not exist.
const docsBlocked = `A node that 'wp next' does not offer is held by something, and the holding is
named. The reasons are a closed list, each with the command that releases it:

  deps_open        a parent is not VERIFIED yet            wp start <parent>
  parent_drift     a parent is green but its base moved    wp replay <parent>
  review_gate      a human answer is outstanding           wp approve <handle>
  attempts_spent   the healing budget is gone              wp edit <handle> --reset-attempts
  family_election  two verified hypotheses of one step     wp pick <winner>
  stream_merged    the stream is closed                    nothing to work on

A handle nobody planned is refused with the vocabulary of the graph, not with a stack trace:

  $ wp init
  → ok
  $ wp approve nothing-here
  → refuse unknown_node
  $ wp link nothing-here --after neither
  → refuse unknown_node

'wp verify' refuses a node whose snapshot stands on a base that moved and whose sandbox does not
already carry the parents' current state: the hint is 'wp replay <handle>'. A node mid-replay - the
operator is resolving a conflict in a sandbox that contains the new base - is not refused, because
the guard asks git about the ground rather than reading a status field.

The human report does not print one row per node. Nodes held only by unproved parents collapse into a
single line - "blocked: N node(s) waiting on parents, earliest: <handle>" - because in a linear plan
that is one fact about the graph, and a section that repeats itself gets skipped. Reasons needing a
different action per node keep their own row: an open gate, a spent budget, an unelected family. The
full per-node list, with every code and command, stays in --json.

A node whose own work is STALE is not blocked at all: 'wp next' offers it, with 'wp replay' as its
command. This list answers one question - why is this node not offered - and nothing else. A node
that is merely RUNNING is not blocked either: somebody holds it, and it is in "running[]".
`

const docsJournal = `Append-only JSONL, one object per line:
{"v":1,"seq":N,"ts":RFC3339,"wp":VERSION,"type":TYPE,"node":UUID,"data":{...}}. seq is strictly
monotonic per file, and nothing is ever rewritten - so an audit trail survives a mistake. "wp" names
the build that appended the record; journals written before it carry no key, which reads as unknown
author, never as damage. The schema version stayed at 1 for this addition: an optional key is not a
format change, and a version bump would make older builds refuse journals they read correctly.

  STREAM_CREATED   the base commit and the branch the stream was planned against
  STREAM_BOUND     this stream works on that branch now: the claim moved here by 'wp stream claim'
  STREAM_UNBOUND   this stream gave the branch back; the fallback answers for the working copy
  STREAM_ARCHIVED  the last word: why this plan was put away unmerged, and how much of it was open
  NODE_ADDED       intent, invariant, parents, review, alias, touches
  NODE_FORKED      a sibling hypothesis with the same parents, in the family of its root
  NODE_EDITED      intent / invariant / review changed: a re-described atom, never a budget reset
  NODE_STALE       the patch must be replayed (cause + note: edited, ancestor edited)
  NODE_STARTED     the sandbox path and the base commit it was built from
  NODE_COMMITTED   the snapshot on wp/<stream>/<handle>, amended while healing
  NODE_ABORTED     a RUNNING claim released: the node is back in the graph, and the sandbox either
                   went with it or is kept for the next attempt
  NODE_REMOVED     the node left the graph, with the descendants that were relinked around it
  NODE_RELINKED    the dependencies of a node rewired in place: wp link, without losing its work
  WORK_SAVED       work committed to a wp/survive ref before it was destroyed: the insurance
  MERGE_STARTED    the assembly session opened: the steps, the nodes, the base, the index before it
  MERGE_ABORTED    the session was taken back: the index restored, nothing landed
  NODE_DISCARDED   a fork retired by wp pick: the winner, the ref that holds its work
  ATTEMPTS_RESET   the healing budget handed back ('wp edit --reset-attempts' is the only writer)
  CHECK_PASSED     the invariant that passed, with its duration: this is what makes a node VERIFIED
  CHECK_RAN        a 'wp verify --dry-run' run: proved and recorded, deliberately without consequence
  CHECK_FAILED     attempt number, exit code, timeout flag, the tail of the output
  NODE_APPROVED    the human closed a REVIEW gate: the only path out of REVIEW
  NODE_REPLAYED    the patch moved onto a new base (with conflict, attempt and log when it did not fit)
  WORKTREE_REMOVED a sandbox retired once its snapshot was safe
  GRAPH_MERGED     the assembly: branch, tree, nodes, partial, files, additions, deletions, paths

A record names the build that appended it ("wp" in the envelope). When a journal's authors disagree
with the binary reading it, and 'wp fsck' warns, naming both versions. The warning never fails the
audit - journals outlive releases - and the
schema version stayed at 1 for the field, so journals from before it still replay and report their
author as unknown.

'wp history' reads it; 'wp fsck' audits it. Never edit it by hand - 'wp rm' and 'wp edit' are how a
decision is taken back, and both keep the record of the one you made.
`

const docsLimits = `  attempts         3 per node version; reset by 'wp replay' (a moved base) and by
                   'wp edit --reset-attempts' (an explicit hand back). Nothing else resets it.
  check timeout    600s; --timeout <dur> on verify and replay
  setup timeout    120s; "setup_timeout" in .waypoint/config.json
  merge guard      off by default; --max-files <n>, --max-lines <n>, each axis disabled at 0
  inspect output   diffstat by default, the whole patch only behind --diff, --exclude to filter both
  alias            1-32 of [A-Za-z0-9_-], unique in the stream, and never a shape that resolves to an
                   id: an alias that shadows a printed handle is refused at 'wp add'
  invariant        any command, in any language, under any runner. The exit code is the entire
                   contract: 0 verifies the node, anything else does not. wp never reads the output
                   to decide a transition - a runner that says "nothing matched", a cached green
                   result, an empty script and a silent formatter are all invisible to it, by design.
                   What a proof means is the invariant author's business; wp's is to run the same
                   command the same way and report the code it got
  log tail         MaxLogBytes per run, kept from the end: that is where the reason is
  id input         alias, the printed handle, or the full 36-character uuid. Fragments are not
                   resolved - 'wp status' prints the handle to type.
  graph            no hard limit; 'wp graph' draws joins once and marks the rest 'repeats as'
`

// docsText is the grammar of every human report. It exists because the reports are pasted - into an
// issue, a commit message, another agent's context - and a rendering that only works in a terminal
// loses its meaning the moment it moves.
const docsText = `TEXT GRAMMAR

Every report prints one flat row per node, in graph order, at the left margin:

  <handle> <STATUS> <intent>  (<facts>)

  gate-holds VERIFIED a review gate only a human can close
  wp-check HEALING wp verify --dry-run proves the sandbox (tries 1/3)
  release-notes REVIEW version and changelog describe 0.6.0 (needs approve)
  start-dirty VERIFIED wp start warns on uncommitted paths (base drifted from node-touches)

The handle comes first because it is what you type back. The status is the whole word - READY,
PENDING, RUNNING, VERIFIED, REVIEW, HEALING, BLOCKED, STALE - so the row is greppable. The intent is
printed in full: a clipped sentence is a destroyed fact. Only facts that change what the reader does
next go in the parenthesis: attempts spent, a review gate, a moved base, a declared scope, a sandbox
that is held open.

What is never printed:

  - leading indentation (markdown reads it as a code block), except the branch lines of wp graph
  - a leading '#' (markdown reads it as a heading), so history rows begin with "seq <n>"
  - padded columns: fields are separated by one space, never aligned to a width
  - ellipses, glyphs and legends: the tree says "repeats as <handle>", a gate says "needs approve"
  - the same fact twice: snapshot hash, worktree path, invariant and failing log live in
    wp inspect, wp logs and --json, not on the row

The commands and their rows:

  wp status     one row per node, then the sections that group the nodes needing attention
  wp next       one row per workable node, ending with "next: <command>"
  wp history    seq <n> <time> <TYPE> <handle> <detail>
  wp logs       attempt <n> <time>: <command> - <outcome>, then the log quoted as it came
  wp graph      the same rows, hung off branch lines, joins drawn once
  wp stream list <name> <state>, <n> node(s), <summary>, journal <path>
  wp fsck       <stream> <kind> <detail>

Warnings and errors use the same grammar: 'warning: ...' names the stream and its state on one flat
line, and a refusal says what changed and where to look instead of failing as an unknown flag.

--json is the contract for machines and keeps every field the rows leave out: full uuids, snapshot
and base commits, worktree paths, invariants, logs, the derived edges. A row is a rendering; the
document is the source.
`
