# gosplan: full context for a fresh session

Paste this into a new Claude session instead of reading the code. It describes gosplan on `main` after the December 2026 consolidation (sandbox, Nix flake, `supersedes_tests`, spec lint, `clean`, `unblock`) and OPERATION_TOUCHSTONE (merge and tip gates, the verify cache, prompt snapshots and `argv_sha256`, the credential park, `synchronous=FULL`, SLSA VSA consumer checks, `exact-set-pin` and scope-conflict lint, `gosplan stats`) and OPERATION_STAMINA, the night shift (parks, the answer wait and `gosplan unblock` on a live run, the worker's result file, verify slots and memory admission, peak memory of every gate command, notifications, the verify-only sockets and environment, the scope mount, verify cache v3). Module `github.com/MaxwellIsaacs/gosplan`; `go.mod` declares `go 1.26.0`, the minimum toolchain (the dev machine builds it with Go 1.27); about 30k lines of non-test Go. Deeper pages: `docs/gosplan-run.md`, `docs/night-shift.md`, `docs/sandbox.md`, `docs/gosplan-budget.md`, `docs/nix.md`, `docs/trust-until-d7.md`.

## 1. What it is

gosplan is a Go CLI that runs a spec of coding tasks unattended. It reads a spec directory, schedules tasks by declared dependency, starts one `claude -p` worker per task in its own git worktree, and accepts a task only when `gosplan verify` passes it in a clean export of the task's commits. Passed tasks are merged onto `gosplan/<run>/integration`. It never touches `main`, `master` or the checked-out branch; a human merges. It was formerly "nightrunner" (`nr`); the project config file is still called `nightrunner.toml`.

Build: `CGO_ENABLED=0 go build -o gosplan ./cmd/gosplan` (no cgo; `go test -race` needs gcc), or the flake (`nix build .#gosplan`, section 15). The unstamped version is `0.2.0-dev`; release and flake builds stamp it.

## 2. Packages

| Package | Job |
|---|---|
| `cmd/gosplan` | CLI dispatch (the `commands` map in `main.go`), one `cmd_*.go` per verb |
| `internal/runner` | assembles a run: options, preflight, continue/stale logic, the sandbox decision and profiles (`sandbox.go`), wiring (`runner.go` `Run`); the merge/tip gate runner (`gates.go`), the verify cache partition (`verifycache.go`), the prompt snapshot (`prompts.go`), the credential park (`credpark.go`), the base-aware lint and scope conflicts (`dryrun_lint.go`); the night-shift options (`night.go`: `NightOptions`, `nightConfig`), the notifier wiring (`notify.go`), answers and their live delivery (`answers.go`: `DeliverAnswer`), the verify-only sockets and environment and the scope mount (`sandbox.go`, `sandbox_wire.go`), base gates in the verify sandbox (`preflight_basegates.go`) |
| `internal/reconcile` | the loop and state machine (`reconcile.go`); merge and tip gates with bisection (`gates.go`); `ArgvSHA256` (`argv.go`); `memory.go` holds the in-memory copy and halts; `resume.go`; parks (`park.go`), the night-shift policy and the answer-wait rule (`night.go`: `NightConfig`, `BlockKind`, `AnswerWaitFor`), verify slots and memory admission (`admission.go`), the live answer inbox and answer parks (`answers.go`), the worker's result file (`result.go`) |
| `internal/state` | SQLite store (`synchronous=FULL`, refused otherwise), events outbox (reads `events.jsonl` once per process), state dir path; `park` events and open parks (`parks.go`), event counts (`events_count.go`) |
| `internal/spec`, `internal/speclint` | spec loader; lint for tests that pin a later task's stub, the advisory scope checks of `--dry-run`, `exact-set-pin` (`pins.go`) and scope conflicts and glob overlaps (`overlap.go`) |
| `internal/sandbox`, `internal/wsclone` | bubblewrap argv builder, probe, pasta/nft network, seccomp shim; the worker's own repository per attempt and the extraction of its commits |
| `internal/stubpin` | stub markers the verifier looks for in tests a task adds |
| `internal/verify`, `internal/verifyexec`, `internal/gitx` | the verifier, its subprocess wrapper, hardened git and clean export |
| `internal/wt` | worktrees, dependency merges, integration branch |
| `internal/driver`, `internal/streamjson` | worker process groups, stall kill, stream-json parsing |
| `internal/budget` (pure), `internal/budgetrt`, `internal/budgetlog`, `internal/window` | budget governor and usage-window observation |
| `internal/clean` | disk reclaim |
| `internal/notify` | the notifier: follows `events.jsonl`, writes `notify.jsonl` (`gosplan.notify/v1`), runs `--notify-cmd` |
| `internal/resources` | `MemAvailable` (`meminfo.go`); the `gosplan.peak/v1` record, its appender and reader, the nearest-rank quantile (`peaks.go`) |
| `internal/report`, `internal/attest`, `internal/mutation`, `internal/events` | status/report, baseline `metrics` and `gosplan stats` (`metrics.go`, `stats.go`), DSSE signing and the SLSA VSA consumer checks (`attest.Expect`), advisory gremlins, `events.jsonl` |
| `conformance/` | black-box suite with `fakeclaude` (a scripted stand-in for `claude`) |

Locked for agents (human-reviewed only, `nightrunner.toml` `[verify.locked]`): `internal/gitx`, `internal/events`, `internal/core`, `internal/attest`, `internal/state/schema.sql`, `internal/reconcile/{memory,resume}.go`, `internal/verify/config.go`, `internal/verify/verify.go`, `internal/wsclone`, `internal/sandbox/{net,seccomp*}.go`, `internal/state/schema_v2.sql`, `conformance/`, `testdata/golden`, `flake.nix`, `flake.lock`, `go.mod`, `go.sum`, `scripts/{ironclad,touchstone,stamina}-gate.sh`, and agent configuration anywhere in the tree.

## 3. Spec directory

```
<spec>/prompts/sequence.txt     required: tiers
<spec>/prompts/<id>.md          required for every id: the whole worker prompt
<spec>/prompts/<id>.task.toml   optional sidecar
<spec>/spec.md, README.md       for humans; gosplan reads neither
<project>/nightrunner.toml      gates and config, read from the BASE COMMIT, never the worktree
```

`sequence.txt` (`internal/spec/spec.go`, `ParseSequence`): `#` comments; lines are joined; `->` separates tiers; `||` separates tasks in a tier; parentheses are decoration. Example: `1.a -> (2.a || 2.b) -> 3.a`. Task id regex `^[0-9]+\.[a-z]+$`. Duplicates are an error.

Sidecar keys (`spec.go`, `ReadSidecar`); any other key is only a warning `unknown key`:

| Key | Meaning |
|---|---|
| `deps = ["1.a"]` | Exact dependencies; each must be in a strictly lower tier. If the key is absent, the task depends on the WHOLE previous tier. Always write it. |
| `scope = ["src/**"]` | Globs the task may change (verifier `scope` gate). Absent means unrestricted. |
| `allow_new_protected = true` | May ADD test files. Never allows editing or deleting existing ones. |
| `supersedes_tests = ["tests/x.py"]` | Protected test files (globs) this task may MODIFY. Never a delete, never a locked file. Every superseded change is recorded in the verdict and the report. |
| `class`, `prefer`, `max_turns` | Budget class (default `normal`), model preference (only with budget routing), per-task `--max-turns` |
| `effort = "high"` | adds `--effort <level>` after `--model` on every attempt; preflight refuses a `claude` whose `--help` lacks `--effort` |
| `answer_wait = "2h"` | this task's answer wait when it blocks (rule `task`; wins over `--answer-wait-kind` and `--answer-wait`) |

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

What the worker sees: gosplan's preamble (`internal/reconcile/prompt.go`), then the operator's answer if one was recorded, then on attempt 2+ "Previous attempt did not pass:" plus up to 4096 bytes of failure text, then `Task <id> (attempt <n>):` and the prompt file. Nothing else. `spec.md` is not in the worktree, so prompts must inline what matters. The preamble tells the worker: stay in scope, stage by name, never edit earlier tests, commit, and if the task cannot be done honestly end the final message with `GOSPLAN_BLOCKED: <reason>`. It also names `$GOSPLAN_RESULT_FILE` (the worker may write `{"schema":"gosplan.result/v1","status":"done"|"blocked"|"gave_up",...}` there; the file, when present and valid, decides instead of the final message) and says that in a sandboxed run files outside the scope's directories are read-only. There is no DONE.md or BLOCKED.md.

## 4. Run lifecycle

1. `gosplan run --spec S --project P`: load spec, open `<state>/gosplan.db`, resolve `--base` (default `HEAD`) to a SHA once.
2. Preflight (section 8). A refusal exits 2 and leaves no run row.
3. New run id `YYYYMMDD-HHMMSS-<4 hex>` (UTC), rows imported, `runs/<run>/lock` flocked for the life of the process.
   At import every task's prompt file is snapshotted into `runs/<run>/prompts/<sha256>.md` with `prompts/index.json` ({task: sha256}); workers get their prompt only from the snapshot, so a spec-dir edit mid-run changes nothing. A resume whose spec hash changed is refused naming each changed prompt.
4. Reconcile loop (`internal/reconcile/reconcile.go`). A work queue with keys `task/<id>` and `run`, 2 queue goroutines, re-poll every 2 s. Decisions read an in-memory copy; every DB transaction first checks the DB still matches it, else halt `state_tampered`.
5. Per task: `pending` -> (sandboxed runs with a token credential: the credential park, below) -> (a task with two or more deps: the **merge gate**, the `[verify]` commands on its merged base unless that tree is already green; red after `--merge-gate-reruns` reruns -> `blocked` with `merge_gate: ...`, no attempt) -> dispatch when all deps passed and fewer than `--max-parallel` (default 3) tasks are running or verifying -> worktree prepared at base = run base merged with dep heads -> worktree reset (`git reset --hard`, `git clean -fdx`) -> worker launched (the `launch` event carries `argv_sha256`; the argv is saved to `attempts/<task>.<n>.claude-argv.json`) -> on exit 0 with commits, `verifying` -> verdict.
6. When nothing is running or ready: descendants of failed/blocked tasks become `abandoned`; passed heads are merged in (tier, id) order onto `gosplan/<run>/integration` with `git merge-tree` plumbing; then the **tip gate** runs the `[verify]` commands on the tip. Red: binary search over the merge sequence for the first merge that turns it red, that task `blocked`, the branch moved back to the last green merge, halt `tip_gate`. The run ends `complete` or `halted`. Gate records: `runs/<run>/merge-gates/<tree>.json` and logs under `merge-gates/<tree>/<k>/`. Cost: one suite run per distinct non-green merged base and one at the tip. `--merge-gates off` disables both.
7. End: in-process replay self-check, `events.jsonl` flushed, `state.json` and `report.json` written, report printed. Exit 0 complete, 1 halted, 2 error or aborted (SIGINT/SIGTERM).

Worker command (built in `internal/runner/runner.go`; with the sandbox on it is wrapped in the sandbox argv, section 14):
`claude -p <prompt> --output-format stream-json --verbose --permission-mode bypassPermissions --session-id <uuid> --model <m> --max-turns <n>`
Model: `--model` (default `sonnet`) for attempt 1, `--retry-model` (default `opus`) after. Env: the orchestrator's environment minus `GOSPLAN_ATTEST*`/`NIGHTRUNNER_*`, plus `GOSPLAN_RUN`, `GOSPLAN_TASK`, `GOSPLAN_ATTEMPT`, `GOSPLAN_ATTEMPT_NONCE`, `GOSPLAN_RESULT_FILE` (`<state>/runs/<run>/results/<task>.<n>/result.json`, its directory made empty before the launch). Each worker is its own process group, killed with SIGKILL to the group; with the sandbox on it is also a PID namespace that dies with the attempt.

### Task states

`pending`, `running`, `verifying`, `passed`, `failed`, `blocked`, `abandoned` (`internal/core/core.go`).

| From -> to | When |
|---|---|
| pending -> running | deps passed, slot free, budget admits |
| running -> verifying | worker exited 0, head resolved, not blocked |
| running -> pending | retry (non-zero exit, stall, kill, no commit) with attempts left; also usage-limit park and environment park, both refunded |
| running -> blocked | the result file says `blocked`, or (no file) the worker's final message has `GOSPLAN_BLOCKED:`; or SAME_FAILURE breaker (enforce mode) |
| blocked -> pending | an answer delivered to the live run is applied (reason `answered: <id>`; attempts and verify errors reset) |
| verifying -> passed | verdict `pass` |
| verifying -> pending / failed | verdict `fail`: retry while `attempts_used < --max-attempts` (default 3), else `failed` |
| verifying -> blocked | 2 could-not-verify results in a row for the task |
| pending -> blocked | dependency heads do not merge ("merge conflict preparing worktree"); or lost/start_failed attempts reach max |
| pending -> abandoned | an ancestor is failed, blocked or abandoned |
| passed -> blocked | its head conflicts at integration |

`failed` and `abandoned` are terminal within a run; `blocked` is terminal once the run has ended (until then a live answer can move it back to `pending`). Only a continuation run retries them.

Attempt outcomes: `exited`, `stalled`, `killed`, `start_failed`, `lost`. Verdict results: `pass`, `fail`, `error`. Retry backoff `min(10s * 2^(n-1), 5m)`. Stall: no stdout line for `--stall-timeout` (5 m), extended by a stream `api_retry` delay up to `--stall-quiet-max` (15 m). A worker whose stream already ended in a success `result` line when the stall kill comes is recorded `stalled` but goes to verify, not retry. `--verify-timeout` 2 h wraps one whole verify.

Run states: `running`, `complete`, `halted`, `aborted`. `halted` and `complete` are ended for good; `aborted` and a crashed `running` can be resumed.

Credential park (sandbox on, `--sandbox-credential token`): before each dispatch the credential source is re-read; with no credential, or a `.credentials.json` token with less than `--sandbox-token-min-life` (30m) left, the task stays `pending` with no attempt row, the source is re-read every `--sandbox-credential-recheck` (1m, policy) and refreshed in the background, and the run resumes by itself. The fix for good: `claude setup-token`, then `export CLAUDE_CODE_OAUTH_TOKEN`.

Usage limit hit by a worker: the attempt is refunded, the task returns to `pending`, and every pending task gets `not_before` = the reset time. The run sleeps through the window by itself; it does not halt.

**Parks** (`internal/reconcile/park.go`, `docs/night-shift.md`): the run, or one task, starts nothing (or nothing of one class) and waits to resume by itself; a park never changes a task's status, charges no attempt, kills nothing. Kinds: `credential` and `usage_limit` (worker starts, held through `not_before`), `disk` (under `--disk-soft-floor`: workers, verifies, gates), `infrastructure` (a failed launch below `--infra-budget`: worker starts, for `min(--infra-backoff-base x 2^(k-1), --infra-backoff-cap)`), `verifier` (a could-not-verify result: verifies and gates, the same backoff), `memory` (admission refused a start), `answer` (a blocked task waiting for its answer). Each is a `park` event, `begin` once and `end` once; parks live in memory and a resumed run re-derives them. A `disk`, `memory` or `credential` park open for `--max-park` (12h) halts `parked_too_long`.

**The answer wait.** When nothing is running or ready and a task is `blocked`, the run stays `running` until each blocked task's deadline: the `events` table `ts` of its `task_state` event to `blocked` plus `reconcile.AnswerWaitFor` (sidecar `answer_wait`, rule `task`; `--answer-wait-kind`, `kind:<k>`; `--answer-wait` or `$GOSPLAN_ANSWER_WAIT`, `run`; else 12h, `default`). An `answer` park shows the wait. `failed` tasks, halts and a budget halt never wait; a wait of 0 is the old behaviour. `gosplan unblock` on the live run drops `inbox/new/<id>.json`; the reconciler applies it once per poll in one transaction (`blocked -> pending`, `answered: <id>`, the `answer` event `{id, sha256, forced}`, the park's `end`), writes `answers/<task>.json` with the `id`, and moves the file to `inbox/cur/` (or `inbox/rejected/` with `<id>.reason`).

**Admission** (`internal/reconcile/admission.go`): `--verify-slots` (1) bounds verifies plus merge and tip gate runs in flight; a task waiting for a slot holds no `--max-parallel` slot. Before a worker, verify or gate run starts, `MemAvailable - outstanding >= need + --mem-reserve` must hold; a verify's need is the largest `--mem-quantile` (0.9) quantile of its gates' recorded peaks in `<state>/resources/peaks.jsonl` (a worker's is 0; a gate with no history runs alone). A refusal begins a `memory` park; decisions go to `admission.jsonl`.

**The result file** (`internal/reconcile/result.go`): after an exit that is not usage-limited, not an environment failure and not a budget stop, `results/<task>.<n>/result.json` is read (no symlink, regular, at most 64 KiB): `blocked` blocks with `GOSPLAN_BLOCKED: <question>`, `gave_up` takes the retry path with `gave up: <reason>`, `done` lets exit code, commits and verify decide (a marker is then ignored). No file: the final message decides; the marker is accepted for one release. An invalid file is ignored with `gosplan run: task <id> attempt <n>: result file ignored: <why>`.

## 5. The verifier and its gates

`gosplan verify --project P --task ID --base SHA --head SHA [--scope GLOB]... [--allow-new-protected] [--supersedes-tests GLOB]... [--stub-pins-superseded GLOB]... [--stub-pins-editable GLOB]... [--sandbox-profile FILE] --json`. Exit 0 pass, 1 fail, 2 could not verify. The orchestrator runs it as a subprocess and never trusts anything in the worktree.

Gates in order (`internal/verify/verify.go`, `Run`):

| Gate | Fails when |
|---|---|
| `object_integrity` | fetch of base..head into a private bare repo fails its checks |
| `committed_work` | no commits beyond base, or no file changes |
| `locked_paths` | any change to a locked path |
| `protected_paths` | modify/delete of a protected path (a modify covered by the task's `supersedes_tests` passes and is recorded), an add without `allow_new_protected`, or an added test that asserts a stub marker (`not built yet`, `501`, `todo!(` ...) which no other task supersedes or has in scope |
| `scope` | a change outside the task's `scope` globs (skipped if no scope) |
| `commands_present` | no `[verify]` command configured |
| `clean_checkout` | export of head fails (symlinks and submodules are refused) |
| `cmd:test`, `cmd:lint`, `cmd:build`, `cmd:custom[i]` | exit != 0, timeout, or could not start |

Commands run with `bash -c` in a fresh export of head (no `.git`), fresh empty `HOME`, env only `PATH`, `HOME`, `LANG`, `TERM=dumb` and git-neutralising vars (plus, sandboxed, the `--sandbox-verify-env` names). Every gate command leaves one `gosplan.peak/v1` line (peak memory: `rusage`, a lower bound, or `cgroup` inside a systemd scope gosplan made) in `peaks.jsonl` beside its log. With the sandbox on each command runs inside bubblewrap with an export and home of its own, and locked and protected paths bound read-only. Consequences that have bitten real runs: toolchain caches start cold every verify; anything that works only because of an untracked file or a built `dist/` in the worktree fails here; a gate program missing from PATH exits 127.

Verdict JSON: `task, base, head, tree_sha, scope_unrestricted, cache_hit, gates[{name,status,detail,duration_ms}], commands[...], result ("pass"|"fail"), failed_gates[], superseded[{status,path,insertions,deletions}]`. Stored at `runs/<run>/verify/<task>.<attempt>.<seq>/verdict.json`; gate logs at `runs/<run>/verify-logs/<task>/<attempt>/<seq>/<task>.<gate>.log`.

The verify cache (`verify --cache DIR`): `gosplan run` passes `--cache <state>/verify-cache/<partition>/` when `--verify-cache` is on (`auto`, the default, = on exactly when `--sandbox on`; `internal/runner/verifycache.go`). Key: the tree, the gate commands with their timeouts, the locked, protected and scope globs and `verify.CacheVersion`, inside a partition (a `gosplan.verify-cache/v3` document) hashing the gosplan binary (`gosplan_sha256`), the shim binary (`shim_sha256`: the orchestrator that is the sandbox shim), the gate PATH with each entry's resolved directory and mtime, and the normalised verify sandbox profile. Only passes are cached, and only the `clean_checkout` and `cmd:*` gates; the history gates always run. Merge and tip gate runs use it too, except a run that went green only on a rerun. A resume's re-verification never does (it is the tamper check). What a hit trusts: with the sandbox on, nothing a worker or gate command can write (the state dir is outside their view); with `--sandbox off --verify-cache on`, the workers, which run as your uid and can write the cache, unchecked by `state_tampered` (it covers the DB and the log). Hence `auto` is off without the sandbox; an earlier unsandboxed run's workers could also have planted entries for later sandboxed runs on the same state dir. A toolchain a gate fetches at run time, or a library upgraded outside the PATH directories, is not in the key: `--verify-cache off` once, or delete the cache dir.

Mutation (`--mutation advisory`, default) runs `gremlins` after a pass and only records a number. Attestation (`--attest-key`) signs verdicts as an in-toto statement with an SLSA VSA predicate in a DSSE/ed25519 envelope. Neither decides anything. `gosplan verify-attestation` checks the VSA consumer steps: signature, predicate type, `--tree` (subject), `--verifier` (default `https://gosplan.local/gosplan-verify`), `--resource-uri` (when given), `verificationResult` PASSED (`--allow-failed` to inspect a FAILED one), every repeatable `--level` in `verifiedLevels`. Exit 0 ok, 1 invalid or any unmet expectation (`REJECTED:` lines), 2 usage; `--json` is always one object with `ok` and `failures`.

Trust: the sandbox is on by default (section 14). With `--sandbox off` workers run with the orchestrator's whole view; `docs/trust-until-d7.md` lists what is then defended, detected and open.

## 6. State directory

Path: `$XDG_STATE_HOME` (or `~/.local/state`) + `/gosplan/<basename(project)>-<first 12 hex of sha256(abs project path)>` (`internal/state/statedir.go`). `--state-dir` overrides.

```
<state>/gosplan.db                      SQLite, WAL, synchronous=FULL (refused otherwise), one writer, BEGIN IMMEDIATE
<state>/budget.toml                     optional, operator-written
<state>/preflight/base-gates-<key>.json base-gate pass cache
<state>/verify-cache/<partition>/       verify cache (passes only; written only when --verify-cache is on)
<state>/worktrees/<run>/<task>/         task worktree, branch gosplan/<run>/<task>
<state>/runs/<run>/lock                 flock held by the live orchestrator
<state>/runs/<run>/events.jsonl         append-only event log
<state>/runs/<run>/state.json           {task: status}
<state>/runs/<run>/report.json          run report (schema gosplan.run-report/v1)
<state>/runs/<run>/subset.json          continuation runs only: on_run, only, base, recorded_base
<state>/runs/<run>/answers/<task>.json  gosplan unblock answers (one applied on the live run carries "id")
<state>/runs/<run>/inbox/{tmp,new,cur,rejected}/<id>.json   answers delivered to a live run
<state>/runs/<run>/results/<task>.<n>/result.json            the worker's result file (gosplan.result/v1)
<state>/runs/<run>/notify.jsonl         notifications (gosplan.notify/v1)
<state>/runs/<run>/admission.jsonl      memory admission decisions (gosplan.admission/v1)
<state>/resources/peaks.jsonl           the project's gate peak history (gosplan.peak/v1); per-command lines also beside each gate log
<state>/runs/<run>/budget.jsonl         budget decisions
<state>/runs/<run>/sandbox.json         the sandbox decision of the run
<state>/runs/<run>/attempts/<task>.<n>.{stream.jsonl,stderr,argv.json}
<state>/runs/<run>/attempts/<task>.<n>.claude-argv.json   the claude argv argv_sha256 hashes (0600)
<state>/runs/<run>/prompts/index.json, prompts/<sha256>.md the prompt snapshot (0600)
<state>/runs/<run>/merge-gates/<tree>.json, merge-gates/<tree>/<k>/   merge and tip gate records and logs
<state>/runs/<run>/verify/..., verify-logs/..., attest/..., mutation/...
```

`synchronous=FULL` closes a false `state_tampered` on resume after a power loss (with `NORMAL`, WAL could drop the last commits while the fsynced `events.jsonl` kept their events). That is asserted by the pragma and the open-time refusal, not tested: a power-loss test needs a VM or dm-flakey.

SQLite tables (schema v2, `internal/state/schema.sql`, `schema_v2.sql`): `specs`, `runs` (id, project, base_sha, status, started_at, finished_at, integration_branch, integration_sha), `tasks` (run_id, id, tier, status, scope_json, allow_new_protected, not_before, base_sha, branch, worktree, head_sha, attempts_used, verify_errors, last_failure, blocked_reason), `task_deps`, `attempts` (n, session_id, model, outcome, exit_code, num_turns, duration_ms, cost_usd_estimate, usage_json, head_sha, verdict_result, verdict_json, failed_gates_json, mutation_json), `leases` (owner, pid, pgid, nonce, start_time, heartbeat_at), `events` (outbox), `window_observations`, and budget tables `budget_tasks`, `budget_runs`, `budget_reservations`, `budget_parks`, `budget_breakers`, `budget_events`. The DB stores no orchestrator pid; liveness is the run lock.

Events (`events.jsonl`, envelope `v, seq, ts, run, task, type, data`): `run_started` (a continuation also records `on_run` and `on_run_base`), `task_state` (from, to, reason), `launch` (with `argv_sha256`: sha256 of the claude argv's elements joined by NUL bytes, recomputable from `claude-argv.json`), `attempt_result`, `gate`, `verdict`, `blocker`, `park` (kind, state `begin`|`end`, reason, until, recheck_seconds, rule), `answer` (id, sha256, forced), `run_finished` (status, reason). The halt reason lives in the last `run_finished`. On resume the log is replayed and must match the DB.

## 7. CLI

| Verb | Use |
|---|---|
| `run` | launch, resume (`--run`), continue (`--continue`, `--on-run --only`), `--dry-run` |
| `status [--project P\|--state-dir D] [--run ID] [--json] [--write-report]` | read-only; newest run by default; prints a `why:` block for a non-complete run |
| `stats [--project P\|--state-dir D] [--json]` | read-only; the baseline `metrics` of every run and their `total` (rates recomputed from summed numerators and denominators); same keys as `report.json`'s `metrics` |
| `unblock --project P --run ID --task T (--answer TEXT \| --answer-file F\|-) [--force]` | on a `running` run: deliver the answer to a blocked task (`delivered to run <R> for <T> (<id>)`; applied in place, no `--continue`); on an ended run: record it for a blocked or failed task for the next `--continue`. Either way it refuses an answer naming paths the task's gates would reject, unless `--force` |
| `lint-spec --spec S [--project P [--base REF]] [--on-run RUN]` | exit 1 on findings; with `--project`, scope conflicts are findings and `exact-set-pin` prints advisory `lint:` lines |
| `clean [--project P] [--yes] [--caches-only] [--older-than 7d] [--run ID] [--into REF]` | dry run unless `--yes` |
| `verify`, `replay --log F [--state F --check]` | verifier; fold an event log |
| `budget`, `budget explain TASK`, `budget calibrate` | budget views, all read-only |
| `keygen`, `attest`, `verify-attestation [--tree T] [--verifier ID] [--resource-uri U] [--level L]... [--allow-failed] [--json]`, `version` | signing and its SLSA VSA check (section 5); an unstamped build prints `0.2.0-dev` |
| `sandbox-exec` | internal: the seccomp shim `gosplan run` puts inside the sandbox |

`run` flags (defaults): `--spec`, `--project`, `--state-dir`, `--base HEAD`, `--run`, `--continue`, `--on-run`, `--only`, `--dry-run`, `--max-parallel 3`, `--max-attempts 3`, `--model sonnet`, `--retry-model opus`, `--max-turns 200`, `--stall-timeout 5m`, `--stall-quiet-max 15m`, `--retry-base 10s`, `--verify-timeout 2h`, `--max-verify-errors 3`, `--min-free-disk 3G`, `--skip-preflight`, `--skip-base-gates`, `--claude claude`, `--gosplan-bin`, `--usage-probe true`, `--mutation advisory`, `--gremlins`, `--attest-key`, `--require-attest`, `--budget off|observe|enforce`, `--budget-config`, `--deadline HH:MM|RFC3339`, `--cap-window POOL=FRACTION`, `--cap-usd-estimate`, `--merge-gates on|off` (on), `--merge-gate-reruns 1` (policy, no observed basis), `--verify-cache auto|on|off` (auto), the night-shift flags `--verify-slots 1`, `--mem-reserve 1G` (`$GOSPLAN_MEM_RESERVE`), `--mem-quantile 0.9`, `--progress-timeout 2m`, `--disk-soft-floor` (twice `--min-free-disk`), `--infra-backoff-base 10s`, `--infra-backoff-cap 5m`, `--infra-budget 10`, `--max-park 12h`, `--answer-wait 12h` (`$GOSPLAN_ANSWER_WAIT`), `--answer-wait-kind KIND=D`, `--notify-cmd`, `--notify-after 10m`, `--notify-timeout 30s` (all policy; `docs/night-shift.md`), `$GOSPLAN_MIN_FREE_DISK` for `--min-free-disk`'s default, and the sandbox flags of section 14 (including `--sandbox-credential-recheck 1m`, policy). A zero or negative number silently becomes the default (so `--max-parallel 0` is 3), except `--merge-gate-reruns`, where 0 means no rerun and a negative value is refused.

Usual launch (from the gosplan-drive skill):
```
tmux new-session -d -s gosplan-<op> "cd <proj> && gosplan run --spec <spec> --project <proj> --base <ref> \
  --max-parallel 3 2>&1 | tee -a ~/<op>.log; echo GOSPLAN_EXIT=\${PIPESTATUS[0]} | tee -a ~/<op>.log; exec bash"
```

## 8. Preflight

Runs before a new run is created; any FAIL refuses the launch (exit 2). `--skip-preflight` skips all of it. Order (`internal/runner/preflight.go`, `Preflight`). With the sandbox on, the sandbox probe runs first and a sandbox that cannot start refuses the run (`sandbox unavailable: <reason>`):

1. `claude` on PATH, `--version` looks like Claude Code, `--help` lists the flags gosplan passes, and `--effort` when a sidecar sets `effort`.
2. `nightrunner.toml` loads at base.
3. The first program of each `[verify]` command is on PATH (else every verify would exit 127).
4. Disk: FAIL if free < floor (`--min-free-disk`, 3 GiB), or free < `min(max-parallel, tasks) x largest build cache seen under <state>/worktrees`. WARNING under twice the floor. Measured on the state dir (scaled) and the project (floor only). A build dir outside the worktrees (a shared `CARGO_TARGET_DIR`) is invisible to this.
5. Stale runs: notes any `running` row with no live orchestrator.
6. Spec lint (same as `lint-spec`): any finding is a FAIL. Then **scope conflicts** (not on resume): two tasks with no dependency path whose scopes both cover a file of the base tree that both may change, or both list the same literal path, not in it, that both may add, refuse the run (a locked path, or a protected one outside a task's `supersedes_tests`/`allow_new_protected`, counts for neither) (`scope conflict: tasks 1.a (...) and 1.b (...) can run at the same time and both cover ...`). Tasks without a scope are not considered. Override: `--skip-preflight` (or add a dependency / split the scopes). Then the advisory `exact-set-pin` lint (`gosplan run: lint:` lines on stderr and report notes, never a refusal; not on resume).
7. Base gates: every `[verify]` command is run once at the base commit in a clean export; with `--sandbox on` inside the verify sandbox (the run's verify profile; the cache key adds the sandbox mode and the profile; a failure line ends ` (in the verify sandbox)`), with `--sandbox off` outside it. FAIL on non-zero exit or if it took longer than its timeout; WARNING above 2/3 of the timeout. Passes are cached per (base tree, commands, timeouts, PATH). Costs one full suite run on a new base. Greenfield bases that cannot pass need `--skip-base-gates`. Not re-run on `--run` resume.

`--dry-run` validates the spec and prints tasks, ready waves and advisory `lint:` lines (a prompt path outside `scope`, a scope reaching tests without `allow_new_protected`, `DONE.md`/`TESTS.md` in a prompt, a scope entry shared by concurrent tasks, a literal scope entry matched by a concurrent task's glob); with `--project` it also runs the preflight (scope conflicts included) and prints the advisory `lint: exact-set-pin` lines, prints the sandbox profile, and writes nothing. It exits 0 even when preflight problems are printed, so read the text for `FAIL:`.

Spec lint rules (`internal/speclint`): `test-asserts-stub` (a task's prompt asks for a test of placeholder behaviour that a later task replaces; the test becomes protected and the later task cannot change it), `stub-names-owner`, `base-test-asserts-stub` (same thing found in protected test files at base; not reported when the owning task's `supersedes_tests` covers the file). Silence a reviewed pair with `<!-- gosplan-lint: allow stub-owner 3.a -->` in the writer's prompt. Advisory, base-aware: `exact-set-pin` (a protected test asserts a collection equals an exact literal list whose elements are tokens of a file family, such as `migrations/502_*.sql`, `503_*.sql`, and a task names a new member of that family). Known gaps: an exact-set pin of an in-code enum with no file family is not caught, nor a prompt that names the new member without a path.

## 9. Halt reasons

The reason is the first word of the `run_finished` reason; `gosplan status` shows it under `why:`.

| Reason | Cause | What to do |
|---|---|---|
| `not passed: <id> (<status>), ...` | normal end with failed/blocked/abandoned tasks | read `why:`, fix or `unblock`, `--continue` |
| `disk_low` | free space under `--min-free-disk` on state dir or project (checked every poll) | free space (`gosplan clean --yes --caches-only`), `--continue` |
| `environment` | a gate or worker exited 126/127, or claude rejected flags; attempt refunded | fix PATH / `[env]`, `--continue` |
| `integration_conflict` | a passed head does not merge; that task becomes `blocked` | fix overlap (scopes), `--continue` |
| `integration_failed` | git error while integrating | fix repo, `--continue` |
| `infrastructure` | `--infra-budget` (10) launches in a row never started or were lost; each one before it parked worker starts for a backoff | fix claude/host, `--continue` |
| `verifier_error` | 3 could-not-verify results in a row; each one before it parked verifies for a backoff | read verify stderr, `--continue` |
| `no_progress` | a task stuck `--progress-timeout` (2m) with nothing running, verifying, waiting or parked (a refused admission, a verify slot wait and a blocked task waiting for its answer are not stuck) | usually host overload; `--continue` with lower `--max-parallel` |
| `parked_too_long` | a `disk`, `memory` or `credential` park open for `--max-park` (12h) | fix the condition (space, memory, credential), `--continue` |
| `state_locked` / `state_write_failed` | DB locked over 1 min / writes failing (often a full disk) | fix cause, `--continue` |
| `tip_gate` | the integration tip fails the `[verify]` gates; bisection blocked the first merge that turns it red and moved the branch back to the last green merge (or the run base itself is red) | read `runs/<run>/merge-gates/`; fix the interaction between the culprit and the earlier merges, `--continue` |
| `state_tampered` / `state_inconsistent` | DB, log or branch differ from what the orchestrator wrote | understand it first |
| `deadline`, `cap:usd_estimate`, `cap:window:<pool>` | budget run flags | `--continue` later or with a higher cap |
| `orchestrator_dead` | written by the next `--continue` when a `running` run has no live orchestrator | nothing; it is bookkeeping |

A run aborted by SIGINT/SIGTERM is `aborted` (reason `context cancelled`), not halted. After an abort or a halt the reconciler kills what still holds this run's attempt nonces.

Park kinds (not halts; `gosplan status` shows `parked: <kind>[ (<task>)]: <reason>`): `credential`, `usage_limit`, `disk`, `infrastructure`, `verifier`, `memory`, `answer`.

Not a halt: a task whose merged base fails the merge gate is `blocked` with `blocked_reason` `merge_gate: base of <task> merging <deps> (...) fails cmd:<gate> in N run(s); log: ...`; the run goes on and ends `not passed: ...`. The fault is in its dependencies' combination: fix it there and `--continue`.

## 10. Resume vs continue: the exact procedure

- **Resume** = same run id: `gosplan run --spec S --project P --run ID`. Only for a run that is still `running` in the DB (orchestrator crashed) or `aborted`. Spec hash must be unchanged. Orphan workers are killed, their attempts end `lost`, every passed task is re-verified by SHA. On a `halted` or `complete` run, `--run` only re-prints the report.
- **Continue** = new run id built on an ended run's passed work: `--continue R` (all not-passed tasks) or `--on-run R --only A,B` (chosen tasks). R is never modified.

Runbook for a halted run:

1. `gosplan status --project P` (newest run) or `--run R`. Read `why:`. It prints the continue command and, for blocked tasks, the unblock command.
2. If the header says `running (stale: orchestrator gone ...)`: use `--run R` if you want the same run resumed, or go on; `--continue R` first marks it `halted (orchestrator_dead)` and reaps its workers.
3. Fix the cause (section 9 table). Check disk: `df -h ~`.
4. Optional, BEFORE continuing: `gosplan unblock --project P --run R --task T --answer "..."`. (A run that is still `running` takes the answer in place, without a continuation.) Answers are copied into the new run only when it is created, and are put in every attempt's prompt.
5. Optional: if the base itself needs a human fix (a locked or protected test no task may edit), commit it on top of R's recorded base and pass `--base <commit>`. It must descend from R's base (R's integration tip, or R's base plus its passed heads), else it is refused. When a task should own the test instead, give it `supersedes_tests`.
6. Optional check: `gosplan run --spec S --project P --continue R --dry-run`.
7. `gosplan run --spec S --project P --continue R [--max-parallel N] [--min-free-disk 6G]` in tmux. `--continue` forbids `--only` and `--run`. A new run id and a new integration branch `gosplan/<new>/integration` are created; preflight runs again, including base gates on the continuation base.
8. If the continuation's orchestrator crashes, resume IT with `--run <new>`.

Which base: R's `integration_sha` if R integrated; otherwise R's base with R's passed heads merged in. Which tasks: every task not `passed` (with a head) in R, written to `subset.json` as `only`.

A continuation can itself be continued: the passed set walks the `subset.json` chain, so tasks that passed in an earlier run of the chain count as passed.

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
- With the sandbox on, `--sandbox-memory-max` and `--sandbox-tasks-max` bound each launch through a systemd scope; they are unset by default.
- `[clean] sweep_caches_on_pass`: deletes a passed task's build caches (`node_modules`, `target` with a sibling `Cargo.toml`, `.next`, `__pycache__` and similar; never a dir holding tracked files).
- Worktrees are never removed during a run. `gosplan clean` removes worktrees of merged or passed tasks of ended runs, caches, and stale temp exports; it never touches a live run, branches, `gosplan.db` or `runs/`.
- **Disk soft floor** `--disk-soft-floor` (default twice `--min-free-disk`): below it the run starts nothing and waits as a `disk` park; it resumes by itself once free space is back at the floor.
- **Memory admission** (`docs/night-shift.md`): `MemAvailable` from `/proc/meminfo` is read before each worker, verify and gate start; a start is admitted when `MemAvailable - outstanding >= need + --mem-reserve`, else a `memory` park. Needs come from the recorded gate peaks (`<state>/resources/peaks.jsonl`, `--mem-quantile`); workers count 0 (not measured); a gate with no recorded peak runs alone. `rusage` peaks are lower bounds; two orchestrators on one host do not see each other's starts.
- **Verify slots** `--verify-slots` (1): verifies plus merge and tip gate runs in flight; a task waiting for one holds no `--max-parallel` slot, and a verify starts on a free verify slot without a `--max-parallel` slot, so workers plus verifies can briefly reach `--max-parallel` + `--verify-slots` (`--max-parallel` is checked only at worker dispatch). Each verify still runs the full gate set cold.

## 13. Failure patterns seen in real runs (Nov 2026)

| Pattern | Status |
|---|---|
| Disk fills mid-run -> `disk_low` | `gosplan clean` and `[clean]`; a shared build dir outside the worktrees is not swept |
| `--continue` refuses after a chain of continuations | fixed: the passed set walks the chain |
| Orchestrator dies, run stays `running` | detected (`status` shows stale; `--continue` marks it halted) |
| Base commit already fails its gates | refused by the base-gate preflight |
| A protected test pins a later task's stub | caught by `lint-spec` at the base and in prompts, and at verify when a task adds one; `supersedes_tests` when the later task should own the test |
| Worker finished, then sat silent on a background wait | goes to verify instead of a retry |
| A flaky test on resume re-verify | a failure of only `cmd:*` gates is rerun twice before `state_tampered` |
| Wrong `claude` or missing tool on PATH | preflight + `[env]` + `environment` halt |
| Rate limit burned attempts | fixed: refund and park |
| Agents and verify both run the full suite; identical trees re-verified | partly closed: the verify cache (on with the sandbox) reuses passing verifies and gate runs by tree across runs; prompts should still scope self-tests |
| Two passing tasks whose merge is red (a red merged base) | merge gate: the dependent task is blocked before any attempt is spent |
| Passed tasks that integrate cleanly but break the suite together (a red tip) | tip gate: bisected to the breaking merge, branch moved to the last green merge, halt `tip_gate` |
| A protected test pins an exact set a later task grows (MATERIA: `vec![502, 503]` vs migration 601) | advisory `exact-set-pin` lint at preflight and `lint-spec --project`; in-code enum pins are not caught |
| Prompt drift: a prompt edited mid-run, so attempts of one run got different text | prompts are dispatched from the run's snapshot; a resume names the changed prompt; `argv_sha256` ties each launch to its argv |
| Two concurrent tasks scoped over the same existing file | refused at preflight (`scope conflict:`) |
| Operator token expires mid-run and burns attempts as start failures | credential park: attempts wait, none spent |
| Worktree passes, clean export fails (untracked or built artifacts) | spec/prompt issue; check with a manual `gosplan verify` |
| Memory thrash with parallel suites | memory admission and `--verify-slots 1` (STAMINA) |
| Nobody restarts a halted run for hours | notifications (`notify.jsonl`, `--notify-cmd`); a blocked task waits for its answer on the live run; parks wait out disk, credential, infrastructure and verifier trouble |
| 19 thinkpad runs since 2026-11-28: 6 complete, 8 `not passed`, 2 `disk_low`, 1 `no_progress`, 2 aborted | OPERATION_STAMINA's target: the 8 `not passed` mostly ended because one task blocked and everything after it was abandoned (now: the answer wait); `disk_low` (now: the soft floor park); `no_progress` (now: parks and admission are not stuck) |

## 14. Sandbox

On by default, fails closed: `--sandbox on|off` (default `on`; `GOSPLAN_SANDBOX=on|off` sets it when the flag is absent). If it cannot start, `gosplan run` refuses to start. `--sandbox off` prints `gosplan run: unsandboxed: ...` and is recorded in `sandbox.json` and the report. Full description: `docs/sandbox.md`.

- What runs inside bubblewrap: the `claude` worker, the extraction of its commits, every verify command, and mutation runs. Four profiles (worker, extract, verify, mutation), one argv builder (`internal/sandbox`).
- View: an allowlist. The system roots and an `/etc` subset read-only, the worker's own workspace and an empty home, the project's object store read-only (worker and extract only). Not in the view: the state dir, the spec dir, the operator's home, other tasks' workspaces, the attest key. `--sandbox-ro PATH` / `--sandbox-rw PATH` add paths (a toolchain under `~` needs `--sandbox-ro`); exposing a protected path or a socket directory is refused.
- Workspace: each attempt gets a repository of its own (`internal/wsclone`), not a worktree of the project. Commits come back as a bundle extracted in a sandbox and fetched with fsck; the orchestrator never runs git in a directory a worker wrote.
- Credential: exactly one inference credential (`--sandbox-credential token|none`): `CLAUDE_CODE_OAUTH_TOKEN` from the environment (`claude setup-token`), or a credentials-file token that must be valid for `--sandbox-token-min-life` (30m; when it is not, new attempts park, section 4). Nothing secret is in argv or the state dir. `--sandbox-env NAME` passes other variables.
- Network: `--sandbox-net auto|pasta|none|host` (default `auto`, which never falls back to host). pasta gives NAT to the internet with host loopback, host addresses and private ranges dropped by an nft ruleset; `--sandbox-net-deny CIDR` adds more. `--sandbox-verify-net same|pasta|none|host` for verify and mutation.
- Limits and kill: a PID namespace per launch, so everything dies with the attempt, `setsid()` included; optional systemd scope limits (`--sandbox-memory-max`, `--sandbox-tasks-max`).
- Tools: `bwrap`, and for the pasta network `pasta` and `nft`; `systemd-run` for limits. Paths via `--sandbox-bwrap`, `--sandbox-pasta`, `--sandbox-nft`, `--sandbox-systemd-run`.
- Verify-only sockets and environment: `--sandbox-verify-socket PATH` (a unix socket bound read-write into the verify and mutation profiles only, never a worker's or the extract profile) and `--sandbox-verify-env NAME` (passed to sandboxed verify and mutation commands only). Gosplan's own gate needs the user bus and the Nix daemon socket: that is a self-verify mode (a worker-written test can reach the host when verify runs it), recorded in `sandbox.json` (`verify_sockets`, `verify_env`, names only).
- Scope mount: a scoped worker's workspace is read-only except `.git` and its scope's directories (a write elsewhere: `Read-only file system`); its result directory is the one writable state-dir path in its view.
- `/etc` recheck: `/etc` candidate directories that held no socket at run start are walked again at each launch; one that now holds a socket is left out of that launch.
- Verify cache v3: the partition hashes the shim binary (`shim_sha256`) beside the gosplan binary.
- Still open with the sandbox on (`docs/sandbox.md`, "Still open"): the inference credential in the worker's environment, exfiltration over the allowed internet, reading every object of the project store, the kernel.

## 15. Nix

`flake.nix` at the repo root (`x86_64-linux`): packages `gosplan` (wrapped, with one pinned `claude`) and `gosplan-canary`, an overlay, a dev shell, a NixOS module (`programs.gosplan`), and checks (`build`, `static`, `vet`, `pin`, `module-eval`, `test`). `GOSPLAN_CLAUDE` and `GOSPLAN_BUDGET_CONFIG` are the seams the wrapper sets; neither reaches a worker's environment. `gosplan version --json` prints the version and which `claude` it resolves. See `docs/nix.md`.

## 16. Skills

- `skills/gosplan-spec/SKILL.md`: turns a spec document into a spec directory with prompts, sidecars, `sequence.txt` and `nightrunner.toml.example`. Rules: every task has `deps`; concurrent tasks have disjoint `scope`; test-adding tasks get `allow_new_protected`; tests never assert a stub's output (or the replacing task declares `supersedes_tests`); prompts inline facts and never say "see the spec"; run `--dry-run` and `lint-spec` at the end.
- `skills/gosplan-drive/SKILL.md`: preflight checklist, tmux launch, watch, debug (verdict.json, then stream.jsonl), resume/continue/unblock, ship.
- Debug order for a failed task: `gosplan status` `why:` block -> `runs/<run>/verify/<task>.<n>.<seq>/verdict.json` (`.failed_gates`) -> the gate log under `verify-logs/` -> `attempts/<task>.<n>.stream.jsonl` and `.stderr`. No verify dir means the attempt never reached the verifier.
