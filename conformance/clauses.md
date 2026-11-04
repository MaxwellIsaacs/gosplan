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

Kind: **G** = green now (M1 or DYNAMO implements it), **R** = red by design (the next operation builds it). DYNAMO's clauses went G at a5d0e0a.

## Event log (M1)

| clause | kind | statement | source |
|---|---|---|---|
| `00-event-schema.md#EV-ENVELOPE` | G | Every line is one JSON object with `v`=1, `seq`, `ts` (RFC 3339 UTC), `run`, `task` (empty for run-level), `type`, `data` (object). | Envelope |
| `00-event-schema.md#EV-SEQ` | G | `seq` is per file, starts at 1 and is strictly increasing with no gaps, including across separate writers appending to one file. | Envelope |
| `00-event-schema.md#EV-WRITER-ORDER` | G | `nr verify --log` writes, in order: `launch` (only with `--task-base` or `--attempt`; only `attempt` and `base_sha` filled), one `gate` per gate in gate order, one `verdict`. | Writer |
| `00-event-schema.md#EV-WRITER-RUNID` | G | `--run ID` sets the envelope `run`. | Writer |
| `00-event-schema.md#EV-WRITER-NOLOG` | G | No `--log` flag, no log file. `--run`/`--task-base`/`--attempt` without `--log` is a usage error (exit 2). | Writer |
| `00-event-schema.md#EV-WRITER-INFRA` | G | An infrastructure error (exit 2) writes no `gate` or `verdict`. | Writer |
| `00-event-schema.md#EV-VERDICT-ONCE` | G | One `verdict` per verification, cache hit included, with `cache_hit: true`. | Types |
| `00-event-schema.md#EV-REPLAY` | G | `nr replay --check` exits 0 when replayed `task_state` statuses equal `state.json`, 1 on mismatch and prints the first differing task. | Replay contract |
| `00-event-schema.md#EV-VALIDATE` | G | Reading a log rejects unknown `v`, non-monotonic `seq`, unknown `type`, a `task_state` whose `from` is not the prior `to`, and `verdict.result=pass` with non-empty `failed_gates`. | Validation |
| `events-writer#EV-FLOCK` | G | Each append holds an exclusive `flock` on the log file and takes seq from the file, so concurrent writers (several `nr verify --log`, or any process holding the lock) never interleave or duplicate a seq; a writer waits while another holds the lock. | events.go `Log` doc |
| `events-writer#EV-TORN` | G | An unterminated last line (torn write) is moved to `<log>.torn-<unix-ts>`, the log is truncated to its last newline with a warning on stderr, and appending continues with the next seq. | events.go `quarantineTornTail` doc |
| `events-writer#EV-BADLINE` | G | A complete (newline-terminated) but invalid line is not repaired: the writer refuses the log (`nr verify --log` exits 2) and leaves the file unchanged. | events.go `quarantineTornTail` doc |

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

## Orchestrator (DYNAMO, red by design)

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_DYNAMO/spec.md#DY-RUN-E2E` | G | `nr run --spec D --project P` imports a spec dir and runs every task to `passed`; the run ends `complete` with exit 0. | §1, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-RUN-EXIT` | G | `nr run` exits 0 `complete`, 1 `halted`, 2 error or `aborted`. | 5.a |
| `OPERATION_DYNAMO/spec.md#DY-SEQ-TIERS` | G | `sequence.txt` grammar: `#` comments, `->` tiers, `||` parallel, parentheses ignored; without a `deps` key a task depends on every task of the previous tier (`deps_source = tiers`). | §6 |
| `OPERATION_DYNAMO/spec.md#DY-SEQ-VALIDATE` | G | Import fails and writes nothing on a dep not in the sequence, a self dep, a dep whose tier is not lower, a duplicate id, a missing prompt. | §6 |
| `OPERATION_DYNAMO/spec.md#DY-DEPS-EXPLICIT` | G | A sidecar `deps` key (even `[]`) replaces the tier-derived edges for that task (`deps_source = sidecar`). | §6 |
| `OPERATION_DYNAMO/spec.md#DY-NO-BARRIER` | G | A failed, blocked or abandoned task blocks only its descendants; independent tasks keep running (no tier barrier). | §6 Ready queue |
| `OPERATION_DYNAMO/spec.md#DY-ABANDON` | G | At run end, pending tasks with a failed/blocked/abandoned ancestor become `abandoned`; the run is `halted` unless every task passed. | §7 Run completion |
| `OPERATION_DYNAMO/spec.md#DY-DEP-ORDER` | G | A task starts only after all its deps `passed`. | §5 Ready, §6 |
| `OPERATION_DYNAMO/spec.md#DY-READY-ONCE` | G | A task never has two workers at once. | §7 workqueue guarantee |
| `OPERATION_DYNAMO/spec.md#DY-CAPACITY` | G | Never more than `--max-parallel` tasks running or verifying. | §7 Capacity |
| `OPERATION_DYNAMO/spec.md#DY-WORKQUEUE` | G | Dispatch goes through `k8s.io/client-go/util/workqueue` rate-limiting queue (linked into `nr`). | §7 |
| `OPERATION_DYNAMO/spec.md#DY-LEASE-RECLAIM` | G | After an orchestrator crash, a restart finds `running` tasks with no live handle, kills the lease's process group, ends the attempt `lost` and retries. | §7 table, §8 lease |
| `OPERATION_DYNAMO/spec.md#DY-STALL` | G | A worker with no stdout line for the stall timeout has its whole process group SIGKILLed; the attempt ends `stalled` and goes down the retry path. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-BACKOFF` | G | Retry delay before attempt n+1 is `min(base·2^(n-1), 5m)` (base 10s default, `--retry-base`); attempts are capped by `--max-attempts`, then `failed`. | §7 Retry path, §14 |
| `OPERATION_DYNAMO/spec.md#DY-RETRY-MODEL` | G | Attempt 1 uses `--model` (default sonnet), later attempts `--retry-model` (default opus), each with a fresh `--session-id`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-ARGV` | G | Worker argv carries `-p`, `--output-format stream-json`, `--verbose`, `--permission-mode bypassPermissions`, `--session-id`, `--model`, `--max-turns`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-ENV` | G | Worker env drops every `NR_ATTEST*` and `NIGHTRUNNER_*` var and adds `NR_RUN`, `NR_TASK`, `NR_ATTEMPT`. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-RESUME` | G | `nr run --run ID` after a crash resumes the run without re-running tasks that already passed. | §7 level-triggered, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-VERDICT-SOURCE` | G | A verdict comes only from `nr verify`; `DONE.md`, `VERDICT` or any worktree file has no effect. | §7 last paragraph |
| `OPERATION_DYNAMO/spec.md#DY-NR-BLOCKED` | G | A result whose text has a line `NR_BLOCKED: <reason>` sends the task to `blocked` without verifying. | §8 |
| `OPERATION_DYNAMO/spec.md#DY-INTEGRATION` | G | Passed heads are merged into `nr/<run>/integration`; `master` and the checked-out branch are never written. | §4, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-OUTBOX` | G | The run's `events.jsonl` passes validation, has no duplicate event, and `nr replay --check` agrees with `state.json`. | §1, §5 outbox |
| `OPERATION_DYNAMO/spec.md#DY-SQLITE-WAL` | G | `nr.db` is SQLite in WAL mode with `user_version = 1` and exactly the 8 tables of the §5 DDL. | §5 |
| `OPERATION_DYNAMO/spec.md#DY-SQLITE-IMMEDIATE` | G | Writes use `BEGIN IMMEDIATE` with busy_timeout 5000: while another writer holds the write lock, `nr run` gets SQLITE_BUSY and fails without a partial write; read-only `nr status` still works. | §5 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-DSSE` | G | Each verdict signs to a DSSE envelope (payloadType `application/vnd.in-toto+json`) holding an in-toto v1 Statement with SLSA VSA predicate, subjects `gitTree`/`gitCommit`, `verifiedLevels` `NIGHTRUNNER_GATE_<gate>` for passed gates only, none starting `SLSA_`. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-VERIFY` | G | `nr verify-attestation` exits 0 on a valid envelope and 1 on a tampered payload, a wrong key, or a tree mismatch. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-MEANING` | G | `nr verify-attestation` prints that a valid signature does not show that the tests ran, or ran honestly. | §3, §10 |
| `OPERATION_DYNAMO/spec.md#DY-KEYGEN` | G | `nr keygen --out P` writes a PKCS#8 key and `P.pub`, and refuses (exit 2, no file) a path inside a git work tree. | §10 |
| `OPERATION_DYNAMO/spec.md#DY-ATTEST-RUN` | G | `nr run` with a key signs every verdict; each `attestation_path` in the report verifies with the public key. | §10, 5.a |
| `OPERATION_DYNAMO/spec.md#DY-MUTATION-ADVISORY` | G | Mutation runs only after a pass, is marked `advisory: true`, and never changes a status, blocks a dependent or fails the run, even when gremlins exits 10. | §11 |
| `OPERATION_DYNAMO/spec.md#DY-MUTATION-ARGV` | G | gremlins gets `unleash --diff <base_sha> --config … -o …` and never a `--threshold-*` flag; a missing binary is status `unavailable`. | §11 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-STREAM` | G | A `rate_limit_event` line yields a `rate_limit_event` row (window from `rateLimitType`, documented 0) plus one `rate_limit_event.unifiedWindows` row per entry (documented 0) with utilization and resets_at. | §12.1 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-FALLBACK` | G | Missing fields degrade, never fail: no `rateLimitType` → window `unknown` documented 1; `api_retry` with `error: rate_limit` → `unknown`/`rate_limited`/`api_retry`; unparsable lines are ignored and the task still passes. | §12.1–2 |
| `OPERATION_DYNAMO/spec.md#DY-WINDOW-USAGE` | G | The `/usage` fallback maps `Current session` → `session`, `Current week (all models)` → `week_all`, `Current week (<Name>)` → `week_<name>`, percent → fraction, `resets_at` NULL, source `usage_text`, documented 0; no match → one `_probe` row `parse_failed`; `--usage-probe=false` never calls it. | §12.3 |
| `OPERATION_DYNAMO/spec.md#DY-STATUS-SCHEMA` | G | `nr status --json` prints the `nightrunner.run-report/v1` report with the §13 fields; `<state>/runs/<run>/report.json` is the same report; cost is `cost_usd_estimate`; `notes` carry the claim limits. | §13 |
| `OPERATION_DYNAMO/spec.md#DY-STATUS-TEXT` | G | `nr status` text shows the run status, one line per task, the mutation column marked `(advisory)` and `(undocumented)` windows; missing DB → exit 2. | §13, 4.c |
| `OPERATION_DYNAMO/spec.md#CORE-CONTRACT` | G | `internal/core` exists with §14's exported names, fields and types verbatim. | §14 |
| `OPERATION_DYNAMO/spec.md#CORE-RETRYDELAY` | G | `core.RetryDelay(n)` = `min(10s·2^(n-1), 5m)`, n < 1 treated as 1. | §14 |

## The suite's own rules

| clause | kind | statement | source |
|---|---|---|---|
| `OPERATION_CONFORMANCE/spec.md#CONF-META` | G | Every test names an existing clause; RED.md rows name real tests and a clause the test names; red tests name only R clauses, green tests only G clauses; every clause has a test; every file carries the PROTECTED header; no `t.Skip`. | spec.md §4 |
