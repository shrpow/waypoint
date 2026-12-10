---
revision: 0.5.0+daaa48a3
---

# wp (Waypoint) - agent contract

`wp` is a local DAG orchestrator for code changes: each node owns an executable invariant and runs in its own git worktree. `wp` never commits to your branch.

> If `wp status` warns about `contract_outdated`, run `wp init --force` to update this file.

## Loop

1. **Find work:** `wp next --json` gives workable nodes (`READY`, `HEALING`, `STALE`) and any `.needs_rebase`. Leave `.running` alone.
2. **Enter sandbox:** `wp start <id>` prints the worktree path (and runs the setup hook). Write code and tests **only** there, never in the repo root.
3. **Iterate & Verify:** Run `wp verify <id>` from the repo root:
   - `VERIFIED`: Node passed; children unblock. Go to step 1.
   - `HEALING`: Failed (exit `2`, or paths outside `--touches`). Read `wp logs <id>`, fix, re-run `wp verify <id>`. 3 attempts before `BLOCKED`.
   - `REVIEW` or `BLOCKED`: Stop and hand over to a human.
4. **Rebase when a parent moved** (`STALE`, `needs_rebase`): `wp replay <id>` moves the patch onto the new base; resolve conflicts in the worktree, then `wp verify <id>`.
5. **Finish:** when all nodes are `VERIFIED`, ask the human to run `wp merge --dry-run --stat`, then `wp merge` and `git commit`.

## Commands

| Command | Purpose |
|---|---|
| `wp next` \| `wp status` \| `wp graph` | Queue, flat node rows, dependency tree |
| `wp add "<intent>" --invariant "<cmd>" [--after <alias>] [--as <alias>] [--touches "<glob>"] [--review]` | Add node (`--intent-file -` reads stdin) |
| `wp start <id> [--no-setup]` | Create/open worktree and print its path |
| `wp verify <id> [--recheck]` \| `wp verify <id> --dry-run` | Snapshot & transition; the dry run proves without either and runs in your sandbox |
| `wp inspect <id> [--diff]` \| `wp logs <id>` | Node diff, history, failing log |
| `wp replay <id> [--clean]` \| `--all` | Rebase onto updated parents & re-verify; `--all` moves the drifted set, parents first, stopping at a conflict |
| `wp link <id> --after <alias> [--drop <alias>]` | Rewire a dependency, keeping snapshot, history and attempts |
| `wp merge [--dry-run] [--partial] [--yes] [--continue \| --abort]` | Assemble as staged changes; `--partial` lands what is `VERIFIED` and keeps the stream open, `--yes` accepts a named loss |
| `wp diff --applied` | Where landed work diverged from the branch |
| `wp stream list` \| `claim <feature> [--release]` \| `archive <feature> --yes` | Read the store, move or release the branch claim, put an unmerged stream away |
| `wp edit <id> ["<intent>"] [--invariant] [--touches "<glob>"] [--reset-attempts]` | Re-describe the atom (descendants with work go `STALE`), restate its scope, or return the budget |
| `wp rm <id> --dry-run` \| `[--force]` | Preview the subtree a removal takes, or remove it |
| `wp approve <id>` \| `wp history [<id>]` | Close a `REVIEW` gate; read the journal log |

## Decomposition & Testing Rules (Mandatory)

- **Atomic nodes:** One node = one indivisible change small enough to test directly. Use `--after` to join dependencies.
- **`--review` on leaves only:** Put `--review` **only on leaf or final integration nodes**. Putting `--review` on an intermediate node blocks all its children until `wp approve <id>`.
- **Real standalone unit tests:** each node adds real tests beside the code (`*_test.go`, `*.spec.ts`, `test_*.py`) that run after `wp merge` without `wp`, an agent, or network.
- **Targeted invariants:** `--invariant` runs **only** that node's tests, as a fresh proof. Never run full test suites or repo-wide builds as an invariant - one final node holds them.
- **Read the report, not the record:** `applied.state` says where landed work is, `no files of its own` marks an empty delta, and `blocked: N node(s) waiting on parents, earliest: <handle>` aggregates one reason per class (full list in `--json`).
- **A drifted node is replayed, not re-proved:** `wp verify` refuses and says `wp replay <id>`; no flag skips the guard. Masks are git globs: `"pkg/**"` reaches under `pkg/`, `"pkg/*"` only the files in it.
- **Test behavior, not snapshots:** A child's invariant must call the parent's functions/code, never just check file existence or static output.

## Prohibitions & Exit Codes

- **Never run `git commit`, `git merge`, `git rebase`, or `git tag`** anywhere (worktree or root).
- **Never run mutating `wp` commands from inside a worktree** or on a `wp/*` branch; always run `wp` from the repo root.
- **Never edit `.waypoint/streams/*.jsonl`** by hand. Restate a scope with `wp edit --touches`; close an unmerged stream with `wp stream archive <feature> --yes` (it insures to `refs/wp/survive/*` first).
- **Exit codes:** `0` success | `1` user error / conflict | `2` invariant failed (read stdout JSON, not a tool crash) | `3` internal error.
- **More details:** Run `wp docs <topic>` (`json`, `config`, `merge`, `streams`) or `wp <cmd> --help`.
