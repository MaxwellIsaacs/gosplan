# gosplan: full context for a fresh session

Paste this into a new Claude session instead of reading the code. It describes gosplan at commit `908b049` (branch `bunter/j261129-d074`, 2026-11-29). Repo: `/home/max/devdev/gosplan`, module `github.com/MaxwellIsaacs/gosplan`, Go 1.26, about 25k lines of non-test Go. Per-area pages with `file:line` pointers are in `~/agent-pages/gosplan-docs/` (start at `index.md`). Every statement here was checked against the source unless marked otherwise.

## 1. What it is

gosplan is a Go CLI that runs a spec of coding tasks unattended. It reads a spec directory, schedules tasks by declared dependency, starts one `claude -p` worker per task in its own git worktree, and accepts a task only when `gosplan verify` passes it in a clean export of the task's commits. Passed tasks are merged onto `gosplan/<run>/integration`. It never touches `main`, `master` or the checked-out branch; a human merges. It was formerly "nightrunner" (`nr`); the project config file is still called `nightrunner.toml`.

State on this machine (homelab-thinkpad, 4 cores, 7.5 GB RAM, disk about 97% full):
- Installed binary `~/.local/bin/gosplan` (0.2.0) is OLDER than the repo: it has `--continue`, `unblock`, `lint-spec`, but no `clean` verb, no `--skip-base-gates`, no base-gate preflight, no stale-run detection. Those exist only on branch `bunter/j261129-d074`. Workers call the binary by path, so do not replace it while a run is live.
- There is no local `main` branch. Branches: `bunter/j261129-d074` (newest, has everything), `feature/unblock`, older `bunter/*`.
- Only the `gosplan-spec` skill is installed in `~/.claude/skills/`, as a stale copy. `gosplan-drive` is not installed. `~/.config/gosplan/operator.md` does not exist.
- State dirs: `~/.local/state/gosplan/{sealed,maxsmateriaexchange,borer}-<hash>/` (maxsmateriaexchange is "Dragoon", borer is "Citadel"). Runs are launched in tmux.
- Build: `CGO_ENABLED=0 go build -o gosplan ./cmd/gosplan`. Go is not on PATH; use `nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git -c ...`. `go test -race` needs gcc (cgo).

## 2. Packages

| Package | Job |
|---|---|
| `cmd/gosplan` | CLI dispatch (`main.go:32-45`), one `cmd_*.go` per verb |
| `internal/runner` | assembles a run: options, preflight, continue/stale logic, wiring (`runner.go:361` `Run`) |
| `internal/reconcile` | the loop and state machine (`reconcile.go`, 2070 lines); `memory.go` holds the in-memory copy and halts; `resume.go` |
| `internal/state` | SQLite store, events outbox, state dir path |
| `internal/spec`, `internal/speclint` | spec loader; lint for tests that pin a later task's stub |
| `internal/verify`, `internal/verifyexec`, `internal/gitx` | the verifier, its subprocess wrapper, hardened git and clean export |
| `internal/wt` | worktrees, dependency merges, integration branch |
| `internal/driver`, `internal/streamjson` | worker process groups, stall kill, stream-json parsing |
| `internal/budget` (pure), `internal/budgetrt`, `internal/budgetlog`, `internal/window` | budget governor and usage-window observation |
| `internal/clean` | disk reclaim |
| `internal/report`, `internal/attest`, `internal/mutation`, `internal/events` | status/report, DSSE signing, advisory gremlins, `events.jsonl` |
| `conformance/` | black-box suite with `fakeclaude` (a scripted stand-in for `claude`) |

Locked for agents (human-reviewed only, `nightrunner.toml` `[verify.locked]`): `internal/verify`, `internal/gitx`, `internal/events`, `internal/core`, `internal/verifyexec`, `internal/attest`, `internal/state/schema.sql`, `internal/reconcile/{memory,resume}.go`, `conformance/`, `testdata/golden`, `go.mod`, `go.sum`.

## 3. Spec directory

```
<spec>/prompts/sequence.txt     required: tiers
<spec>/prompts/<id>.md          required for every id: the whole worker prompt
<spec>/prompts/<id>.task.toml   optional sidecar
<spec>/spec.md, README.md       for humans; gosplan reads neither
<project>/nightrunner.toml      gates and config, read from the BASE COMMIT, never the worktree
```

`sequence.txt` (`internal/spec/spec.go:52-96`): `#` comments; lines are joined; `->` separates tiers; `||` separates tasks in a tier; parentheses are decoration. Example: `1.a -> (2.a || 2.b) -> 3.a`. Task id regex `^[0-9]+\.[a-z]+$`. Duplicates are an error.

Sidecar keys (`spec.go:119-126`); any other key is only a warning `unknown key`:

| Key | Meaning |
|---|---|
| `deps = ["1.a"]` | Exact dependencies; each must be in a strictly lower tier. If the key is absent, the task depends on the WHOLE previous tier. Always write it. |
| `scope = ["src/**"]` | Globs the task may change (verifier `scope` gate). Absent means unrestricted. |
| `allow_new_protected = true` | May ADD test files. Never allows editing or deleting existing ones. |
| `class`, `prefer`, `max_turns` | Budget class (default `normal`), model preference (only with budget routing), per-task `--max-turns` |

There is no per-task model, timeout or gate command. The spec content hash covers sequence, prompts and sidecars; a resume refuses if it changed.

`nightrunner.toml` tables gosplan reads (everything else, such as `[retry]`, `[tests]`, `[handoff]`, is ignored):

```toml
[verify]
test = "..."; lint = "..."; build = "..."; custom = ["...", "..."]   # each run as bash -c
[verify.timeouts]   # defaults 600 / 120 / 600 / 300 seconds
test_seconds = 1800; lint_seconds = 900; build_seconds = 3600; custom_seconds = 60
[verify.locked]     # added to: nightrunner.toml .gitattributes .mcp.json .claude/** CLAUDE.md
paths = ["..."]
[verify.protected]  # added to: **/*_test.go tests/** **/testdata/**
paths = ["..."]
[env]               # pins the launch environment
path = "/abs/bin:$PATH"; claude = "/abs/claude"; gosplan = "/abs/gosplan"
[clean]             # both default false
sweep_caches_on_pass = true; reclaim_on_disk_low = true
```

Budget config is separate: `<state>/budget.toml` (`[budget]` table) or `--budget-config`.

What the worker sees: gosplan's preamble (`internal/reconcile/prompt.go:14-28`), then the operator's answer if one was recorded, then on attempt 2+ "Previous attempt did not pass:" plus up to 4096 bytes of failure text, then `Task <id> (attempt <n>):` and the prompt file. Nothing else. `spec.md` is not in the worktree, so prompts must inline what matters. The preamble tells the worker: stay in scope, stage by name, never edit earlier tests, commit, and if the task cannot be done honestly end the final message with `GOSPLAN_BLOCKED: <reason>`. There is no DONE.md or BLOCKED.md.

## 4. Run lifecycle

1. `gosplan run --spec S --project P`: load spec, open `<state>/gosplan.db`, resolve `--base` (default `HEAD`) to a SHA once.
2. Preflight (section 8). A refusal exits 2 and leaves no run row.
3. New run id `YYYYMMDD-HHMMSS-<4 hex>` (UTC), rows imported, `runs/<run>/lock` flocked for the life of the process.
4. Reconcile loop (`internal/reconcile/reconcile.go:351`). A work queue with keys `task/<id>` and `run`, 2 queue goroutines, re-poll every 2 s. Decisions read an in-memory copy; every DB transaction first checks the DB still matches it, else halt `state_tampered`.
5. Per task: `pending` -> dispatch when all deps passed and fewer than `--max-parallel` (default 3) tasks are running or verifying -> worktree prepared at base = run base merged with dep heads -> worktree reset (`git reset --hard`, `git clean -fdx`) -> worker launched -> on exit 0 with commits, `verifying` -> verdict.
6. When nothing is running or ready: descendants of failed/blocked tasks become `abandoned`; passed heads are merged in (tier, id) order onto `gosplan/<run>/integration` with `git merge-tree` plumbing; the run ends `complete` or `halted`.
7. End: in-process replay self-check, `events.jsonl` flushed, `state.json` and `report.json` written, report printed. Exit 0 complete, 1 halted, 2 error or aborted (SIGINT/SIGTERM).

Worker command (`internal/runner/runner.go:228-235`):
`claude -p <prompt> --output-format stream-json --verbose --permission-mode bypassPermissions --session-id <uuid> --model <m> --max-turns <n>`
Model: `--model` (default `sonnet`) for attempt 1, `--retry-model` (default `opus`) after. Env: the orchestrator's environment minus `GOSPLAN_ATTEST*`/`NIGHTRUNNER_*`, plus `GOSPLAN_RUN`, `GOSPLAN_TASK`, `GOSPLAN_ATTEMPT`, `GOSPLAN_ATTEMPT_NONCE`. Each worker is its own process group, killed with SIGKILL to the group.

### Task states

`pending`, `running`, `verifying`, `passed`, `failed`, `blocked`, `abandoned` (`internal/core/core.go:14-22`).

| From -> to | When |
|---|---|
| pending -> running | deps passed, slot free, budget admits |
| running -> verifying | worker exited 0, head resolved, not blocked |
| running -> pending | retry (non-zero exit, stall, kill, no commit) with attempts left; also usage-limit park and environment park, both refunded |
| running -> blocked | worker's final message has `GOSPLAN_BLOCKED:`; or SAME_FAILURE breaker (enforce mode) |
| verifying -> passed | verdict `pass` |
| verifying -> pending / failed | verdict `fail`: retry while `attempts_used < --max-attempts` (default 3), else `failed` |
| verifying -> blocked | 2 could-not-verify results in a row for the task |
| pending -> blocked | dependency heads do not merge ("merge conflict preparing worktree"); or lost/start_failed attempts reach max |
| pending -> abandoned | an ancestor is failed, blocked or abandoned |
| passed -> blocked | its head conflicts at integration |

`failed`, `blocked`, `abandoned` are terminal within a run. Only a continuation run retries them.

Attempt outcomes: `exited`, `stalled`, `killed`, `start_failed`, `lost`. Verdict results: `pass`, `fail`, `error`. Retry backoff `min(10s * 2^(n-1), 5m)`. Stall: no stdout line for `--stall-timeout` (5 m), extended by a stream `api_retry` delay up to `--stall-quiet-max` (15 m). `--verify-timeout` 2 h wraps one whole verify.

Run states: `running`, `complete`, `halted`, `aborted`. `halted` and `complete` are ended for good; `aborted` and a crashed `running` can be resumed.

Usage limit hit by a worker (`reconcile.go:1015-1034`): the attempt is refunded, the task returns to `pending`, and every pending task gets `not_before` = the reset time. The run sleeps through the window by itself; it does not halt.

## 5. The verifier and its gates

`gosplan verify --project P --task ID --base SHA --head SHA [--scope GLOB]... [--allow-new-protected] --json`. Exit 0 pass, 1 fail, 2 could not verify. The orchestrator runs it as a subprocess and never trusts anything in the worktree.

Gates in order (`internal/verify/verify.go:130-200`):

| Gate | Fails when |
|---|---|
| `object_integrity` | fetch of base..head into a private bare repo fails its checks |
| `committed_work` | no commits beyond base, or no file changes |
| `locked_paths` | any change to a locked path |
| `protected_paths` | modify/delete of a protected path, or add without `allow_new_protected` |
| `scope` | a change outside the task's `scope` globs (skipped if no scope) |
| `commands_present` | no `[verify]` command configured |
| `clean_checkout` | export of head fails (symlinks and submodules are refused) |
| `cmd:test`, `cmd:lint`, `cmd:build`, `cmd:custom[i]` | exit != 0, timeout, or could not start |

Commands run with `bash -c` in a fresh export of head (no `.git`), fresh empty `HOME`, env only `PATH`, `HOME`, `LANG`, `TERM=dumb` and git-neutralising vars. Consequences that have bitten real runs: toolchain caches start cold every verify; anything that works only because of an untracked file or a built `dist/` in the worktree fails here; a gate program missing from PATH exits 127.

Verdict JSON: `task, base, head, tree_sha, scope_unrestricted, cache_hit, gates[{name,status,detail,duration_ms}], commands[...], result ("pass"|"fail"), failed_gates[]`. Stored at `runs/<run>/verify/<task>.<attempt>.<seq>/verdict.json`; gate logs at `runs/<run>/verify-logs/<task>/<attempt>/<seq>/<task>.<gate>.log`.

There is a verdict cache (`verify --cache DIR`, keyed on tree + commands + globs) but `gosplan run` NEVER passes `--cache` (`internal/verifyexec/verifyexec.go:54-75`). So an identical tree is fully re-verified on every retry, resume and continuation.

Mutation (`--mutation advisory`, default) runs `gremlins` after a pass and only records a number. Attestation (`--attest-key`) signs verdicts as DSSE/ed25519. Neither decides anything.

Trust: workers run as the same uid as the orchestrator (no sandbox). `docs/trust-until-d7.md` lists what is defended, detected and open.

## 6. State directory

Path: `$XDG_STATE_HOME` (or `~/.local/state`) + `/gosplan/<basename(project)>-<first 12 hex of sha256(abs project path)>` (`internal/state/statedir.go:17-36`). `--state-dir` overrides.

```
<state>/gosplan.db                      SQLite, WAL, one writer, BEGIN IMMEDIATE
<state>/budget.toml                     optional, operator-written
<state>/preflight/base-gates-<key>.json base-gate pass cache
<state>/worktrees/<run>/<task>/         task worktree, branch gosplan/<run>/<task>
<state>/runs/<run>/lock                 flock held by the live orchestrator
<state>/runs/<run>/events.jsonl         append-only event log
<state>/runs/<run>/state.json           {task: status}
<state>/runs/<run>/report.json          run report (schema gosplan.run-report/v1)
<state>/runs/<run>/subset.json          continuation runs only: on_run, only, base, recorded_base
<state>/runs/<run>/answers/<task>.json  gosplan unblock answers
<state>/runs/<run>/budget.jsonl         budget decisions
<state>/runs/<run>/attempts/<task>.<n>.{stream.jsonl,stderr,argv.json}
<state>/runs/<run>/verify/..., verify-logs/..., attest/..., mutation/...
```

SQLite tables (schema v2, `internal/state/schema.sql`, `schema_v2.sql`): `specs`, `runs` (id, project, base_sha, status, started_at, finished_at, integration_branch, integration_sha), `tasks` (run_id, id, tier, status, scope_json, allow_new_protected, not_before, base_sha, branch, worktree, head_sha, attempts_used, verify_errors, last_failure, blocked_reason), `task_deps`, `attempts` (n, session_id, model, outcome, exit_code, num_turns, duration_ms, cost_usd_estimate, usage_json, head_sha, verdict_result, verdict_json, failed_gates_json, mutation_json), `leases` (owner, pid, pgid, nonce, start_time, heartbeat_at), `events` (outbox), `window_observations`, and budget tables `budget_tasks`, `budget_runs`, `budget_reservations`, `budget_parks`, `budget_breakers`, `budget_events`. The DB stores no orchestrator pid; liveness is the run lock.

Events (`events.jsonl`, envelope `v, seq, ts, run, task, type, data`): `run_started`, `task_state` (from, to, reason), `launch`, `attempt_result`, `gate`, `verdict`, `blocker`, `run_finished` (status, reason). The halt reason lives in the last `run_finished`. On resume the log is replayed and must match the DB.

## 7. CLI

| Verb | Use |
|---|---|
| `run` | launch, resume (`--run`), continue (`--continue`, `--on-run --only`), `--dry-run` |
| `status [--project P\|--state-dir D] [--run ID] [--json] [--write-report]` | read-only; newest run by default; prints a `why:` block for a non-complete run |
| `unblock --project P --run ID --task T (--answer TEXT \| --answer-file F\|-)` | record an answer for a blocked or failed task of an ended run |
| `lint-spec --spec S [--project P [--base REF]] [--on-run RUN]` | exit 1 on findings |
| `clean [--project P] [--yes] [--caches-only] [--older-than 7d] [--run ID] [--into REF]` | dry run unless `--yes` |
| `verify`, `replay --log F [--state F --check]` | verifier; fold an event log |
| `budget`, `budget explain TASK`, `budget calibrate` | budget views, all read-only |
| `keygen`, `attest`, `verify-attestation`, `version` | signing; version prints `0.2.0` |

`run` flags (defaults): `--spec`, `--project`, `--state-dir`, `--base HEAD`, `--run`, `--continue`, `--on-run`, `--only`, `--dry-run`, `--max-parallel 3`, `--max-attempts 3`, `--model sonnet`, `--retry-model opus`, `--max-turns 200`, `--stall-timeout 5m`, `--stall-quiet-max 15m`, `--retry-base 10s`, `--verify-timeout 2h`, `--max-verify-errors 3`, `--min-free-disk 3G`, `--skip-preflight`, `--skip-base-gates`, `--claude claude`, `--gosplan-bin`, `--usage-probe true`, `--mutation advisory`, `--gremlins`, `--attest-key`, `--require-attest`, `--budget off|observe|enforce`, `--budget-config`, `--deadline HH:MM|RFC3339`, `--cap-window POOL=FRACTION`, `--cap-usd-estimate`. A zero or negative number silently becomes the default (so `--max-parallel 0` is 3).

Usual launch (from the gosplan-drive skill):
```
tmux new-session -d -s gosplan-<op> "cd <proj> && gosplan run --spec <spec> --project <proj> --base <ref> \
  --max-parallel 3 2>&1 | tee -a ~/<op>.log; echo GOSPLAN_EXIT=\${PIPESTATUS[0]} | tee -a ~/<op>.log; exec bash"
```

## 8. Preflight (as on branch d074; the installed binary lacks checks 5 and 7 and its disk check is the fixed floor only)

Runs before a new run is created; any FAIL refuses the launch (exit 2). `--skip-preflight` skips all of it. Order (`internal/runner/preflight.go:107-185`):

1. `claude` on PATH, `--version` looks like Claude Code, `--help` lists the flags gosplan passes.
2. `nightrunner.toml` loads at base.
3. The first program of each `[verify]` command is on PATH (else every verify would exit 127).
4. Disk: FAIL if free < floor (`--min-free-disk`, 3 GiB), or free < `min(max-parallel, tasks) x largest build cache seen under <state>/worktrees`. WARNING under twice the floor. Measured on the state dir (scaled) and the project (floor only). A build dir outside the worktrees (Dragoon's shared `CARGO_TARGET_DIR`) is invisible to this.
5. Stale runs: notes any `running` row with no live orchestrator.
6. Spec lint (same as `lint-spec`): any finding is a FAIL.
7. Base gates: every `[verify]` command is run once at the base commit in a clean export. FAIL on non-zero exit or if it took longer than its timeout; WARNING above 2/3 of the timeout. Passes are cached per (base tree, commands, timeouts, PATH). Costs one full suite run on a new base. Greenfield bases that cannot pass need `--skip-base-gates`. Not re-run on `--run` resume.

`--dry-run` validates the spec and prints tasks and ready waves; with `--project` it also runs the preflight and writes nothing. It exits 0 even when preflight problems are printed, so read the text for `FAIL:`.

Spec lint rules (`internal/speclint`): `test-asserts-stub` (a task's prompt asks for a test of placeholder behaviour that a later task replaces; the test becomes protected and the later task cannot change it), `stub-names-owner`, `base-test-asserts-stub` (same thing found in protected test files at base). Silence a reviewed pair with `<!-- gosplan-lint: allow stub-owner 3.a -->` in the writer's prompt.

## 9. Halt reasons

The reason is the first word of the `run_finished` reason; `gosplan status` shows it under `why:`.

| Reason | Cause | What to do |
|---|---|---|
| `not passed: <id> (<status>), ...` | normal end with failed/blocked/abandoned tasks | read `why:`, fix or `unblock`, `--continue` |
| `disk_low` | free space under `--min-free-disk` on state dir or project (checked every poll) | free space (`gosplan clean --yes --caches-only`), `--continue` |
| `environment` | a gate or worker exited 126/127, or claude rejected flags; attempt refunded | fix PATH / `[env]`, `--continue` |
| `integration_conflict` | a passed head does not merge; that task becomes `blocked` | fix overlap (scopes), `--continue` |
| `integration_failed` | git error while integrating | fix repo, `--continue` |
| `infrastructure` | 10 launches in a row never started or were lost | fix claude/host, `--continue` |
| `verifier_error` | 3 could-not-verify results in a row | read verify stderr, `--continue` |
| `no_progress` | a task stuck 2 min with nothing running, verifying or waiting | usually host overload; `--continue` with lower `--max-parallel` |
| `state_locked` / `state_write_failed` | DB locked over 1 min / writes failing (often a full disk) | fix cause, `--continue` |
| `state_tampered` / `state_inconsistent` | DB, log or branch differ from what the orchestrator wrote | understand it first |
| `deadline`, `cap:usd_estimate`, `cap:window:<pool>` | budget run flags | `--continue` later or with a higher cap |
| `orchestrator_dead` | written by the next `--continue` when a `running` run has no live orchestrator | nothing; it is bookkeeping |

A run aborted by SIGINT/SIGTERM is `aborted` (reason `context cancelled`), not halted.

## 10. Resume vs continue: the exact procedure

- **Resume** = same run id: `gosplan run --spec S --project P --run ID`. Only for a run that is still `running` in the DB (orchestrator crashed) or `aborted`. Spec hash must be unchanged. Orphan workers are killed, their attempts end `lost`, every passed task is re-verified by SHA. On a `halted` or `complete` run, `--run` only re-prints the report.
- **Continue** = new run id built on an ended run's passed work: `--continue R` (all not-passed tasks) or `--on-run R --only A,B` (chosen tasks). R is never modified.

Runbook for a halted run:

1. `gosplan status --project P` (newest run) or `--run R`. Read `why:`. It prints the continue command and, for blocked tasks, the unblock command.
2. If the header says `running (stale: orchestrator gone ...)`: use `--run R` if you want the same run resumed, or go on; `--continue R` first marks it `halted (orchestrator_dead)` and reaps its workers.
3. Fix the cause (section 9 table). Check disk: `df -h ~`.
4. Optional, BEFORE continuing: `gosplan unblock --project P --run R --task T --answer "..."`. Answers are copied into the new run only when it is created, and are put in every attempt's prompt.
5. Optional: if the base itself needs a human fix, commit it on top of R's recorded base and pass `--base <commit>`. It must descend from R's base (R's integration tip, or R's base plus its passed heads), else it is refused.
6. Optional check: `gosplan run --spec S --project P --continue R --dry-run`.
7. `gosplan run --spec S --project P --continue R [--max-parallel N] [--min-free-disk 6G]` in tmux. `--continue` forbids `--only` and `--run`. A new run id and a new integration branch `gosplan/<new>/integration` are created; preflight runs again, including base gates on the continuation base.
8. If the continuation's orchestrator crashes, resume IT with `--run <new>`.

Which base: R's `integration_sha` if R integrated; otherwise R's base with R's passed heads merged in. Which tasks: every task not `passed` (with a head) in R, written to `subset.json` as `only`.

Known bug (open): **`--continue` cannot chain.** The passed set is read only from R's own task rows (`internal/runner/continue.go:105-124`). If R was itself a continuation, tasks that passed in R's parent have no row in R, so any task depending on them fails with `task X depends on Y, which did not pass in run R: add Y to --only` (`continue.go:164`), even though R's base contains Y's work. Workaround: run a copy of the spec with those `deps` entries deleted (deps only drive scheduling and base merging). Drafted fix: `~/bunter/drop/j261128-6ca1/fix.patch`, not applied.

Shipping: review `git -C P log --stat <base>..gosplan/<run>/integration`, run the tests, merge it yourself. A halted run's integration branch holds whatever passed and merged.

## 11. Usage windows and budget

- Observation: worker stream `rate_limit_event`s and a `claude -p /usage --output-format json` probe (run start, then when stale; `--usage-probe`). Stored in `window_observations` with window names such as `five_hour`, `seven_day`, `session`, `week_all`. The utilisation numbers are undocumented Claude output.
- Modes: `off`, `observe` (default with no config: every decision logged to `budget.jsonl`, nothing enforced), `enforce` (refusals park tasks via `not_before`, breakers act). Mode comes from `--budget`, else `budget.mode` in `<state>/budget.toml`.
- `--deadline`, `--cap-window`, `--cap-usd-estimate` work in observe and enforce and are an error with `off`.
- Admission order in enforce: halt, deadline, cap, breaker, bootstrap/stale, class_hold, headroom, fairness, admit. Estimates are the 0.9 quantile of past attempts' tokens per model. Breakers: `RETRY_STORM` (6 retries in 15 m, pauses the run 15 m), `SAME_FAILURE` (3 attempts with the same failure signature block the task), `RATE_LIMITED` (no new starts until reset; running workers are not killed).
- Independent of the budget mode, a worker that is refused by the usage limit parks the whole run until the reset (section 4).
- `gosplan budget calibrate` says whether the estimates are good enough to turn on enforce. USD figures are list-price estimates, not bills.

## 12. Disk, memory, cleanup

- Runtime floor `--min-free-disk` (3 GiB): checked each poll on the smaller of state dir and project free space; below it the run halts `disk_low` (kills workers) unless `[clean] reclaim_on_disk_low` frees enough passed-task caches first.
- `[clean] sweep_caches_on_pass`: deletes a passed task's build caches (`node_modules`, `target` with a sibling `Cargo.toml`, `.next`, `__pycache__` and similar; never a dir holding tracked files).
- Worktrees are never removed during a run. `gosplan clean` removes worktrees of merged or passed tasks of ended runs, caches, and stale temp exports; it never touches a live run, branches, `gosplan.db` or `runs/`.
- **Memory: gosplan has no memory handling at all.** Nothing reads `/proc/meminfo`, no cgroups, concurrency is the fixed `--max-parallel`. On the 7.5 GB thinkpad three parallel test suites have thrashed into stall kills, gate timeouts and a `no_progress` halt. The only control is `--max-parallel 1` or `2`.
- Verifies are not separately limited: each verifying task counts toward `--max-parallel`, and each runs the full gate set cold.

## 13. Failure patterns seen in real runs (Nov 2026)

| Pattern | Status |
|---|---|
| Disk fills mid-run -> `disk_low` (5 of 11 Dragoon/Citadel halts in 4 days) | `clean` + `[clean]` exist on d074, not installed; shared `CARGO_TARGET_DIR` outside worktrees is not swept |
| `--continue` refuses after a chain of continuations | open bug, section 10 |
| Memory thrash with 3 parallel suites | open, no code |
| Orchestrator dies, run stays `running` | detected on d074 (`status` shows stale; `--continue` marks it) |
| Base commit already fails its gates | refused by base-gate preflight on d074 |
| A locked test pins a later task's stub | caught by `lint-spec` |
| Wrong `claude` or missing tool on PATH | preflight + `[env]` + `environment` halt |
| Rate limit burned attempts | fixed: refund and park |
| Agents and verify both run the full suite; identical trees re-verified | open: prompts should scope self-tests; runner never uses `--cache` |
| Worktree passes, clean export fails (untracked or built artifacts) | spec/prompt issue; check with a manual `gosplan verify` |
| Nobody restarts a halted run for hours | open: no supervisor, no notification |

## 14. Skills

- `skills/gosplan-spec/SKILL.md`: turns a spec document into `~/specs/OPERATION_<NAME>/` with prompts, sidecars, `sequence.txt` and `nightrunner.toml.example`. Rules: every task has `deps`; concurrent tasks have disjoint `scope`; test-adding tasks get `allow_new_protected`; tests never assert a stub's output; prompts inline facts and never say "see the spec"; run `--dry-run` and `lint-spec` at the end.
- `skills/gosplan-drive/SKILL.md`: preflight checklist, tmux launch, watch, debug (verdict.json, then stream.jsonl), resume/continue/unblock, ship.
- Debug order for a failed task: `gosplan status` `why:` block -> `runs/<run>/verify/<task>.<n>.<seq>/verdict.json` (`.failed_gates`) -> the gate log under `verify-logs/` -> `attempts/<task>.<n>.stream.jsonl` and `.stderr`. No verify dir means the attempt never reached the verifier.
