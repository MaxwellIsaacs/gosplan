# Clause index (OPERATION_CONFORMANCE)

PROTECTED. Max reviews every change by hand. A byte-identical copy lives at
`conformance/clauses.md` on branch `conformance/spec`; `conformance/run.sh`
fails if the two differ.

Every conformance test names one or more clauses with a header line
`// Clause: <file>#<id>` in its doc comment. The meta-check
(`conformance/meta_test.go`) fails if a test has no such line, or names an
id that is not a row of the tables below. A clause id is the first column of
a table row. `<file>` is the contract file the clause is quoted from:

| short name | file |
|---|---|
| `00-event-schema.md` | `~/specs/nightrunner-go/m1/00-event-schema.md` |
| `01-verify-contract.md` | `~/specs/nightrunner-go/m1/01-verify-contract.md` (rev 4) |
| `02-protected-config.md` | `~/specs/nightrunner-go/m1/02-protected-config.md` |
| `events-writer` | M1 writer guarantees documented in `internal/events/events.go` package and `Log` docs (commits 713e785, fa9a6b1) |
| `OPERATION_DYNAMO/spec.md` | `~/specs/OPERATION_DYNAMO/spec.md` (and its task 5.a / 4.a / 4.c CLI shapes) |
| `OPERATION_VITTLES/spec.md` | `~/specs/OPERATION_VITTLES/spec.md` (budget: pools, admission, breakers, surfaces) |
| `OPERATION_BODYGUARD/spec.md` | `~/specs/OPERATION_BODYGUARD/spec.md` (D7a: worker sandbox, workspace as a repository of its own) |
| `OPERATION_IRONCLAD/spec.md` | `~/specs/OPERATION_IRONCLAD/spec.md` (D7a + D7b + D7c: the complete sandbox, default on, verify commands sandboxed) |
| `OPERATION_TOUCHSTONE/spec.md` | `~/specs/OPERATION_TOUCHSTONE/spec.md` (Gosplan phase 1, the integrity core: durable state, attestation expectations, sandbox /etc, plan lint, merge and tip gates, prompt snapshot and argv hash, baseline metrics, the tamper demo) |
| `docs/gosplan-run.md` | `docs/gosplan-run.md` in this repo (fix/stub-pinning: `supersedes_tests`, stub pins at verify, `--continue --base`, the `unblock` gate check, `gosplan clean`) |

Kind: **G** = green now (M1, DYNAMO or VITTLES implements it), **R** = red by design (a later operation builds it). DYNAMO's clauses went G at a5d0e0a, OPERATION_VITTLES's and the amended DY-SQLITE-WAL at e67a773; the 10 OPERATION_BODYGUARD clauses and the 17 OPERATION_IRONCLAD clauses went G when IRONCLAD's integration branch (7d6341a) was merged into main in the 2026-12 consolidation. The 22 OPERATION_TOUCHSTONE clauses went G when TOUCHSTONE's integration branch (d8acd44) and its review fixes were merged into main on 2026-12-08.

## Event log (M1)

| clause | kind | statement | source |
|---|---|---|---|
| `00-event-schema.md#EV-ENVELOPE` | G | Every line is one JSON object with `v`=1, `seq`, `ts` (RFC 3339 UTC), `run`, `task` (empty for run-level), `type`, `data` (object). | Envelope |
| `00-event-schema.md#EV-SEQ` | G | `seq` is per file, starts at 1 and is strictly increasing with no gaps, including across separate writers appending to one file. | Envelope |
| `00-event-schema.md#EV-WRITER-ORDER` | G | `gosplan verify --log` writes, in order: `launch` (only with `--task-base` or `--attempt`; only `attempt` and `base_sha` filled), one `gate` per gate in gate order, one `verdict`. | Writer |
| `00-event-schema.md#EV-WRITER-RUNID` | G | `--run ID` sets the envelope `run`. | Writer |
| `00-event-schema.md#EV-WRITER-NOLOG` | G | No `--log` flag, no log file. `--run`/`--task-base`/`--attempt` without `--log` is a usage error (exit 2). | Writer |
| `00-event-schema.md#EV-WRITER-INFRA` | G | An infrastructure error (exit 2) writes no `gate` or `verdict`. | Writer |
| `00-event-schema.md#EV-VERDICT-ONCE` | G | One `verdict` per verification, cache hit included, with `cache_hit: true`. | Types |
| `00-event-schema.md#EV-REPLAY` | G | `gosplan replay --check` exits 0 when replayed `task_state` statuses equal `state.json`, 1 on mismatch and prints the first differing task. | Replay contract |
| `00-event-schema.md#EV-VALIDATE` | G | Reading a log rejects unknown `v`, non-monotonic `seq`, unknown `type`, a `task_state` whose `from` is not the prior `to`, and `verdict.result=pass` with non-empty `failed_gates`. | Validation |
| `events-writer#EV-FLOCK` | G | Each append holds an exclusive `flock` on the log file and takes seq from the file, so concurrent writers (several `gosplan verify --log`, or any process holding the lock) never interleave or duplicate a seq; a writer waits while another holds the lock. | events.go `Log` doc |
| `events-writer#EV-TORN` | G | An unterminated last line (torn write) is moved to `<log>.torn-<unix-ts>`, the log is truncated to its last newline with a warning on stderr, and appending continues with the next seq. | events.go `quarantineTornTail` doc |
| `events-writer#EV-BADLINE` | G | A complete (newline-terminated) but invalid line is not repaired: the writer refuses the log (`gosplan verify --log` exits 2) and leaves the file unchanged. | events.go `quarantineTornTail` doc |

## Verifier (M1, contract rev 4)

| clause | kind | statement | source |
|---|---|---|---|
| `01-verify-contract.md#VC-REFS` | G | `--base`/`--head` must be full 40-char SHAs; refs and short ids are rejected with exit 2. | Invocation |
| `01-verify-contract.md#VC-GATE-ORDER` | G | Gates run in contract order, all of them, even after a failure: `object_integrity, committed_work, locked_paths, protected_paths, scope, commands_present, clean_checkout, cmd:<name>…`. | Gates; event schema `gate` |
| `01-verify-contract.md#VC-RESULT` | G | `result` is `pass` only if no gate failed; skipped gates do not fail a verdict; `failed_gates` lists exactly the failed gates. | Gates |
| `01-verify-contract.md#VC-OBJECT-INTEGRITY` | G | A transfer failure (object mismatch, shallow root, missing history) is an `object_integrity` FAIL, not a pass and not exit 2. | Trust model 1 |
| `01-verify-contract.md#VC-COMMITTED-WORK` | G | `committed_work` fails without at least one commit beyond base that changes at least one file; an empty commit is not work. | Gate 1 |
| `01-verify-contract.md#VC-LOCKED-PATHS` | G | Any change to a locked file fails `locked_paths`; project `[verify.locked]` globs are added to the defaults, never substituted. | Gate 2 |
| `01-verify-contract.md#VC-LOCKED-DEFAULTS` | G | Default locked paths, always in force: `nightrunner.toml`, `.gitattributes`, `.mcp.json`, `.claude/**`, `CLAUDE.md`. | Gate 2 |
| `01-verify-contract.md#VC-PROTECTED-PATHS` | G | Modify, delete or type change of a protected file fails `protected_paths`. Defaults `**/*_test.go`, `tests/**`, `**/testdata/**` always apply. | Gate 3 |
| `01-verify-contract.md#VC-PROTECTED-NEW` | G | An added file matching a protected glob fails unless `--allow-new-protected`. | Gate 3 |
| `01-verify-contract.md#VC-SCOPE` | G | Every changed path must match a `--scope` glob, else `scope` fails naming the path. | Gate 4 |
| `01-verify-contract.md#VC-SCOPE-UNRESTRICTED` | G | Without `--scope` the scope gate is `skip` and the verdict records `scope_unrestricted: true`. | Gate 4; 02 config |
| `01-verify-contract.md#VC-COMMANDS-PRESENT` | G | No configured verification command fails `commands_present`. | Gate 5 |
| `01-verify-contract.md#VC-CLEAN-CHECKOUT` | G | An export failure (symlink, submodule, unsafe path) fails `clean_checkout`, never skips. | Gate 6; Trust model 3 |
| `01-verify-contract.md#VC-CMD` | G | `cmd:<name>` passes only if the command exits 0 within its timeout, in a clean export of head (uncommitted worker files are absent). | Gate 7 |
| `01-verify-contract.md#VC-CONFIG-FROM-BASE` | G | Config is read from base; editing `nightrunner.toml` on the task branch cannot change the commands that run. | Trust model 2; 02 config |
| `01-verify-contract.md#VC-EXIT` | G | Exit 0 pass, 1 gate(s) failed, 2 could not verify (bad refs, missing config, git failure, cancellation, signal). | Errors |
| `01-verify-contract.md#VC-CANCEL` | G | A cancelled or signalled run exits 2 and still removes its export dir, HOME dir and command process groups. | Errors |
| `01-verify-contract.md#VC-CACHE-HIT` | G | With `--cache`, a second verification of the same tree with the same key is a hit (`cache_hit: true`) with the same result. | Cache |
| `01-verify-contract.md#VC-CACHE-KEY` | G | The key covers commands (name, shell, timeout), protected, locked and scope globs: changing any of them misses. | Cache |
| `01-verify-contract.md#VC-CACHE-PASS-ONLY` | G | Entries are written only when gates 6–7 pass: a failed verdict is never served from cache. | Cache |
| `01-verify-contract.md#VC-CACHE-INVALID` | G | Empty or partial entries are misses, never hits and never a crash. | Cache |
| `01-verify-contract.md#VC-CACHE-SCOPE-OF` | G | The cache stores only gates 6–7: gates 1–5 are evaluated on every run, so a hit cannot hide a locked/protected/scope failure. | Cache |

## Config (M1)

| clause | kind | statement | source |
|---|---|---|---|
| `02-protected-config.md#CF-COMMANDS` | G | `test`, `lint`, `build`, then each `custom[]` entry in order, each only if set, run through `bash -c` in the clean checkout; gate names `cmd:test`, `cmd:lint`, `cmd:build`, `cmd:custom[i]`. | Config |
| `02-protected-config.md#CF-TIMEOUTS` | G | `[verify.timeouts]` keys in seconds; `custom_seconds` applies to every custom entry; defaults (600/120/600/300) do not kill a short command. | Config |
| `02-protected-config.md#CF-PROTECTED-DEFAULT` | G | `[verify.protected] paths` defaults to the three globs; project globs add to them. | Config |

## Orchestrator (DYNAMO; green since a5d0e0a, DY-SQLITE-WAL as amended since e67a773)

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_DYNAMO/spec.md#DY-RUN-E2E` | G | `gosplan run --spec D --project P` imports a spec dir and runs every task to `passed`; the run ends `complete` with exit 0. | §1, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-RUN-EXIT` | G | `gosplan run` exits 0 `complete`, 1 `halted`, 2 error or `aborted`. | 5.a |
| `OPERATION_DYNAMO/spec.md#DY-SEQ-TIERS` | G | `sequence.txt` grammar: `#` comments, `->` tiers, `||` parallel, parentheses ignored; without a `deps` key a task depends on every task of the previous tier (`deps_source = tiers`). | §6 |
| `OPERATION_DYNAMO/spec.md#DY-SEQ-VALIDATE` | G | Import fails and writes nothing on a dep not in the sequence, a self dep, a dep whose tier is not lower, a duplicate id, a missing prompt. | §6 |
| `OPERATION_DYNAMO/spec.md#DY-DEPS-EXPLICIT` | G | A sidecar `deps` key (even `[]`) replaces the tier-derived edges for that task (`deps_source = sidecar`). | §6 |
| `OPERATION_DYNAMO/spec.md#DY-NO-BARRIER` | G | A failed, blocked or abandoned task blocks only its descendants; independent tasks keep running (no tier barrier). | §6 Ready queue |
| `OPERATION_DYNAMO/spec.md#DY-ABANDON` | G | At run end, pending tasks with a failed/blocked/abandoned ancestor become `abandoned`; the run is `halted` unless every task passed. | §7 Run completion |
| `OPERATION_DYNAMO/spec.md#DY-DEP-ORDER` | G | A task starts only after all its deps `passed`. | §5 Ready, §6 |
| `OPERATION_DYNAMO/spec.md#DY-READY-ONCE` | G | A task never has two workers at once. | §7 workqueue guarantee |
| `OPERATION_DYNAMO/spec.md#DY-CAPACITY` | G | Never more than `--max-parallel` tasks running or verifying. | §7 Capacity |
| `OPERATION_DYNAMO/spec.md#DY-WORKQUEUE` | G | Dispatch goes through `k8s.io/client-go/util/workqueue` rate-limiting queue (linked into `gosplan`). | §7 |
| `OPERATION_DYNAMO/spec.md#DY-LEASE-RECLAIM` | G | After an orchestrator crash, a restart finds `running` tasks with no live handle, kills the lease's process group, ends the attempt `lost` and retries. | §7 table, §8 lease |
| `OPERATION_DYNAMO/spec.md#DY-STALL` | G | A worker with no stdout line for the stall timeout has its whole process group SIGKILLed; the attempt ends `stalled` and goes down the retry path. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-BACKOFF` | G | Retry delay before attempt n+1 is `min(base·2^(n-1), 5m)` (base 10s default, `--retry-base`); attempts are capped by `--max-attempts`, then `failed`. | §7 Retry path, §14 |
| `OPERATION_DYNAMO/spec.md#DY-RETRY-MODEL` | G | Attempt 1 uses `--model` (default sonnet), later attempts `--retry-model` (default opus), each with a fresh `--session-id`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-ARGV` | G | Worker argv carries `-p`, `--output-format stream-json`, `--verbose`, `--permission-mode bypassPermissions`, `--session-id`, `--model`, `--max-turns`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-ENV` | G | Worker env drops every `GOSPLAN_ATTEST*` and `NIGHTRUNNER_*` var and adds `GOSPLAN_RUN`, `GOSPLAN_TASK`, `GOSPLAN_ATTEMPT`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-RESUME` | G | `gosplan run --run ID` after a crash resumes the run without re-running tasks that already passed. | §7 level-triggered, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-VERDICT-SOURCE` | G | A verdict comes only from `gosplan verify`; `DONE.md`, `VERDICT` or any worktree file has no effect. | §7 last paragraph |
| `OPERATION_DYNAMO/spec.md#DY-NR-BLOCKED` | G | A result whose text has a line `GOSPLAN_BLOCKED: <reason>` sends the task to `blocked` without verifying. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-INTEGRATION` | G | Passed heads are merged into `gosplan/<run>/integration`; `master` and the checked-out branch are never written. | §4, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-OUTBOX` | G | The run's `events.jsonl` passes validation, has no duplicate event, and `gosplan replay --check` agrees with `state.json`. | §1, §5 outbox |
| `OPERATION_DYNAMO/spec.md#DY-SQLITE-WAL` | G | `gosplan.db` is SQLite in WAL mode with `user_version = 2`: exactly the 8 DYNAMO tables with their columns as of master ef27864 (DYNAMO §5 plus `leases.nonce`, `leases.start_time` at the end), plus the 6 budget tables of OPERATION_VITTLES §5 with their columns. (Amended by OPERATION_VITTLES: was `user_version = 1` and exactly the 8 tables.) | §5; VITTLES §5 |
| `OPERATION_DYNAMO/spec.md#DY-SQLITE-IMMEDIATE` | G | Writes use `BEGIN IMMEDIATE` with busy_timeout 5000: while another writer holds the write lock, `gosplan run` gets SQLITE_BUSY and fails without a partial write; read-only `gosplan status` still works. | §5 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-DSSE` | G | Each verdict signs to a DSSE envelope (payloadType `application/vnd.in-toto+json`) holding an in-toto v1 Statement with SLSA VSA predicate, subjects `gitTree`/`gitCommit`, `verifiedLevels` `GOSPLAN_GATE_<gate>` for passed gates only, none starting `SLSA_`. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | G | `gosplan verify-attestation` exits 0 on a valid envelope and 1 on a tampered payload, a wrong key, or a tree mismatch. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-MEANING` | G | `gosplan verify-attestation` prints that a valid signature does not show that the tests ran, or ran honestly. | §3, §10 |
| `OPERATION_DYNAMO/spec.md#DY-KEYGEN` | G | `gosplan keygen --out P` writes a PKCS#8 key and `P.pub`, and refuses (exit 2, no file) a path inside a git work tree. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-RUN` | G | `gosplan run` with a key signs every verdict; each `attestation_path` in the report verifies with the public key. | §10, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-MUTATION-ADVISORY` | G | Mutation runs only after a pass, is marked `advisory: true`, and never changes a status, blocks a dependent or fails the run, even when gremlins exits 10. | §11 |
| `OPERATION_DYNAMO/spec.md#DY-MUTATION-ARGV` | G | gremlins gets `unleash --diff <base_sha> --config … -o …` and never a `--threshold-*` flag; a missing binary is status `unavailable`. | §11 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-STREAM` | G | A `rate_limit_event` line yields a `rate_limit_event` row (window from `rateLimitType`, documented 0) plus one `rate_limit_event.unifiedWindows` row per entry (documented 0) with utilization and resets_at. | §12.1 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-FALLBACK` | G | Missing fields degrade, never fail: no `rateLimitType` → window `unknown` documented 1; `api_retry` with `error: rate_limit` → `unknown`/`rate_limited`/`api_retry`; unparsable lines are ignored and the task still passes. | §12.1–2 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-USAGE` | G | The `/usage` fallback maps `Current session` → `session`, `Current week (all models)` → `week_all`, `Current week (<Name>)` → `week_<name>`, percent → fraction, `resets_at` NULL, source `usage_text`, documented 0; no match → one `_probe` row `parse_failed`; `--usage-probe=false` never calls it. | §12.3 |
| `OPERATION_DYNAMO/spec.md#DY-STATUS-SCHEMA` | G | `gosplan status --json` prints the `gosplan.run-report/v1` report with the §13 fields; `<state>/runs/<run>/report.json` is the same report; cost is `cost_usd_estimate`; `notes` carry the claim limits. | §13 |
| `OPERATION_DYNAMO/spec.md#DY-STATUS-TEXT` | G | `gosplan status` text shows the run status, one line per task, the mutation column marked `(advisory)` and `(undocumented)` windows; missing DB → exit 2. | §13, 4.c |
| `OPERATION_DYNAMO/spec.md#CORE-CONTRACT` | G | `internal/core` exists with §14's exported names, fields and types verbatim. | §14 |
| `OPERATION_DYNAMO/spec.md#CORE-RETRYDELAY` | G | `core.RetryDelay(n)` = `min(10s·2^(n-1), 5m)`, n < 1 treated as 1. | §14 |

## Budget (OPERATION_VITTLES; green since e67a773)

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_VITTLES/spec.md#BG-SCHEMA` | G | `gosplan.db` moves to `user_version = 2` by adding the 6 budget tables only; a v1 DB is migrated in place (after `migrateLeases`), DYNAMO tables, columns (as of master) and rows unchanged. | §5 |
| `OPERATION_VITTLES/spec.md#BG-MODE` | G | Without a budget config the run is in `observe` mode: it says so on stderr and in the report, enforces nothing, and still logs every decision with `enforced: false`. | §6.1 |
| `OPERATION_VITTLES/spec.md#BG-EVENTS` | G | Budget events go to `<run>/budget.jsonl` with the M1 envelope (v 1, contiguous seq, run, ts, eid), types `budget_*` only; every input row a decision names (config, observations, spans, samples) is logged once as `budget_input` before it; one settle per attempt; `events.jsonl` carries no budget type. | §16 |
| `OPERATION_VITTLES/spec.md#BG-BOOTSTRAP` | G | With no observation at all, enforce mode admits exactly one attempt at a time (rule `bootstrap`) and never deadlocks. | §7.4 |
| `OPERATION_VITTLES/spec.md#BG-POOLS` | G | A pool per observed window (rateLimitType, unifiedWindows, /usage names), level from the newest row with utilisation, with source, documented flag and age; `week_`/`_<family>` pools apply only to that model family. | §7.1–7.2 |
| `OPERATION_VITTLES/spec.md#BG-ADMIT` | G | An attempt is admitted only if, in every applicable pool, projected headroom at the horizon (the reset, or `max_horizon` when that is sooner) minus live open reservations (all runs, plus those settled after the pool's newest observation) minus class hold covers its reserve; a refusal names rule and pool and records every input number. | §8.3, §10.1 |
| `OPERATION_VITTLES/spec.md#BG-PARK` | G | A refused task stays `pending` with `not_before` no later than the projected admit time (the observed reset) and starts only after it. | §10.2 |
| `OPERATION_VITTLES/spec.md#BG-STALE` | G | A pool older than `stale_after` or past its reset is stale: the gate runs the $0 /usage probe during the run, and a still-stale pool admits under rule `stale` only (`stale_max_open`). | §7.3–7.4 |
| `OPERATION_VITTLES/spec.md#BG-SETTLE` | G | When an attempt ends its reservation is settled with the result's usage (sum of the four token classes) and a `budget_settle` event. | §10.2 |
| `OPERATION_VITTLES/spec.md#BG-EST` | G | The token estimate is the nearest-rank quantile (default p90) of the same model's prior attempts across runs, with n and basis `history…`; below `min_samples` the basis is `cold…`. | §9.1 |
| `OPERATION_VITTLES/spec.md#BG-CLASS` | G | A class's `reserve_fraction` of projected headroom (a share of headroom, not of the window) is held back from lower classes (rule `class_hold`); higher classes go first. | §10.3, §11.2 |
| `OPERATION_VITTLES/spec.md#BG-SHARED` | G | `gosplan run` processes sharing a state dir see each other's open reservations in the admission snapshot, so they cannot both claim the same headroom. | §11.1 |
| `OPERATION_VITTLES/spec.md#BG-RATELIMITED` | G | A `rejected`/`rate_limited` observation opens RATE_LIMITED: no new attempt starts until the observed reset; the worker that saw it is not killed; open and close are events and the row ends closed. | §12.4 |
| `OPERATION_VITTLES/spec.md#BG-HEARTBEAT` | G | An `api_retry` line extends the stall allowance by its `retry_delay_ms`, so a worker waiting on a retry is not killed as stalled (all modes). | §12.5 |
| `OPERATION_VITTLES/spec.md#BG-SAMEFAILURE` | G | Three consumed attempts of a task with the same no-commit or failed-gates signature send it to `blocked` with reason `SAME_FAILURE`, even with attempts left. | §12.2 |
| `OPERATION_VITTLES/spec.md#BG-RETRYSTORM` | G | N retries started within the window open RETRY_STORM; no attempt of the run starts before the cooldown ends. | §12.1 |
| `OPERATION_VITTLES/spec.md#BG-VERIFIERERR` | G | `--max-verify-errors` consecutive could-not-verify results across the run halt it `verifier_error` (exit 1), in every mode (the reconciler's rule); later tasks never start; the gate logs a VERIFIER_ERROR breaker event. | §12.3, §13.4 |
| `OPERATION_VITTLES/spec.md#BG-DEADLINE` | G | At `--deadline` the run stops, ends `halted` (exit 1) with reason `deadline` and the parked tasks listed and left `pending`; a past deadline starts nothing. | §13.3–13.4 |
| `OPERATION_VITTLES/spec.md#BG-BELT` | G | In enforce mode with cost history, the worker gets `--max-budget-usd` = quantile cost estimate × `usd_factor`, rounded up to cents; observe mode passes none. | §13.1 |
| `OPERATION_VITTLES/spec.md#BG-CAPS` | G | `--cap-usd-estimate` drains the run once settled cost estimates reach it: no new attempt, run `halted` with reason `cap:usd_estimate`, later tasks `pending`. | §13.2 |
| `OPERATION_VITTLES/spec.md#BG-ROUTING` | G | With `budget.routing.enabled`, a sidecar `prefer` list picks the first model whose pools admit; with routing off the list is ignored with a warning. | §14 |
| `OPERATION_VITTLES/spec.md#BG-SURFACE` | G | `gosplan budget [--json]` (`gosplan.budget/v1`) shows pools with level, source, documented flag, age, staleness, rate, projection and headroom, plus reservations, breakers, estimates and fits; text marks `(undocumented)`. | §15.1 |
| `OPERATION_VITTLES/spec.md#BG-EXPLAIN` | G | `gosplan budget explain TASK --json` (`gosplan.budget-explain/v1`) gives admit, rule, admit_at, the pool numbers and the last recorded decision. | §15.2 |
| `OPERATION_VITTLES/spec.md#BG-CALIBRATE` | G | `gosplan budget calibrate --json` (`gosplan.budget-calibrate/v1`) gives fits, estimate quantiles with observed and expected overrun rate, refusals by rule, projection error and alias evidence. | §15.3 |
| `OPERATION_VITTLES/spec.md#BG-REPORT` | G | `report.json` / `gosplan status --json` carry an additive `budget` block (mode, pools, reservations, breakers, estimates, decisions by rule, halt, notes); `gosplan status` text prints a `budget:` line. | §15.4 |
| `OPERATION_VITTLES/spec.md#BG-CLAIMS` | G | Help text and report notes say estimates are estimates, window numbers are undocumented, `--max-budget-usd` does not cap plan usage, and defaults are policy. | §3 |
| `OPERATION_VITTLES/spec.md#BG-REPLAY` | G | `gosplan replay --check` recomputes every budget decision from its recorded inputs (`ok: … budget decisions recomputed`); a tampered decision exits 1 with `budget drift`. | §16 |

## Stub pinning (fix/stub-pinning; green since it merged)

| clause | kind | statement | source |
|---|---|---|---|
| `docs/gosplan-run.md#SP-SUPERSEDES` | G | A sidecar `supersedes_tests` glob (passed as `gosplan verify --supersedes-tests`) lets the task modify a matching protected file: `protected_paths` passes with a `superseded` detail and the verdict's `superseded` lists each path with status `M` and its diff stat (insertions, deletions); the report and `gosplan status --json` carry the list. Without it the same modify fails `protected_paths`. | Protected tests a task supersedes |
| `docs/gosplan-run.md#SP-SUPERSEDES-LIMITS` | G | `supersedes_tests` never allows a delete or type change (`protected_paths` fails), never an add without `--allow-new-protected`, and never a change to a locked file (`locked_paths` fails); nothing is recorded as superseded in those cases. | Protected tests a task supersedes |
| `docs/gosplan-run.md#SP-VERIFY-PIN` | G | A protected test a task adds whose text matches a stub marker fails `protected_paths` with `file:line`, unless `--stub-pins-superseded` covers it; an unprotected test file (`*.spec.*` and similar) the task adds fails the same way unless `--stub-pins-editable` covers it; a line holding `stubpin:ok` is skipped. Bare `stub` names a test double and is not a marker. | Stub pins added during the run |
| `docs/gosplan-run.md#SP-STALL-AFTER-RESULT` | G | A worker whose stream ends in a success `result` line and then stays silent past `--stall-timeout` has its group killed; the attempt is recorded `stalled` and the task goes to verify and passes on that attempt, with no retry. A worker silent with no result still takes the retry path (DY-STALL). | Retry, backoff and stall rules |
| `docs/gosplan-run.md#SP-CONTINUE-BASE` | G | `--continue ID --base REF` (and `--on-run`) uses REF as the new run's base when REF descends from the ended run's integration tip; otherwise it is refused (exit 2, "does not descend from") before a run is imported. The `run_started` event records `base_sha`, `on_run` and `on_run_base`. | Continuing a halted run |
| `docs/gosplan-run.md#SP-UNBLOCK-GATES` | G | `gosplan unblock` refuses (exit 2, no answer written) an answer that names a path the task cannot change: locked, protected and not in its `supersedes_tests`, protected and new without `allow_new_protected`, or outside its scope; the message names the path and why. `--force` records it with the problems as `warnings` in the answer file. | Answering a blocked task |
| `docs/gosplan-run.md#SP-CLEAN` | G | `gosplan clean --yes` removes the task worktrees of passed tasks of ended runs (`git worktree list` no longer shows them) and keeps the task and integration branches, `gosplan.db`, `events.jsonl` and `report.json`; without `--yes` it is a dry run and removes nothing; a run whose lock is held is live and is kept. | Cleaning up: gosplan clean |

## The suite's own rules

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_CONFORMANCE/spec.md#CONF-META` | G | Every test names an existing clause; RED.md rows name real tests and a clause the test names; red tests name only R clauses, green tests only G clauses; every clause has a test; every file carries the PROTECTED header; no `t.Skip`. | spec.md §4 |

## Worker sandbox (OPERATION_BODYGUARD; green since the 2026-12 consolidation)

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_BODYGUARD/spec.md#SB-RUN-E2E` | G | `gosplan run --sandbox on` runs a multi-tier spec to `complete`: every task passes, its commits are on the integration branch, and the report has `sandbox.mode` = `on`. | §3, §9 |
| `OPERATION_BODYGUARD/spec.md#SB-WS-CLONE` | G | A sandboxed task works in a repository of its own, not in a git worktree of the project: the project has no task worktrees and no worker's cwd is inside the project directory. | §5 |
| `OPERATION_BODYGUARD/spec.md#SB-FS-HIDDEN` | G | For a sandboxed worker the state directory, the spec directory, the operator's `HOME` and the project's working tree do not exist. | §4 |
| `OPERATION_BODYGUARD/spec.md#SB-FS-STATE` | G | A sandboxed worker cannot write `gosplan.db` or create anything under the state directory, and a run in which it tried completes. | §4 |
| `OPERATION_BODYGUARD/spec.md#SB-GIT-PROJECT` | G | A sandboxed worker cannot change the project repository: `.git/config`, refs (including `master`), `info/grafts`, `objects/info/alternates` and the object store are as they were. | §5 |
| `OPERATION_BODYGUARD/spec.md#SB-KILL` | G | When a sandboxed attempt has ended, every process it started is dead, including a child that called `setsid()`. | §3.2 |
| `OPERATION_BODYGUARD/spec.md#SB-GIT-SMUDGE` | G | Nothing a worker leaves in its repository (config, filters, attributes, hooks) is executed on the host when the orchestrator reads its result or prepares the next attempt. | §5.3, §5.5 |
| `OPERATION_BODYGUARD/spec.md#SB-ENV` | G | A sandboxed worker's environment is a keep-list: `HOME=/home/worker`, `PATH`, the per-attempt `GOSPLAN_*` values and what `--sandbox-env` names; nothing else of the operator's environment. | §6 |
| `OPERATION_BODYGUARD/spec.md#SB-PROBE` | G | With `--sandbox on` and no usable sandbox the run refuses to start: exit 2, `sandbox unavailable` and the reason on stderr, no worker launched, nothing written. | §8 |
| `OPERATION_BODYGUARD/spec.md#SB-OFF` | G | A run without the sandbox says `unsandboxed` on stderr and has `sandbox.mode` = `off` in the report. | §8, §9 |

## The complete sandbox (OPERATION_IRONCLAD; green since the 2026-12 consolidation)

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_IRONCLAD/spec.md#IC-DEFAULT` | G | With no `--sandbox` flag and no `GOSPLAN_SANDBOX` the sandbox is on and fails closed: where it cannot start, `gosplan run` exits 2 with `sandbox unavailable`, launches no worker and writes no `gosplan.db`; a `GOSPLAN_SANDBOX` value other than `on`/`off` exits 2. | §8, §13 |
| `OPERATION_IRONCLAD/spec.md#IC-CRED` | G | With `--sandbox-credential token` the worker holds exactly one credential variable from the first source with a value; from `.credentials.json` only `claudeAiOauth.accessToken`, as `CLAUDE_CODE_OAUTH_TOKEN`; the refresh token, the MCP tokens, the file and the operator's `~/.claude` are not in its view; the file is never written; an expired file token with no other source refuses the run at the probe. | §6.3, §8 |
| `OPERATION_IRONCLAD/spec.md#IC-ARGV` | G | The credential value and the values of `--sandbox-env` names reach the worker through its environment and appear in no argv and no file under the state directory (`argv.json` among them). | §6.5 |
| `OPERATION_IRONCLAD/spec.md#IC-KEY` | G | The attest key and its directory do not exist for a sandboxed worker. | §4 |
| `OPERATION_IRONCLAD/spec.md#IC-SIBLING` | G | A sandboxed worker sees no other task's workspace and nothing under the state directory but the path to its own workspace and (since OPERATION_STAMINA, NS-RESULT-ENV) the path to its own attempt's result directory `runs/<run>/results/<task>.<attempt>`. | §4 |
| `OPERATION_IRONCLAD/spec.md#IC-VERIFY-FS` | G | With `--sandbox on` the project's verify commands cannot read the operator's files (`~/.ssh`), see `gosplan.db` or write the project repository's `.git/config`, and the run completes. | §12, §3.3 |
| `OPERATION_IRONCLAD/spec.md#IC-VERIFY-KILL` | G | When a sandboxed verify command has ended, every process it started is dead, including a child that called `setsid()`. | §3.2, §12 |
| `OPERATION_IRONCLAD/spec.md#IC-NET-LOOPBACK` | G | Under `--sandbox-net pasta` a worker reaches neither host loopback nor the host's own addresses; `--sandbox-net host` shares the host network and says `sandbox network host` on stderr. | §7 |
| `OPERATION_IRONCLAD/spec.md#IC-NET-ABSTRACT` | G | A sandboxed worker outside the host network namespace cannot reach the host's abstract unix sockets. | §7 |
| `OPERATION_IRONCLAD/spec.md#IC-NET-AUTO` | G | `--sandbox-net auto` without a usable pasta refuses the run (exit 2, `sandbox unavailable`, no worker, no `gosplan.db`); it never falls back to `host`. | §7, §8 |
| `OPERATION_IRONCLAD/spec.md#IC-LIMITS` | G | With `--sandbox-tasks-max N` a worker cannot have more than the limit's processes at once (a fork loop stops short), and its attempt still completes. | §3.4 |
| `OPERATION_IRONCLAD/spec.md#IC-RO-REFUSE` | G | `--sandbox-ro`/`--sandbox-rw` of the state directory, the operator's `HOME`, the operator's Claude directory, a directory holding a unix socket or `/tmp`, and `--sandbox-rw` of a directory on the orchestrator's `PATH`, refuse the run at start (exit 2, `sandbox unavailable`, nothing written); a path that is itself a socket is allowed. | §4 |
| `OPERATION_IRONCLAD/spec.md#IC-SOCKETS` | G | No unix socket of the host is in a sandboxed worker's view; in particular not the Nix daemon socket `/nix/var/nix/daemon-socket/socket`. | §4 |
| `OPERATION_IRONCLAD/spec.md#IC-NET-INBOUND` | G | Under `--sandbox-net pasta` a listener the worker opens inside its namespace (on loopback or on all addresses) is not reachable from the host: no port is forwarded in. | §7 |
| `OPERATION_IRONCLAD/spec.md#IC-KEYRING` | G | A sandboxed worker cannot add keys to the operator's session or user kernel keyring. | §3.2 |
| `OPERATION_IRONCLAD/spec.md#IC-VERIFY-NET` | G | With `--sandbox-net pasta` and `--sandbox-verify-net same` a verify command cannot reach host loopback. | §12, §7 |
| `OPERATION_IRONCLAD/spec.md#IC-VERIFY-ISOLATION` | G | Each sandboxed verify command runs in its own fresh export and home, with the locked and protected paths read-only: a command cannot write `nightrunner.toml` or leave anything for the next command in the tree or home; the run completes. | §12 |

## The integrity core (OPERATION_TOUCHSTONE; green since b0cbae1)

TC-STATE-SYNC reads the store's writer connection through `conformance/stateprobe` (build tag `nrstate`), which calls only `state.Open` and `Store.DB`: `synchronous` is per connection and not in the file, so no black-box reader can see it. That widens "the only Go API the suite touches is `internal/core`" by those two calls.

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_TOUCHSTONE/spec.md#TC-STATE-SYNC` | G | The state store's writer connection runs with `synchronous` = FULL (2) on a WAL database. | §3.1 |
| `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-RESULT` | G | `gosplan verify-attestation` exits 1 on a validly signed statement whose `verificationResult` is FAILED, in the text and the `--json` output (`"ok": false`); `--allow-failed` inspects it (exit 0, prints FAILED; `--json` has `"ok": true`, `"result": "FAILED"`); a PASSED statement exits 0 (`"ok": true`). | §3.2 |
| `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-EXPECT` | G | `--level L` (repeatable) requires every L in `verifiedLevels`; `--verifier ID` requires `verifier.id` = ID; `--resource-uri U` requires `resourceUri` = U; an unmet expectation exits 1 in the text and the `--json` output (`"ok": false`). | §3.2 (SLSA VSA verification steps 4, 5, 7) |
| `OPERATION_TOUCHSTONE/spec.md#TC-ATTEST-VERIFIER` | G | Without `--verifier` the expected verifier id is gosplan's own (`https://gosplan.local/gosplan-verify`): a validly signed PASSED statement from another verifier exits 1, and exits 0 when `--verifier` names that verifier. | §3.2 (SLSA VSA verification step 4) |
| `OPERATION_TOUCHSTONE/spec.md#TC-SANDBOX-ETC` | G | A system `/etc` entry that is a symlink whose resolved target lies outside every other system mount is readable inside the sandbox with the host's content and is read-only there; a symlink whose target is inside the view is recreated as the same symlink. | §3.3 |
| `OPERATION_TOUCHSTONE/spec.md#TC-LINT-EXACT-SET` | G | `gosplan run --dry-run --project P` prints an advisory `lint:` line naming a protected test that pins an exact literal collection and a task whose scope or prompt adds a member to that collection's family in the base tree; a spec that adds no member gets no such line; the dry run exits 0. | §3.4 |
| `OPERATION_TOUCHSTONE/spec.md#TC-LINT-SCOPE-GLOB` | G | `gosplan run --dry-run --project P` prints an advisory `lint:` line naming two tasks with no dependency path where a scope glob of one matches a path the other names literally and that is not in the base tree, and that path; it is not a preflight failure; tasks on one dependency path are not flagged. | §3.4 |
| `OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT` | G | When two tasks with no dependency path both have scopes covering a file that exists in the base tree, `gosplan run` refuses at preflight (exit 2, no worker, no run row) with a message naming both tasks and the file; `--skip-preflight` overrides it; tasks on one dependency path are not refused. | §3.4 |
| `OPERATION_TOUCHSTONE/spec.md#TC-SCOPE-CONFLICT-NEW` | G | When two tasks with no dependency path both list the identical literal path (no glob characters) for a file that does not exist at base, `gosplan run` refuses at preflight the same way (exit 2, no worker, no run row, both tasks and the path named; `--skip-preflight` overrides); a glob of one matching the other's new literal path stays advisory. | §3.4 |
| `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE` | G | Before a task whose base merges two or more dependency heads is dispatched, the verify gates run on that base; a red result is rerun `--merge-gate-reruns` times (a policy key), and red every time blocks the task with a reason naming its deps and the failing gate, with no worker launched and no attempt charged, while independent tasks continue; `--merge-gates off` turns the gates off. | §3.5 |
| `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-CACHE` | G | Within a run, a gate pass is cached by tree SHA and concurrent requests for one tree share one gate run: a green merged base shared by two tasks is gated once. | §3.5 |
| `OPERATION_TOUCHSTONE/spec.md#TC-TIP-GATE` | G | After integration the gates run on the integration tip unless its tree already passed in the run; red with its reruns bisects the ordered merge sequence to the first merge that turns it red, blocks that task, leaves the integration branch at the last green merge, and halts the run (exit 1) with a reason starting `tip_gate` that names the task. | §3.5 |
| `OPERATION_TOUCHSTONE/spec.md#TC-MERGE-GATE-SANDBOX` | G | With `--sandbox on` the merge and tip gates run in the run's verify sandbox: they cannot read the operator's files. | §3.5 |
| `OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-SNAPSHOT` | G | Workers get the prompt as snapshotted when the run was created: a prompt file edited on disk mid-run does not reach a worker. | §3.6 |
| `OPERATION_TOUCHSTONE/spec.md#TC-PROMPT-RESUME` | G | Resuming a run whose prompt changed on disk is refused (exit 2, no worker launched) with a message naming the changed prompt's task. | §3.6 |
| `OPERATION_TOUCHSTONE/spec.md#TC-ARGV-SHA` | G | Every `launch` event's `argv_sha256` is the lowercase hex sha256 of the worker argv before sandbox wrapping, its elements joined by single NUL bytes, and `runs/<run>/attempts/<task>.<n>.claude-argv.json` (mode 0600) holds that argv as a JSON array. | §3.6 |
| `OPERATION_TOUCHSTONE/spec.md#TC-METRICS` | G | `report.json` has a `metrics` object computed only from recorded data: `attempts`, `passed_attempts`, `tasks`, `tasks_passed`, `first_attempt_pass_rate`, `verified_attempts`, `false_claims`, `false_claim_rate`, `interventions`, `tokens_passing`, `tokens_not_passing`, `waste_per_passed_task` (each token object `input`, `output`, `cache_read`, `cache_create`), and `by_model` with the same per model; a rate with a zero denominator is null. | §3.7 |
| `OPERATION_TOUCHSTONE/spec.md#TC-STATS` | G | `gosplan stats --state-dir S --json` lists every run of S with its metrics and a `total` aggregated from the summed counts; a continuation run counts one intervention for being a continuation and one per operator answer it carried. | §3.7 |
| `OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE` | G | With the sandbox on, a verify of a tree an earlier run verified with the same gate commands, globs and sandbox profile is a cache hit, served from `<state>/verify-cache`; with `--sandbox off` the default does not use the cache. | §3.5a |
| `OPERATION_TOUCHSTONE/spec.md#TC-VERIFY-CACHE-RESUME` | G | The re-verification of a passed task on resume never uses the cache, even when a normal verify of that tree is a hit. | §3.5a |
| `OPERATION_TOUCHSTONE/spec.md#TC-CRED-PARK` | G | When a sandboxed launch's credentials-file token has less life left than `--sandbox-token-min-life`, the task is parked with no attempt row (the run keeps running), the source is re-read until a token with enough life appears, the run then resumes and completes, and the operator fix (`claude setup-token`) is stated once on stderr. | §3.6a |
| `OPERATION_TOUCHSTONE/spec.md#TC-DEMO` | G | `scripts/demo-tamper.sh`, given prebuilt binaries in `GOSPLAN_DEMO_BIN` and `GOSPLAN_DEMO_FAKECLAUDE`, exits 0 within 60 seconds only after showing a forged pass halting `state_tampered` with the sandbox off, the same forgery failing at the sandbox boundary (the worker's claim of completion fails clean-export verify), and, with the sandbox on, an edit to a protected test failing `protected_paths`. | §3.8 |


## Night shift (OPERATION_STAMINA; red by design)

The run fixture sets `GOSPLAN_ANSWER_WAIT=0`, so every older test that ends with a blocked task still ends at once; the NS-ANSWER-* tests set their own wait. Two levers keep the binary free of test hooks: low disk is a sized tmpfs as the state directory, and low memory is a file bound over `/proc/meminfo` in a bwrap view the orchestrator runs in. NS-VERIFY-SOCKET uses `conformance/sockprobe` (a helper that listens on or dials a unix socket).

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_STAMINA/spec.md#NS-VERIFY-SOCKET` | G | A unix socket given with `--sandbox-verify-socket` is reachable at its host path from a sandboxed verify command and is not visible to any worker, also when it lies under `/run/user/<uid>` or `/tmp`; a path that is not a unix socket refuses the run (`not a unix socket`), and the flag with `--sandbox off` refuses the run (`needs --sandbox on`, exit 2). | §3.1 |
| `OPERATION_STAMINA/spec.md#NS-VERIFY-ENV` | G | A variable named with `--sandbox-verify-env` and set in gosplan's environment reaches sandboxed verify commands with the same value, also with `--sandbox-memory-max`, and never reaches a worker; `sandbox.json` records the name and never the value. | §3.1 |
| `OPERATION_STAMINA/spec.md#NS-BASEGATE-SANDBOX` | G | With the sandbox on, preflight's base gates run inside the verify profile; a base-gate pass recorded with the sandbox off is not reused with it on, and a sandboxed pass is reused by the next sandboxed run; a failure there says `(in the verify sandbox)`. | §3.1 |
| `OPERATION_STAMINA/spec.md#NS-CACHE-SHIM` | G | The verify-cache partition is keyed on the SHA-256 of the orchestrator binary that is the sandbox shim as well as on the verifier binary: a run whose orchestrator binary differs never hits an entry another orchestrator binary wrote, and an unchanged pair still hits. | §3.2 |
| `OPERATION_STAMINA/spec.md#NS-ETC-SOCKET` | G | An `/etc` directory that holds a unix socket when a launch is built is left out of that launch's sandbox view, also when the socket appeared after the run started; a directory without one stays in the view. | §3.2 |
| `OPERATION_STAMINA/spec.md#NS-EFFORT` | G | A task whose sidecar sets `effort` is launched with `--effort <level>` after `--model` on every attempt, the launch's `argv_sha256` covers it, and a task without the key has no `--effort`. | §3.3 |
| `OPERATION_STAMINA/spec.md#NS-SCOPE-MOUNT` | G | With the sandbox on, a task with a `scope` has its workspace read-only except `.git` and the directories its scope globs name: a write elsewhere fails at once with a read-only file system error, a new file in a scope directory and a commit succeed, and a task without `scope` keeps a writable workspace. | §3.3 |
| `OPERATION_STAMINA/spec.md#NS-RESULT-ENV` | G | Every worker, sandboxed or not, has `GOSPLAN_RESULT_FILE` = `<state>/runs/<run>/results/<task>.<attempt>/result.json`, in a directory that exists, is writable by the worker and is outside the worktree; each attempt gets its own. | §3.3 |
| `OPERATION_STAMINA/spec.md#NS-NOTIFY-LOG` | G | Every task that becomes blocked and every run that ends `complete` or `halted` adds exactly one `gosplan.notify/v1` line to `runs/<run>/notify.jsonl` with the next command as an argv; a pass, a retry, a failed task and an aborted run add none, and a resumed run repeats none. | §3.4 |
| `OPERATION_STAMINA/spec.md#NS-NOTIFY-CMD` | G | `--notify-cmd PROG` runs PROG once per notification with argv `[PROG, headline, body]` and the JSON line on stdin; a PROG that fails or hangs past `--notify-timeout` prints one `gosplan run: notify:` line and changes neither the run's status, its exit code nor `notify.jsonl`. | §3.4 |
| `OPERATION_STAMINA/spec.md#NS-MEM-PEAK` | G | Every gate command that runs leaves one `gosplan.peak/v1` line in `peaks.jsonl` beside its output file, with the gate, `cmd_sha256`, exit code, duration, a positive `peak_bytes`, its `source` and whether it is a lower bound; a cache hit leaves none, and a failing command is recorded like a passing one. | §3.5 |
| `OPERATION_STAMINA/spec.md#NS-PARK-RECORD` | G | A condition the run waits out is one `park` `begin` event (kind, reason) and one `end` when it clears, not one per poll; `gosplan status` of the live run shows `parked: <kind>: <reason>` and lists it under `parks` in `--json`; no attempt is charged; an orchestrator killed while parked resumes and completes. | §3.6 |
| `OPERATION_STAMINA/spec.md#NS-PARK-MAX` | G | A `disk`, `memory` or `credential` park open for `--max-park` halts the run with `parked_too_long: <kind> for <duration> (--max-park): <reason>`, charging no attempt, and `--continue` goes on once the condition is gone. | §3.6 |
| `OPERATION_STAMINA/spec.md#NS-DISK-SOFT` | G | With free space under `--disk-soft-floor` and not under `--min-free-disk` the run parks (`disk`), starts nothing and kills nothing, and goes on by itself when space is back; under `--min-free-disk` it still halts `disk_low`. | §3.6 |
| `OPERATION_STAMINA/spec.md#NS-INFRA-BACKOFF` | G | Consecutive infrastructure failures below `--infra-budget` each park worker starts (`infrastructure`) for `min(base * 2^(k-1), cap)` and the run recovers when a launch succeeds; the failure that reaches the budget halts `infrastructure`. | §3.6 |
| `OPERATION_STAMINA/spec.md#NS-VERIFIER-BACKOFF` | G | A could-not-verify result below `--max-verify-errors` parks verify starts (`verifier`) for the same backoff instead of a fixed wait and does not delay a worker; the threshold still halts `verifier_error`. | §3.6 |
| `OPERATION_STAMINA/spec.md#NS-ABORT-SWEEP` | G | After an abort or a halt no process holding one of the run's attempt nonces is left alive, also one that left its worker's process group, and a process of another run is not touched. | §3.7 |
| `OPERATION_STAMINA/spec.md#NS-VERIFY-SLOTS` | G | At most `--verify-slots` verifies, merge gate runs and tip gate runs are in flight together; a task waiting for a slot is `verifying`, holds no `--max-parallel` slot (another worker starts meanwhile) and is not called stuck. | §3.8 |
| `OPERATION_STAMINA/spec.md#NS-MEM-FIRST-ALONE` | G | A verify with a gate that has no recorded peak starts only when no other verify or gate run is in flight, whatever `--verify-slots` allows; with a recorded peak for every gate two may run together. | §3.8 |
| `OPERATION_STAMINA/spec.md#NS-MEM-ADMIT` | G | A start is admitted exactly when `mem_available - outstanding >= need + mem_reserve`, with `need` the `--mem-quantile` quantile of the gate's recorded peaks; each changed decision is one `gosplan.admission/v1` line in `runs/<run>/admission.jsonl` holding the numbers it was computed from. | §3.8 |
| `OPERATION_STAMINA/spec.md#NS-OVERLOAD-PARK` | G | A start refused for memory is a `memory` park: no attempt is charged, nothing is killed, `no_progress` is not raised while it is open, and the run goes on by itself when memory is back. | §3.8 |
| `OPERATION_STAMINA/spec.md#NS-ANSWER-LIVE` | G | `gosplan unblock` on a live run delivers the answer to the run's inbox without writing the database; the run applies it exactly once (an `answer` event, the task back to `pending` with fresh attempts), the next attempt's prompt carries it, and the same run id completes. | §3.9 |
| `OPERATION_STAMINA/spec.md#NS-ANSWER-WAIT` | G | A run with a blocked task and nothing else to do stays `running` until the task's answer deadline and then ends as before; the wait is the most specific of the sidecar's `answer_wait`, `--answer-wait-kind`, `--answer-wait` and the default, recorded with its rule on an `answer` park; a wait of 0 ends the run at once. | §3.9 |
| `OPERATION_STAMINA/spec.md#NS-ANSWER-CHAIN` | G | A task that blocks, is answered, blocks again and is answered again passes within one run, each answer applied once and the later answer replacing the earlier in the prompt. | §3.9 |
| `OPERATION_STAMINA/spec.md#NS-ANSWER-GATED` | G | An answer to a live run that names paths the task cannot change is refused unless `--force`, an answer for a task that is not blocked is refused and does not move the task, and a malformed inbox file is moved to `inbox/rejected` with its reason. | §3.9 |
| `OPERATION_STAMINA/spec.md#NS-RESULT-FILE` | G | A valid result file decides over the stream: `blocked` blocks the task with its question whatever the final message says, `gave_up` fails the attempt unverified with its reason, `done` is verified as usual and a `GOSPLAN_BLOCKED:` marker is then ignored; a missing, invalid, oversized or symlinked file changes nothing and the marker still works. | §3.10 |
| `OPERATION_STAMINA/spec.md#NS-SEAM-PARK-NOTIFY` | G | A park open for `--notify-after` produces exactly one `parked` notification with its kind and reason, and a park that ends sooner produces none. | §3.4, §3.6 |
| `OPERATION_STAMINA/spec.md#NS-SEAM-NOTIFY-ANSWER` | G | The `next` argv of a `task_blocked` notification, run with the answer appended, unblocks the live run, and the notification's `deadline` equals the `until` of the task's `answer` park. | §3.4, §3.9 |
| `OPERATION_STAMINA/spec.md#NS-SEAM-RESULT-SANDBOX` | G | With the sandbox on, a scoped worker writes its result file at `GOSPLAN_RESULT_FILE` although its workspace is read-only outside its scope, and the run acts on that file. | §3.3, §3.10 |
| `OPERATION_STAMINA/spec.md#NS-SEAM-PEAKS-ADMIT` | G | Peaks recorded by one run are the `need` of the next run on the same state directory: a gate that ran alone in the first run is admitted beside another once its peak is in the history, and is refused when the recorded peak does not fit. | §3.5, §3.8 |
| `OPERATION_STAMINA/spec.md#NS-SEAM-ANSWER-METRICS` | G | `metrics.interventions` counts one per `answer` event of the run, and a continuation that later builds on that run counts its own once more, not the earlier answers again. | §3.11 |
| `OPERATION_STAMINA/spec.md#NS-DOCS` | G | `docs/night-shift.md` exists; every flag `gosplan run --help` lists is named in `docs/gosplan-run.md`; every park kind and `parked_too_long` are named in `docs/CONTEXT.md`. | §3.11 |
