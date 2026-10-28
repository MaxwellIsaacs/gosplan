# `nr run`: operator guide

`nr run` is the Go orchestrator. It imports a nightrunner spec directory,
schedules its tasks by dependency, runs one `claude` worker per task as a
supervised subprocess, verifies each finished task with `nr verify` (the M1
verifier), optionally signs each verdict, records an advisory mutation result
and the rate-limit windows it observed, merges the passed work into an
integration branch and writes a run report.

**Status: tested only with the fake claude.** `nr run` has been exercised
end to end only with `cmd/fakeclaude` (in `cmd/nr/run_test.go`) and the
conformance suite's fake. It has never run real work. The **bash
orchestrator remains the launcher** for real runs.

## What it does

1. Resolves `--base` (default `HEAD`) in the project to a full SHA, once.
2. Loads and validates the spec (`prompts/sequence.txt`, `prompts/<id>.md`,
   optional `prompts/<id>.task.toml`). An invalid spec is refused before
   anything is written.
3. Opens `<state>/nr.db` (SQLite, WAL) and imports the run, or resumes
   `--run ID` after checking that the spec content hash is unchanged
   ("spec changed since import" otherwise, exit 2).
4. If `--usage-probe` is on and the newest window observation is stale, runs
   the $0 `claude -p /usage` probe (failures are warnings).
5. Runs the reconciler: dispatches ready tasks up to `--max-parallel`,
   launches workers, kills stalled ones, verifies finished ones, retries with
   backoff, abandons descendants of failed/blocked tasks.
6. Waits for in-flight mutation runs, merges the passed head SHAs in
   (tier, id) order into `nr/<run>/integration` from the run base.
7. Flushes `events.jsonl`, writes `state.json` and `report.json`, prints the
   report text.

Exit codes: **0** run `complete` (every task passed), **1** run `halted`
(some task failed, blocked or was abandoned), **2** usage/setup error or run
`aborted` (SIGINT/SIGTERM).

`nr run` never writes `main`, `master` or the project's checked-out branch.
Task branches are `nr/<run>/<task>`; the integration branch is
`nr/<run>/integration`.

## Flags

```
nr run --spec DIR --project DIR [flags]
  --state-dir DIR        default $XDG_STATE_HOME/nightrunner/<project>-<sha256(path)[:12]>
  --base REF             base of a new run (default HEAD), resolved once
  --run ID               resume this run
  --max-parallel N       tasks running or verifying at once (3)
  --max-attempts N       attempts per task (3)
  --stall-timeout D      kill a worker silent on stdout this long (5m)
  --retry-base D         backoff base: delay = min(base*2^(n-1), 5m) (10s)
  --claude BIN           worker binary (claude)
  --model M              model for attempt 1 (sonnet)
  --retry-model M        model for later attempts (opus)
  --max-turns N          claude --max-turns (200)
  --nr-bin PATH          nr binary for `nr verify` (default: this binary)
  --attest-key PATH      sign verdicts with this ed25519 key (default: unsigned)
  --require-attest       fail before any task runs if no key is usable
  --mutation advisory|off  run gremlins after each pass (advisory)
  --gremlins BIN         gremlins binary (gremlins)
  --usage-probe=true|false  allow the /usage probe (true; on/off accepted)
  --dry-run              validate the spec, print tasks and ready order; touch nothing
```

`--dry-run` prints every task with its tier, deps and deps source, then the
waves in which tasks become ready if every task passes. It opens no
database and creates no worktree.

## State directory

```
<state>/nr.db                                    SQLite state (one writer process)
<state>/worktrees/<run>/<task>/                  git worktrees (branch nr/<run>/<task>)
<state>/runs/<run>/events.jsonl                  M1 event log (orchestrator outbox + nr verify --log)
<state>/runs/<run>/state.json                    flat {task: status}, for nr replay --check
<state>/runs/<run>/report.json                   run report, nightrunner.run-report/v1
<state>/runs/<run>/attempts/<task>.<n>.stream.jsonl   raw stream-json from the worker
<state>/runs/<run>/attempts/<task>.<n>.stderr
<state>/runs/<run>/attempts/<task>.<n>.argv.json      the worker argv (no environment)
<state>/runs/<run>/verify/<task>.<n>.json | .stderr | .exit
<state>/runs/<run>/verify-logs/<task>/<n>/
<state>/runs/<run>/attest/<task>.<n>.dsse.json
<state>/runs/<run>/mutation/<task>.<n>.json
```

Run one `nr run` per state dir at a time. A second writer fails with
"database is locked" (SQLITE_BUSY) and writes nothing.

## Dependencies

- **Sidecar `deps`.** `deps = ["1.a", ...]` in `prompts/<id>.task.toml`
  replaces the tier-derived edges for that task (`deps_source = sidecar`).
  `deps = []` means "no deps": the task is ready at once.
- **Tier-derived fallback.** A task without a `deps` key depends on every
  task of the previous tier (`deps_source = tiers`); tier 1 has no deps. Old
  specs import unchanged.
- **Validation.** A dep must exist, must not be the task itself, and must sit
  in a lower tier. So every spec still runs under the tier-ordered bash
  orchestrator, and cycles are impossible.
- **Bash compatibility.** The bash parser ignores `deps` and reads only
  one-line arrays of double-quoted strings for `scope`. Keep sidecars in that
  form.
- **No tier barrier.** A failed, blocked or abandoned task blocks only its
  descendants (they end `abandoned`). Independent tasks keep running.

## Workers

Argv: `<claude> -p <prompt> --output-format stream-json --verbose
--permission-mode bypassPermissions --session-id <uuid> --model <model>
--max-turns <n>`, in the task worktree, in its own process group. Each
attempt gets a fresh session id. Attempt 1 runs on `--model`, later attempts on
`--retry-model`.

Environment: the orchestrator's environment minus every variable whose name
starts with `NR_ATTEST` or `NIGHTRUNNER_`, plus `NR_RUN`, `NR_TASK`,
`NR_ATTEMPT`. The attest key path is never in the argv, prompt or environment.

**Retries start fresh.** Before attempt n > 1, the runner resets the task
worktree and branch to the task base (`git reset --hard <tasks.base_sha>`,
`git clean -fdx`). The new attempt sees the previous failure only as a summary
in its prompt.

**NR_BLOCKED.** If the worker's final result text has a line
`NR_BLOCKED: <reason>`, the task goes to `blocked` without verification, and
its descendants are abandoned.

## Retry, backoff and stall rules

- A worker silent on stdout for `--stall-timeout` is SIGKILLed with its whole
  process group; the attempt ends `stalled`.
- A non-zero exit, a stall, a lost worker (orchestrator restart) or a `fail`
  verdict takes the retry path: back to `pending` with
  `not_before = now + min(retry-base*2^(n-1), 5m)` while attempts remain,
  else `failed`.
- `nr verify` exit 2 (could not verify) retries the verify once after 30s;
  two in a row block the task ("could not verify"). Could-not-verify is never
  a pass.
- **Resume.** `nr run --run ID` after a crash kills orphaned worker groups
  recorded in the leases, ends those attempts `lost` and continues. Passed
  tasks are not re-run. Resuming a run that already ended only rebuilds its
  report (and, for `complete` or `halted`, its integration branch). An
  `aborted` run cannot be continued.

## Verdicts

The verdict comes only from `nr verify --base <tasks.base_sha> --head <branch
tip SHA>`, run as a subprocess, never with `--cache`. Nothing in the worktree
(`DONE.md`, `VERDICT`, ...) counts.

## Signing: what a signature does and does not mean

Without `--attest-key`, verdicts are **unsigned** and the report notes
"signing off until D7". With `--attest-key PATH` every verdict that has JSON
(pass and fail) is signed: an in-toto v1 statement with an SLSA VSA
predicate in a DSSE envelope, ed25519, at `attest/<task>.<n>.dsse.json`. A
missing key file means unsigned plus a warning, unless `--require-attest`
is set, which then fails before any task runs.

A valid signature means only: **the holder of this key made this statement
about this tree.** It does not show that the tests ran, or ran honestly.

**Workers run unsandboxed as the same OS user** (no sandbox until D7). The key
is kept out of the repo, the worktree and the worker's argv, prompt and
environment, but a worker can still read the key file and the whole state
dir (`nr.db`, verdicts, envelopes). A signature can therefore look
authoritative without being unforgeable.

Check an envelope offline:

```
nr verify-attestation --envelope <state>/runs/<run>/attest/<task>.<n>.dsse.json \
  --pubkey <key>.pub [--tree <tree_sha from the verdict>] [--json]
```

## Mutation (advisory)

With `--mutation advisory` (default), after each **pass** the runner starts
`gremlins unleash --diff <base> ...` on a detached worktree of the head SHA, in
the background. The result is an **advisory signal about test strength on
changed lines**. It is stored on the attempt and shown with `advisory: true`.
It never changes a task's status, never blocks a dependent and never enters
the signed verdict. A missing gremlins binary is status `unavailable`. The run
waits for in-flight mutation runs before it writes the report.

## Windows and cost

Window rows come from the workers' `rate_limit_event` / `api_retry` stream
lines and the `/usage` probe text. `unifiedWindows`, `rateLimitType` and the
`/usage` text layout are **undocumented**: rows from them carry
`documented: false`. They are observed and stored only; nothing in `nr run`
decides anything from them. `cost_usd_estimate` is the client-side list-price
estimate claude reports, not billing or plan usage.

## Inspecting a run

```
nr status --state-dir <state> [--run ID] [--json]     # tasks, attempts, verdicts, mutation, windows
cat <state>/runs/<run>/report.json
nr replay --log <state>/runs/<run>/events.jsonl --state <state>/runs/<run>/state.json --check
nr verify-attestation --envelope ... --pubkey ... --tree ...
git -C <project> log nr/<run>/integration
```
