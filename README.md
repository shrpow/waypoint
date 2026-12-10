# Waypoint (`wp`)

A local, deterministic orchestrator for code changes: a task is split into atomic **nodes**
of a dependency DAG, every node owns an executable **invariant**, each node runs in its own
**git worktree**, and all decisions are recorded as an **append-only journal** per feature.

Think "database migrations, but for code, on a reactive graph". `wp` runs no models and needs
no MCP server: Claude Code, Cursor, Codex, a bash script or a human drive it through the CLI.
`wp` never commits to your branch.

Written in pure Go standard library — no dependencies, no TUI. Requires Go 1.27+ and git 2.38+.

## Installation

Requires Go 1.27+ (for the `uuid` package in the standard library) and git 2.38+
(`merge-tree --write-tree`).

```sh
git clone https://github.com/<you>/waypoint.git
cd waypoint
go install ./cmd/wp                      # puts wp in $(go env GOPATH)/bin
export PATH="$(go env GOPATH)/bin:$PATH" # if that directory is not on PATH yet
wp version                               # wp 0.2.0 + contract and surface hashes
```

Prefer a local binary instead:

```sh
go build -o wp ./cmd/wp                  # ./wp in the current directory
go test ./...                            # 208 tests, uses real git and real go test
```

## The loop

```sh
wp init                                    # .waypoint/ + AGENTS.md + gitignore entry, hashed contract
wp add "implement Parse for the header" \
  --invariant "go test ./auth -run TestParse -count=1"
wp add "keep the expiry check green" \
  --invariant "go test ./auth -run TestExpiry -count=1" --after 3f0a1c92
wp add "wire auth into the router" \
  --invariant "go test ./api -run TestAuthWiring -count=1" --after 3f0a1c92 --after 81be4d70 --review

wp next                                    # what is workable now (READY, HEALING, STALE)
cd "$(wp start 3f0a1c92)"                   # prints the sandbox path, nothing else on stdout
#   ...edit code, add *_test.go files, nothing outside this directory...
wp verify 3f0a1c92                          # snapshots the sandbox, runs the invariant
```

A failing invariant does not stop the world: it exits `2`, stores the last 32 KiB of output in
the journal, and moves the node to `HEALING`. Read the failure and try again:

```sh
wp inspect 3f0a1c92 --json | jq -r '.node.log'
#   --- FAIL: TestParse (0.00s)
#       parse_test.go:7: Parse = "", want "abc"
wp verify 3f0a1c92                          # after the fix
#   3f0a1c92 VERIFIED
```

Three failed attempts per node version and the node becomes `BLOCKED` — that is a stop sign for
an agent and a hand-off to a human. When the graph is green:

```sh
wp merge --dry-run    # shows the file list, changes nothing
wp merge              # stages everything, commits nothing
git diff --cached     # review
git commit            # yours to write
```

`wp merge` then deletes the sandboxes and the temporary `wp/<stream>/*` branches and moves the
journal to `.waypoint/archive/<feature>.jsonl`.

## Commands

| Command | What it does |
|---|---|
| `wp init [--force] [--setup "<cmd>"] [--env-file <path>]` | create `.waypoint/`, write the contract, write the gitignore block, record the sandbox preparation |
| `wp stream new <feature>` \| `claim <feature> [--release]` \| `list` \| `archive <feature> [--reason <text>] [--yes]` \| `drop <feature>` | create, claim the branch for, list, put away unmerged, and remove feature streams |
| `wp diff --applied [--stat]` | where the work this stream landed has diverged from the branch |
| `wp add "<intent>" --invariant "<cmd>" [--after <id>]… [--as <alias>] [--touches "<glob>"]… [--intent-file -\|<path>] [--review]` | create a node; `--after` is repeatable, `--touches` bounds it (`**` crosses directories, `*` does not), `--intent-file` keeps quoting out of the shell |
| `wp rm <id> [--dry-run] [--force]` | preview the subtree a removal takes; remove a node with its sandbox and branch |
| `wp status` | one flat row per node: handle, state, the whole intent, then the facts that change what you do next |
| `wp graph` | the same rows on branch lines, joins drawn once |
| `wp next` | workable nodes, one row each, ending with the command to type |
| `wp start <id> [--no-setup]` | create or reuse the node sandbox, run its setup hook, print its path |
| `wp verify <id> --dry-run [--timeout <dur>]` | run the invariant with no snapshot, no status change, no spent attempt (usable inside the sandbox) |
| `wp verify <id> [--timeout <dur>] [--recheck]` | snapshot the sandbox, run the invariant, transition the state; `--recheck` re-proves accepted work |
| `wp inspect <id> [--stat \| --diff] [--exclude <glob>]…` | history, counted diff (diffstat by default), failing log, active limits |
| `wp history [<id>] [--since <when>]` | the journal as a timeline: `seq <n> <time> <TYPE> <handle> <detail>` |
| `wp logs <id> [--tail <n>]` | what the last invariant run said: `attempt <n> <time>: <cmd> - <outcome>` |
| `wp approve <id>` | close a `REVIEW` gate — the only thing that does |
| `wp edit <id> ["<intent>"] [--invariant "<cmd>"] [--review \| --no-review] [--reset-attempts]` | re-describe a node (descendants with work go `STALE`), move its gate, or return its budget |
| `wp replay <id> [--clean]` \| `--all` | move a patch onto its parents' current state and re-check it: stale work, and proven work whose base drifted; `--all` does the drift set parents first |
| `wp merge [--dry-run] [--yes] [--stat] [--exclude <glob>]… [--max-files <n>] [--max-lines <n>]` | assemble verified nodes into the branch as staged changes |
| `wp fsck [<feature>] [--fix]` | audit the store: damaged journals, orphaned sandboxes, branches and locks |
| `wp docs [topic]` | the reference the contract does not carry: `json`, `text`, `flags`, `streams`, `config`, `merge`, `journal`, `limits` |
| `wp fork <id> "<intent>" [--invariant "<cmd>"]` | _experimental_: a parallel hypothesis with the same dependencies |

`--stream|-s <feature>` and `--json` work on every command. An experimental verb is absent from the
agent contract and marked in `wp help`.

## Reading the output

Text reports are written to be pasted. One row per node, at the left margin:

```
stream v0.3.1 - 10 node(s) - 4 verified, 1 running, 5 pending
base commit 22999a12f038

status-flat VERIFIED wp status prints one flat, unindented, untruncated line per node
next-plain RUNNING wp next lists each node with its command on the same line  (running 2m11s)
release-031 PENDING version, changelog and tag note for 0.3.1
history-plain VERIFIED journal rows read seq N TYPE handle detail  (base drifted from lists-plain)
release-notes REVIEW version and changelog describe 0.3.1  (needs approve)
```

The handle comes first because it is what you type next. The status is a whole word, so a row is
greppable. The intent is never clipped: cutting a sentence destroys a fact. The parenthesis holds
only what changes the reader's action - a spent budget, a gate, a base that moved, a sandbox someone
is holding. Snapshot hashes, worktree paths, invariants and failing output are not repeated on the
row; `wp inspect`, `wp logs` and `--json` carry them.

Nothing in a report needs a terminal to survive: no leading indentation (markdown turns it into a
code block), no leading `#` (markdown turns a journal row into a heading), no columns padded to a
width, no `…`, no glyphs. `wp graph` keeps its branch lines and says `repeats as <handle>` instead of
drawing a symbol. Two tests hold the line:
`TestScenarioTextReportsStayPlain` checks every report, and `TestScenarioTextPrintersDoNotAlign`
forbids the printf width verb that would bring the columns back.

## Concepts

**The contract is one screen.** `.waypoint/AGENTS.md` is loaded into every agent that drives the
graph, so it holds what must not be got wrong — the loop, the gates, the testing rules, the
prohibitions, the exit codes — and points at `wp docs <topic>` for the rest: document shapes, every
flag and its default, the stream rule, the merge guards, the journal kinds. A test keeps the bargain in
both directions: a command is either in the contract or in `wp docs`, and a shape marked experimental
is in neither.

**The contract is versioned.** It starts with `revision: <wp version>+<template hash>` — the shape Go
uses for pseudo-versions and git for `describe`: the version says which build wrote the file, the hash
says whether the rules still match it. When the hashes differ, `wp status` and `wp next` warn and report
`.contract_outdated`, and name `wp init --force` — so an agent never follows rules the tool stopped
implementing.

**A build identifies itself in one line.** `wp version` prints the release, the contract revision, a
`surface_hash` over the commands and flags the binary accepts, and the `commit` and time it was built
from. `0.3.0` alone cannot tell you whether the `wp` on your PATH knows `--recheck`, nor whether it is
the build you just fixed. The template hash is not a field of its own (it is the revision's second
half) and the working-tree state of the build is not printed: the commit already says which build this
is, and a reader cannot act on the fourth column.

**Where landed work is.** `wp status --json` carries one `applied` object
(`{state, branch, nodes, count, tree, stat}`), and `state` is computed from the repository at the
moment of the read: `staged` while the assembled tree sits in the index, `committed` once the branch
holds it, `superseded` when the branch has moved past it. A warning that survives the thing it warns
about is worse than none, because the reader learns to ignore warnings; the file-level answer lives in
`wp diff --applied`, which is bounded to the paths the assembly wrote.

**Why a node is not offered.** A row that reads `PENDING` and never appears in `wp next` is held by
something. Since 0.6.0 the report says it once per reason class:

```
blocked: 8 node(s) waiting on parents, earliest: empty-delta-fact
```

instead of repeating the same sentence for every node of a linear plan, and the per-node list with codes and commands stays in `wp status --json` under
`blocked[]`. Reasons a person acts on individually keep their own row: an open gate, a spent budget,
an unelected family.

**What a node actually holds.** A snapshot that changed no files says so: `(no files of its own)` in
the row, `empty_delta` in the document. It is measured when the snapshot is taken and stored in the
record, so "never measured" stays distinguishable from "empty" - a plan atom and a forgotten test are
different things, and the report is where you should be able to tell them.

The reasons are a closed list (`deps_open`, `parent_drift`, `review_gate`, `attempts_spent`,
`family_election`, `stream_merged`), each with the command that releases it, and a test checks it
against the code in both directions: a reason can neither be invented in prose nor produced by code
without being named.

**Streams.** One journal per feature: `.waypoint/streams/<feature>.jsonl`. The active one is chosen
per command by `--stream`, then by the stream whose journal claims the current branch
(`wp stream new` claims the branch it plans on, `wp stream claim <feature>` moves that claim,
`wp stream claim --release` gives it back), and otherwise by the branch name with slashes replaced by
dashes (`feat/auth` → `feat-auth`). The claim is a record in the journal - STREAM_CREATED carries the
branch, STREAM_BOUND moves it, STREAM_UNBOUND releases it - so a clone, a second worktree or a deleted
`.waypoint` directory cannot disagree about what a branch means, and `wp history` can show who decided
what. `wp stream archive <feature>` puts a stream away without merging it: the journal moves to
`archive/`, every node is insured to `refs/wp/survive/*` first, and the branch claim is released
to another stream. There is no working-copy selection left to ignore: a claim belongs to the branch
that wrote it, so this branch never asks about the other one. Without any of this, a merged branch
would answer `already merged` to every `wp add` forever. State is always rebuilt by replaying the journal,
so there is nothing cached to drift, and parallel features never merge-conflict over a state file.

**Node ids and aliases.** UUIDv7, so ids sort chronologically and `wp status` never reshuffles.
Output shows an 8-character handle taken from the random tail of the id (the head is a timestamp,
shared by everything created in one run). `wp add --as parse-header` also gives the node a name:
`[A-Za-z0-9_-]{1,32}`, unique in the stream, refused if it would read as a fragment of an id. A
`<id>` argument is an alias or the full uuid and nothing else - prefixes and suffixes stopped
resolving, since a batch of nodes shares its uuidv7 head - while the printed handle stays a label;
`wp status` lists alias, handle and uuid. An alias is freed when the node is removed - the journal
already recorded which node held the name, so the next atom may take it.

**Statuses.** `PENDING → READY → RUNNING → VERIFIED`, with `HEALING`, `BLOCKED`, `REVIEW` and
`STALE` alongside. `READY` is derived: pending node whose parents are all verified. Statuses are
never stored — they are consequences of recorded facts, so a journal cannot hold a contradiction.
Every dead end has an exit: `wp rm` deletes a node, `wp replay <running>` releases a sandbox a dead
worker left behind (`--clean` also discards it), and `wp edit --reset-attempts` returns a spent
healing budget to a `BLOCKED` node.

**Isolation.** `wp start` builds a synthetic commit from the snapshots of the node's parents
(`git merge-tree`, no index touched) and checks it out into `.waypoint/worktrees/<stream>/<id>`
on the temporary branch `wp/<stream>/<id>`. Independent nodes work in parallel without touching
each other; a node sees exactly the state its dependencies produced.

**The sandbox is not the driver's seat.** Every state-changing verb — `init`, `stream new|use`,
`add`, `rm`, `edit`, `fork`, `start`, `verify`, `replay`, `approve`, `merge` — refuses with
`inside_sandbox` (exit 1) when the working copy it resolves is a sandbox: a repository root under
`.waypoint/worktrees/`, or a HEAD on a `wp/` branch. The journal, the stream selection and the
branch index live at the repository root, and a sandbox is deleted at merge, so a write typed
there either lands in a `.waypoint` nobody merges or records work on a branch about to disappear.
Type those commands at the root. Reads (`version`, `status`, `next`, `inspect`, `stream list`) work
from anywhere, including inside the sandbox an agent is editing, and they read the state of the
repository the sandbox was cut from.

**No implicit commits.** Only technical commits on `wp/<stream>/*`, deleted at merge. The final
change arrives as staged content on your branch, for you to review and commit.

## Testing rule

Every node brings ordinary `*_test.go` files next to the code it covers, runnable by hand after
`wp merge` — in a plain clone, without `wp`, without an agent, without network. The invariant is
the targeted command that runs exactly those tests:

```sh
wp add "reject expired tokens" --invariant "go test ./auth -run 'TestExpired|TestClockSkew' -count=1"
```

Whole-repo builds, the full suite and repo-wide linters are not node invariants: they hide which
node broke what. Put wide checks in a final integration node that depends on the branch nodes.
The rule is part of the generated `.waypoint/AGENTS.md`, together with the loop and the
prohibitions.

## Exit codes and machine output

`0` success · `1` user error, a merge conflict (`merge_conflict`), an oversized merge
(`merge_too_large`) or a state change typed inside a node sandbox (`inside_sandbox`) · `2` the
invariant failed (`check_failed`) · `3` internal failure (git, journal, io).

With `--json`, results go to stdout and errors as one object to stderr:

```sh
wp --json status | jq '.node_count, [.running[].short], .needs_human'
wp verify a1b2c3d4 --json | jq '{status: .status, log: .check.log, unblocked: .unblocked}'
wp next --json | jq -r '.running[] | "\(.short) \(.elapsed) \(.sandbox)"'   # who is holding what
wp inspect a1b2c3d4 --json | jq '.node.diff_files, .node.diff_bytes'        # what it touched, how big
wp next --json | jq -r '.needs_rebase[] | .command'                        # proven work on a dead base
wp logs a1b2c3d4 --json | jq -r '.run.log'                                 # the failure, no jq spelunking
wp fsck --json | jq '[.streams[].findings[]?.kind]'                        # is my .waypoint honest
```

Every bound is a flag, so no threshold is buried in the tool: `--timeout` (600s for a run, 120s for a
setup hook), `--max-files` 50 and `--max-lines` 3000 for the `wp merge` size guard (`0` turns an axis
off, `--yes` overrides). What wp currently enforces is reported by `wp inspect <id> --json` under
`.node.config`. A node patch is no longer the default: `wp inspect` opens with the diffstat and prints the patch only
behind `--diff`, and `--exclude`
are how an agent decides how much of it to read.

`wp verify` exiting `2` is not a tool failure: read `.check.log` and heal the node. The failure
line comes first and the resulting `state: status HEALING, attempts left 2` after it.

**An invariant is a property, not a screenshot.** `wp replay` re-applies a node's patch and re-runs
its check; it cannot tell whether the check still means what it did. A child whose invariant tests
the parent's *output* (`test -f c.txt`) stays green after the parent changes that output's content —
a green graph describing stale behaviour. Write the child's invariant against the parent's
functions, and let `--review` on the integration node be where meaning gets read.

## Layout

```
cmd/wp/            CLI: arguments, dependency wiring, command scenarios, renderers
internal/ledger/   append-only JSONL journal: event types, replay, archive
internal/graph/    pure DAG: statuses, id resolution, topological order, invalidation
internal/workspace/ every git call: worktrees, snapshot, cherry-pick, merge assembly,
                  diff filters and numstat
internal/verifier/  invariant execution: shell, timeout, process group, classification
```

Internal packages import none of each other; `cmd/wp` is the composite root that adapts them.

## More

- `wp docs` — the reference the binary carries, and the one this repository keeps honest in tests
- `.waypoint/AGENTS.md` — the agent contract `wp init` generates in your repository (`wp init --force`
  regenerates it)

The specification and the design notes were written before the code and are not published with it;
`wp docs` states the interface as it is.
