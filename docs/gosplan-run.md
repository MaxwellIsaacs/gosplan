# `gosplan run`: operator guide

`gosplan run` is the Go orchestrator. It imports a gosplan spec directory,
schedules its tasks by dependency, runs one `claude` worker per task as a
supervised subprocess, verifies each finished task with `gosplan verify` (the M1
verifier), optionally signs each verdict, records an advisory mutation result
and the rate-limit windows it observed, merges the passed work into an
integration branch and writes a run report.

**Status: the launcher for real runs.** `gosplan run` replaced the bash
orchestrator. It is tested end to end with fake `claude` workers (the
conformance suite's `conformance/fakeclaude`, also used by
`cmd/gosplan/run_test.go`, and the adversarial shell fakes in
`cmd/gosplan/tamper_test.go`) and has run real specs since 2026-11-10.
Workers run in the sandbox by default ([sandbox.md](sandbox.md)); with
`--sandbox off` they share this user's whole view: read
[trust-until-d7.md](trust-until-d7.md) for what that leaves open.

## What it does

1. Resolves `--base` (default `HEAD`) in the project to a full SHA, once.
2. Loads and validates the spec (`prompts/sequence.txt`, `prompts/<id>.md`,
   optional `prompts/<id>.task.toml`). An invalid spec is refused before
   anything is written.
3. Opens `<state>/gosplan.db` (SQLite, WAL, `synchronous=FULL`; it refuses
   to open a DB that reads back any other `synchronous` value) and imports
   the run, taking a content-addressed snapshot of every task's prompt into
   `<run>/prompts/`, or resumes `--run ID` after checking that the spec
   content hash is unchanged ("spec changed since import" otherwise, exit 2,
   naming each prompt that changed on disk against the snapshot).
4. If `--usage-probe` is on and the newest window observation is stale, runs
   the $0 `claude -p /usage` probe (failures are warnings).
5. Runs the reconciler: dispatches ready tasks up to `--max-parallel`
   (a task with two or more deps first passes the merge gate on its merged
   base; see "Merge and tip gates"), launches workers with their prompt from
   the run's snapshot, kills stalled ones, verifies finished ones, retries with
   backoff, abandons descendants of failed/blocked tasks. Decisions read the
   orchestrator's in-memory copy of the run; every DB transaction first
   checks that `gosplan.db` still says what this process wrote
   ([trust-until-d7.md](trust-until-d7.md)).
6. When every task is terminal, merges the passed tasks' verified head SHAs
   in (tier, id) order into `gosplan/<run>/integration` from the run base,
   runs the tip gate on the result, then finishes the run. A conflict blocks
   the task and halts the run; a red tip blocks the merge that broke it and
   halts `tip_gate`.
7. Runs the `gosplan replay --check` logic in-process (DB, log and integration
   tip must agree with memory), waits for in-flight mutation runs, flushes
   `events.jsonl`, writes `state.json` and `report.json`, prints the report
   text.

Exit codes: **0** run `complete`: every task passed **and** was merged into
the integration branch. **1** run `halted`: some task failed, blocked or was
abandoned, a passed task could not be integrated, or the orchestrator halted
the run for one of the reasons below. **2** usage/setup error or run
`aborted` (SIGINT/SIGTERM).

### Halt reasons

When the orchestrator itself stops a run, the run ends `halted` (exit 1)
and `gosplan run` prints `halted (<reason>: <detail>)`; the same text is the
`run_finished` event's reason.

| reason | meaning |
|---|---|
| `state_tampered` | `gosplan.db` (a `tasks` or `runs` row) differs from what this process wrote, or on resume the DB disagrees with the spec (task set, static task columns, spec hash), `events.jsonl` (run base, spec hash, statuses, integration tip), the integration branch, or a re-verify. A re-verify that fails only `cmd:*` gates on the recorded base and head is rerun up to 2 more times (`ReverifyFlakyRetries`, policy) and a pass means a flaky test, not tampering; a path or integrity gate, or a command gate failing every time, halts. The detail names table, row and fields. |
| `state_inconsistent` | the end-of-run self-check failed (log replay, integration tip), a recomputed base differs, or a recorded pass could not be re-verified on resume. |
| `state_locked` | `gosplan.db` stayed locked by another process (`SQLITE_BUSY`) for over a minute. The clock starts at the first busy result; every 2s poll then probes the write lock (an empty `BEGIN IMMEDIATE`), and a free lock clears it, so only a lock that stays held halts. The run row may still say `running`. |
| `state_write_failed` | one step's write kept failing for a reason other than a busy lock: 10 failures in a row, or 60s since the first (`reconcile.Config.MaxWriteFailures`, `WriteFailTimeout`; no flag). The detail is `<step>: <error>`, where step is the work-queue key (`task/<id>`, `run`) or `journal` (writing `events.jsonl` / `state.json`). Examples: the attempt row the exit must close was edited, or the run dir turned read-only. |
| `integration_conflict` | a passed task's head does not merge into the integration branch. That task becomes `blocked` with the conflicting paths (and a `blocker` event); the branch keeps the last good merge; the detail lists the tasks not integrated. |
| `integration_failed` | git failed while writing the integration branch. |
| `infrastructure` | `--infra-budget` (10) infrastructure failures in a row (worker never started or lost) with no launch in between: `infrastructure: <n> infrastructure failures in a row, no worker launched; last: ...`. Each failure below the budget parks worker starts for `min(--infra-backoff-base x 2^(k-1), --infra-backoff-cap)` (an `infrastructure` park, see [night-shift.md](night-shift.md#parks)). No task is failed for them. |
| `verifier_error` | `--max-verify-errors` (3) consecutive could-not-verify results across the run. Each one below it waits the same backoff as a `verifier` park before the next verify. On in every budget mode, with or without a gate (see Budget). |
| `parked_too_long` | a `disk`, `memory` or `credential` park stayed open for `--max-park` (12h): `parked_too_long: <kind> for <duration> (--max-park): <reason>`. The park's `end` is written first. See [night-shift.md](night-shift.md#parks). |
| `deadline` | the budget gate's stop halt at `--deadline`: live workers are killed, their attempts refunded, and the pending tasks stay `pending` (parked). The detail is `parked <ids>`. |
| `cap:usd_estimate`, `cap:window:<pool>` | the budget gate's drain halt at a per-run cap: no new attempt starts, running ones finish and are verified, then the run ends with `parked <ids>`. |
| `environment` | a verify gate's command exited 126/127 (not executable / not found, e.g. `nix` not on PATH), or a worker exited 126/127 or rejected gosplan's flags (an old `claude`). The attempt is refunded and the task is back to `pending`: fix the environment, then `--continue`. |
| `disk_low` | free space on the state dir's or the project's filesystem fell under `--min-free-disk` (3G). The run stops while `gosplan.db` and the logs can still be written; `--continue` finishes it once there is room (`gosplan clean` makes some). With `[clean] reclaim_on_disk_low` the run first tries sweeping passed tasks' caches. |
| `tip_gate` | the integration tip fails the `[verify]` gate commands (after `--merge-gate-reruns` reruns). The merge sequence is bisected to the first merge that turns it red; that task becomes `blocked` (`tip_gate: merging <task> (head ..) onto .. turns cmd:<gate> red; not integrated: ...`), the integration branch is moved back to the last green merge, and the detail names the task, the red gates and the tasks not integrated. If the run base itself is red: `tip_gate: the run base fails ...; no merge to blame`. See "Merge and tip gates". |
| `no_progress` | a task was ready but never dispatched, running with no worker (or with an exit that could not be recorded), or verifying with no verify (or with a verdict that could not be recorded), for `--progress-timeout` (2m). A task held by a park, a start that memory admission refused, a task waiting for a verify slot, and a blocked task waiting for its answer (with the pending tasks behind it) are not stuck. The detail names the tasks. |

Not a halt: a task whose merged base fails the merge gate becomes `blocked`
with the blocked reason `merge_gate: base of <task> merging <deps> (<base>)
fails cmd:<gate> in N run(s); log: <run>/merge-gates/<tree>`, with no attempt
spent. The run goes on with the other tasks and ends `not passed: ...` (exit 1).

`gosplan run` never writes `main`, `master` or the project's checked-out branch.
Task branches are `gosplan/<run>/<task>`; the integration branch is
`gosplan/<run>/integration`.

A run's `run_finished` reason ends with `integration_sha=<tip>` when the
integration branch was written; resume cross-checks it against `gosplan.db`.

## Flags

```
gosplan run --spec DIR --project DIR [flags]
  --state-dir DIR        default $XDG_STATE_HOME/gosplan/<project>-<sha256(path)[:12]>
  --base REF             base of a new run (default HEAD), resolved once; with --continue/--on-run, an operator commit descending from that run's base
  --run ID               resume this run (a crashed or aborted one; an ended run is only reported)
  --continue ID          new run of every task that did not pass in ended run ID, on its passed work
  --on-run ID --only IDS new run of the listed tasks (comma-separated) on ended run ID's passed work
  --skip-preflight       skip the launch checks (see Preflight); noted in the report
  --skip-base-gates      skip only the preflight run of every gate at the base
  --merge-gates on|off   gate a multi-dep task's merged base before dispatch and the integration tip after the merges (on)
  --merge-gate-reruns N  reruns of a red merge or tip gate before it counts as red (1; policy, no observed basis)
  --verify-cache auto|on|off  reuse passing verify and gate results across runs from <state>/verify-cache (auto: on exactly when --sandbox on)
  --min-free-disk SIZE   halt disk_low below this free space; preflight needs max(it, parallel x largest cache) (3G; $GOSPLAN_MIN_FREE_DISK sets the default)
  --max-parallel N       workers running plus verifies started, counted when a worker is dispatched (3); see --verify-slots
  --max-attempts N       attempts per task (3)
  --stall-timeout D      kill a worker silent on stdout this long (5m)
  --retry-base D         backoff base: delay = min(base*2^(n-1), 5m) (10s)
  --claude BIN           worker binary (default $GOSPLAN_CLAUDE, else claude on PATH)
  --model M              model for attempt 1 (sonnet)
  --retry-model M        model for later attempts (opus)
  --max-turns N          claude --max-turns (200)
  --gosplan-bin PATH          gosplan binary for `gosplan verify` (default: this binary)
  --verify-timeout D     stop one `gosplan verify` after this long (2h)
  --attest-key PATH      sign verdicts with this ed25519 key (default: unsigned)
  --require-attest       fail before any task runs if no key is usable
  --mutation advisory|off  run gremlins after each pass (advisory)
  --gremlins BIN         gremlins binary (gremlins)
  --usage-probe=true|false  allow the /usage probe (true; on/off accepted)
  --budget off|observe|enforce  budget gate mode (default: budget.mode of the config; observe without one)
  --budget-config FILE   budget config TOML (default $GOSPLAN_BUDGET_CONFIG, else <state>/budget.toml)
  --deadline TIME        no attempt starts after TIME; live workers stop at it (RFC 3339 or HH:MM)
  --cap-window POOL=F    this run may use at most fraction F of POOL's window (repeatable)
  --cap-usd-estimate X   drain once the run's client-side USD estimate reaches X
  --max-verify-errors N  halt verifier_error after N consecutive could-not-verify results (3; every mode)
  --stall-quiet-max D    most silence one api_retry line may add to --stall-timeout (15m; every mode)
  --dry-run              validate the spec, print tasks and ready order; touch nothing
  --sandbox on|off       bubblewrap sandbox for workers, verify commands and mutation (on; GOSPLAN_SANDBOX=on|off sets the default)
  --sandbox-bwrap PATH   bwrap binary (bwrap)
  --sandbox-ro PATH      expose PATH read-only inside the sandbox (repeatable)
  --sandbox-rw PATH      expose PATH read-write inside the sandbox (repeatable)
  --sandbox-env NAME     pass environment variable NAME to the worker when set (repeatable)
  --sandbox-credential token|none  how the worker gets its inference credential (token)
  --sandbox-token-min-life DUR     least remaining life of a token read from .credentials.json (30m; policy)
  --sandbox-credential-recheck DUR how often a run parked on a short-lived credential re-reads its source (1m; policy)
  --sandbox-net auto|pasta|none|host  worker network (auto: pasta or refuse)
  --sandbox-verify-net same|pasta|none|host  verify and mutation network (same as the worker's)
  --sandbox-net-deny CIDR  add a CIDR to the network deny list (repeatable)
  --sandbox-pasta PATH, --sandbox-nft PATH, --sandbox-systemd-run PATH  tool binaries (pasta, nft, systemd-run)
  --sandbox-memory-max SIZE, --sandbox-tasks-max N  limits through a systemd user scope (unset)
  --sandbox-extract-timeout DUR  bound for extracting a worker's commits (the --stall-timeout value)
  --sandbox-verify-socket PATH  unix socket bound read-write into the verify sandbox only, never a worker's (repeatable)
  --sandbox-verify-env NAME     pass NAME of gosplan's environment to sandboxed verify commands only, when set (repeatable)
```

Night shift ([night-shift.md](night-shift.md)): what a run left alone does.

```
  --verify-slots N       most verifies plus merge and tip gate runs in flight at once; a task waiting for a slot holds no --max-parallel slot, and a verify starts on a free verify slot without waiting for a --max-parallel one, so workers plus verifies can briefly reach --max-parallel + --verify-slots (1; policy)
  --mem-reserve SIZE     MemAvailable a start must leave free on top of its expected use; a refused start waits as a memory park (1G; policy; $GOSPLAN_MEM_RESERVE sets the default)
  --mem-quantile Q       quantile of a gate's recorded peak memory that a start reserves (0.9; policy)
  --progress-timeout D   a task stuck this long with nothing running, verifying, waiting or parked halts no_progress (2m; policy)
  --disk-soft-floor SIZE under this free space start nothing new and wait (default: twice --min-free-disk)
  --infra-backoff-base D first wait after a failed launch or a could-not-verify result; doubles per consecutive failure (10s; policy)
  --infra-backoff-cap D  longest such wait (5m; policy)
  --infra-budget N       consecutive failed launches that halt the run infrastructure (10; policy)
  --max-park D           a disk, memory or credential park this long halts parked_too_long (12h; policy)
  --answer-wait D        how long a run with only blocked work left waits for gosplan unblock before it ends; 0 = do not wait (12h; $GOSPLAN_ANSWER_WAIT sets the default)
  --answer-wait-kind KIND=D  the answer wait for one kind of block: question, merge_gate, verify_error, infrastructure, merge_conflict, prompt, other (repeatable)
  --notify-cmd PROG      run PROG <headline> <body> per notification, the gosplan.notify/v1 line on stdin (no shell)
  --notify-after D       notify when a park has lasted this long (10m; policy)
  --notify-timeout D     stop a --notify-cmd running longer than this (30s; policy)
```

The sandbox is described in [sandbox.md](sandbox.md). Any `--sandbox-*` flag
other than `--sandbox` given with `--sandbox off` is an error (exit 2).

With the sandbox on, `gosplan run` first checks (before it creates the state
directory) that it can work. If it cannot, it prints one line and exits 2,
writing nothing and starting no worker, and never falls back to running
unsandboxed:

```
gosplan run: sandbox unavailable: <reason>
```

With `--sandbox off` (or `GOSPLAN_SANDBOX=off`) it prints one line on stderr at
start:

```
gosplan run: unsandboxed: workers run as you, with your files (see docs/sandbox.md)
```

**Credential park.** With the sandbox on and `--sandbox-credential token`,
a credential that is missing, or a `.credentials.json` token with less than
`--sandbox-token-min-life` left, parks new attempts mid-run: tasks stay
`pending` with no attempt spent, the source is re-read every
`--sandbox-credential-recheck` (1m, policy) and refreshed in the background,
and the run resumes by itself once a usable credential appears. The one-time
fix is `claude setup-token`, then `export CLAUDE_CODE_OAUTH_TOKEN` in the
shell that launches gosplan ([sandbox.md](sandbox.md#credential)).

`--dry-run` prints every task with its tier, deps and deps source, then the
waves in which tasks become ready if every task passes, then advisory
`lint:` lines: scope mistakes that validate but cost attempts at run time.
It opens no database and creates no worktree. The lint flags:

- a path the prompt grants under its files section ("Files you may
  change") that `scope` does not cover;
- a scope that covers protected test paths without `allow_new_protected`;
- `DONE.md` / `TESTS.md` in a prompt (old harness: the worker writes them and
  fails `scope`);
- a literal scope entry shared by tasks that can run at the same time.

- a literal scope entry of one task matched by a glob of another task that
  can run at the same time (`scope entry X of 1.a is matched by tests/** of
  1.b, which can run at the same time`). Spec only: it cannot tell an
  existing file from a new one; preflight refuses the existing ones (see
  "Preflight", scope conflicts).

These lines do not change the exit status and `gosplan run` does not refuse
on them. Tests that pin a stub are the spec lint's job (`gosplan lint-spec`,
and preflight). With `--project`, `--dry-run` also prints the base-aware
advisory lint (`lint: exact-set-pin ...`, see `gosplan lint-spec`) and the
preflight checks, scope conflicts included.

## Preflight

Before a new run imports anything (and before a resume takes its lock),
`gosplan run` checks in a few seconds what would otherwise show up hours
later as failed attempts, and exits 2 listing every problem:

- **claude.** The `--claude` binary is on PATH. If its `--version` says it
  is Claude Code, its `--help` must list the flags gosplan passes
  (`--output-format`, `--verbose`, `--permission-mode`, `--session-id`,
  `--model`, `-p`); an old claude fails here instead of in every attempt.
  Anything else (a wrapper, a test fake) is noted and not flag-checked.
  It runs in a scratch dir with only `PATH` and `HOME`.
- **Gate commands.** For every `[verify]` command in `nightrunner.toml` at
  the base, the program each top-level simple command runs is on PATH.
  Words inside quotes are not split out: in
  `nix shell nixpkgs#go -c bash -c 'go test ./...'` only `nix` and `bash`
  are checked, since `go` exists only inside the nix shell. Paths relative
  to the export (`./scripts/check.sh`) are skipped.
- **Disk.** The state dir's and the project's filesystems each have at
  least `--min-free-disk` free (a warning under twice it). The state dir's
  (where task worktrees live) needs more: `--max-parallel` (capped by the
  spec's widest ready wave) times the largest build cache (`target/`,
  `node_modules/`, ...) seen in this project's worktrees and tree, as each
  concurrent task grows its own. The refusal names the `--max-parallel` that
  fits; with no cache seen yet only `--min-free-disk` applies. Sizing stops
  after 5 s and says "at least".
- **Spec lint.** No test pins placeholder behaviour of a task in this run
  (see `gosplan lint-spec` below). Checked over the spec as it will run (a
  continuation's tasks only) and over the protected files at the base: a
  test block there with a stub marker (`NOT_IMPLEMENTED`, `not_implemented`,
  a `501` status, `todo!(`, `"stub"`) and the quoted id of a task in the run
  (`"3.a"`) refuses the run, because that task cannot pass without editing
  a protected file.
- **Scope conflicts.** Two tasks with no dependency path between them
  (neither is an ancestor of the other, so they can run at the same time)
  whose scopes both cover a file of the base tree that both may change, or
  both list the same literal path, not in it, that both may add, are
  refused: their merges would conflict, and one of them would block at
  integration after both spent their attempts. "May" is the verifier's rule:
  a locked path never, a protected path only through the task's
  `supersedes_tests` (a modify) or `allow_new_protected` (an add). A file
  both scopes cover but neither task can touch conflicts with nothing. The line reads `scope conflict: tasks 1.a (<entry>) and
  1.b (<entry>) can run at the same time and both cover <path> (N file(s) of
  the base tree): ...`. Tasks without a `scope` are not considered (an
  unscoped task may touch anything; the integration conflict path still
  catches a real collision). Fix by adding a dependency or splitting the
  scopes; `--skip-preflight` overrides. `gosplan lint-spec --project` reports
  the same conflicts as findings. A resume does not re-check them (the spec
  and base are fixed; the launch decided).
- **Advisory lint.** The `exact-set-pin` rule over the protected files at
  the base (see `gosplan lint-spec`) prints `gosplan run: lint:` lines on
  stderr (and `lint:` lines and a count under `--dry-run`), and keeps each
  as a report note; it never refuses. A resume does not repeat it.
- **Base gates.** Every `[verify]` command runs once at the base commit
  (clean export, fresh `HOME`, as verify runs it), each capped at
  timeout + min(timeout, 10 min) so a slow suite is measured, not
  just killed. A non-zero exit refuses the run (every task would fail verify
  for errors it did not cause; fix and commit the base, or correct the
  `[verify]` command). A pass slower than its `[verify.timeouts]` value
  refuses it too, naming the key and 1.5x the measured time; over 2/3 of the
  timeout only warns. Passes are cached in `<state>/preflight/` by base
  tree, command and timeout, so a resume does not rerun a long suite;
  failures never are, and their logs stay under `<state>/preflight/`.
  `--dry-run` reads the cache, writes nothing, and prints a failing log's
  path (in an OS temp dir). With `--sandbox on` the base gates run in the
  verify sandbox (the profile the run's verifies use: its mounts, verify
  sockets, verify env, verify net and limits); their pass cache key also
  holds the sandbox mode and the profile, and a failure line ends with
  ` (in the verify sandbox)`. A gate that cannot run sandboxed refuses the
  launch before a token is spent. `--skip-base-gates` skips only this check (use it when the base is
  expected to fail, e.g. a greenfield spec). A resume (`--run`) does not
  rerun it: the base was checked at launch.

`--dry-run --project DIR` prints the same checks for a new run at `--base`
(its exit status still reports only whether the spec is valid).
`--skip-preflight` turns them off; the report then carries the note
`Preflight skipped (--skip-preflight): the spec lint, the base gates and the
environment checks did not run for this run.`

## Stub pins added during the run (`protected_paths`)

The spec lint reads prompts and the tests at the base. Most pins audited
on 2026-11-26 (about 15 of 19 `GOSPLAN_BLOCKED` events) did not exist at
the base: a tier-1 task wrote them. So
`gosplan verify` scans every file the task **adds** that is a
protected test, or an unprotected test file (`internal/stubpin.TestFileGlobs`:
`*.spec.*`, `*.test.*`, `test_*.py`, `e2e/**`, `__tests__/**` and similar),
for the `stub_marker` markers. A hit fails `protected_paths` with
`file:line "marker"`, so the worker rewrites the test on its retry
instead of tier 2 blocking on it, unless some later task could change it:

- a protected test passes when another task's `supersedes_tests` covers it
  (`--stub-pins-superseded GLOB`, from the spec);
- an unprotected test file passes when another task's scope covers it
  (`--stub-pins-editable GLOB`, `**` for an unrestricted task).

A line containing `stubpin:ok` is skipped: the escape for a test of lasting
behaviour that reads like a stub (`"not implemented on windows"`), visible
in review. The markers (`internal/stubpin.Markers`) are `not built yet`,
`not implemented`, `unimplemented`, `todo!(`, `data-stub`,
`StatusNotImplemented`/`501`, test names like
`stubs_are_..._until_tier_two` and `coming soon`; each names the blocked
run it was taken from. Bare `stub` and `placeholder` are not markers: they
name test doubles far more often than pins. Files over 1 MiB or binary are
skipped.

## `supersedes_tests`: protected tests a task replaces

```toml
# prompts/2.b.task.toml
deps = ["1.a"]
scope = ["src/cmd/how.py", "tests/test_how.py"]
supersedes_tests = ["tests/test_how.py"]
```

A protected file can be modified by no task (`protected_paths`), which is
right for tests that state the spec and wrong for a tier-1 test that pins a
stub the tier-2 task must replace. `supersedes_tests` lists the protected
files (globs) **this** task may modify. The rules, in `gosplan verify`
(`--supersedes-tests GLOB`, repeatable, passed from the sidecar):

- Only a **modify** passes. A delete or type change of a superseded file
  still fails `protected_paths`: a task that must drop a test asks a human.
- An **add** still needs `allow_new_protected`.
- A **locked** file is never superseded: `locked_paths` fails it, and it is
  not recorded as superseded either. Locked paths (`nightrunner.toml`,
  `.claude/**`, `CLAUDE.md`, the project's `[verify.locked]`) stay human-only.
- Every superseded change is **recorded**: the verdict JSON's `superseded`
  lists `{status, path, insertions, deletions}`, the `protected_paths` gate
  detail says `superseded (sidecar supersedes_tests): <paths>`, and the
  report, `gosplan status --json` and the run report text show it
  (`superseded N test(s): path +a/-d`). Review sees which pinned tests were
  rewritten and by how much.
- It covers tests added by earlier tasks in the same run too: by the time
  the task runs, those files are in its base and protected like any other.
- Globs are validated at import; a bad one refuses the spec.

The globs are read from the spec in memory (as `max_turns` is), not from
`gosplan.db`: the tasks table is frozen by the conformance suite, and a
resume already checks the spec's hash against the import.

## Merge and tip gates

Every task is verified on its own base only, so two tasks that each pass
can fail the `[verify]` commands once merged. Two gates close that, on by
default (`--merge-gates on|off`):

- **Merge gate.** Before a task with two or more deps is dispatched, the
  `[verify]` gate commands of `nightrunner.toml` at the run base run on its
  merged base (the merge of its deps' verified heads). Red: the task is
  `blocked` with no attempt and no worker (the fault is its dependencies'),
  blocked reason `merge_gate: base of <task> merging <deps> (<base>) fails
  cmd:<gate> in N run(s); log: <run>/merge-gates/<tree>`. The run is not
  halted by it; the task's descendants are abandoned as for any block.
- **Tip gate.** After the merges, the same commands run on the integration
  tip. Red: the merge sequence is bisected to the first merge that turns it
  red; that task is blocked, the integration branch is moved back to the
  last green merge (that merge and every later one are left out), and the
  run halts `tip_gate` (see Halt reasons). A red run base halts `tip_gate`
  with no merge to blame.

**The green set.** A per-run, in-memory set of trees known green (trees of
pass verdicts, trees a gate run found green, the run base's tree when the
preflight base gates passed in this process) keeps a tree from being gated
twice. A finished gate run is reused by tree for the rest of the run, red as
well as green; concurrent requests for one tree share one gate run. So a
task with one dep (its base is the dep's verified tree) is never gated.

**Reruns.** A red gate run is rerun up to `--merge-gate-reruns` times (1)
and counts as red only if every run is red; the first green run ends it. The
default 1 is policy: there is no observed flake-rate data behind it. An
infrastructure error (export failed, sandbox did not start) is neither red
nor green: the request is retried after the verify retry delay.

**Records.** `<run>/merge-gates/<tree>.json` holds each gate run's inputs
and result (`commit`, `tree`, `why` (the task and its deps, or the tip
prefix), `reruns`, `runs[]` with each command's exit code, duration, timeout
and `cached`, `result` green, red or error); the logs are under
`<run>/merge-gates/<tree>/<k>/`.

**Sandbox.** With the sandbox on, gate commands run sandboxed like verify
commands (same verify profile and network). They use the verify cache
(below) when it is on.

**Cost.** One suite run per distinct merged base of a multi-dep task that is
not already green, and one at the tip (more when bisecting a red tip: a
binary search over the merge sequence, about log2 of the number of merges). A spec of single-dep chains pays only
the tip run. `--merge-gates off` turns both gates off.

## The verify cache

`gosplan run` passes `--cache <state>/verify-cache/<partition>/` to `gosplan
verify` when the cache is on (`--verify-cache auto|on|off`; `auto`, the
default, is on exactly when `--sandbox on`). Merge and tip gate runs use it
too.

- **Key.** `gosplan verify`'s own cache key: the tree, the gate commands
  with their timeouts, the locked, protected and scope globs, and
  `verify.CacheVersion`; inside a partition named by the sha256 of a
  `gosplan.verify-cache/v3` document that hashes the gosplan binary that
  runs verify (`gosplan_sha256`), the binary that is the sandbox profile's
  shim, the running orchestrator (`shim_sha256`), the PATH gate commands get together with
  each entry's resolved directory and that directory's mtime, and the run's
  verify sandbox profile with its run-specific fields normalised.
- **What is cached.** Only passes, and of a pass only the clean-checkout and
  command gates. A merge or tip gate run that went green only on a rerun is
  not cached: `gosplan verify` runs each command once, so it must not read
  a flaky pass as a clean one. The gates that depend on history (committed work, scope,
  protected and locked paths) are never cached and always run.
- **Resume.** A resume's re-verification of a passed task never uses the
  cache: it is the tamper check.
- **What a hit trusts.** That the entry was written by a verify (or gate
  run) of that tree under the same commands, globs, gosplan and shim binaries, PATH and sandbox
  profile, and that nothing wrote the cache dir since. With the sandbox on,
  nothing a worker or a gate command can write: the state dir is outside
  their view. With `--sandbox off` and `--verify-cache on`, a hit trusts the
  workers themselves: they run as your uid and can write
  `<state>/verify-cache`, and `state_tampered` covers `gosplan.db` and
  `events.jsonl`, not the cache. That is why `auto` keeps it off without the
  sandbox. The same holds across runs: a worker of an earlier `--sandbox off`
  run on the same state dir could have written into a sandboxed partition,
  so a state dir that has ever had an unsandboxed run is only as trusted as
  those workers (delete `<state>/verify-cache` to start clean).
- **The toolchain.** Only through PATH: a NixOS generation switch changes an
  entry's resolved directory, and a package manager that installs or
  replaces a program by rename (pacman, apt, nix profiles) changes its
  directory's mtime; either gives a new partition. **Not in the key:** a
  toolchain a gate fetches at run time (`nix shell nixpkgs#go -c ...`) and
  files outside the PATH directories, such as a shared library upgraded in
  place. After such a change use `--verify-cache off` once, or delete
  `<state>/verify-cache`.

## `gosplan lint-spec`: tests that pin a later task's stub

```
gosplan lint-spec --spec DIR [--project DIR [--base REF]] [--on-run RUN [--state-dir DIR]]
```

With `--on-run RUN` (alias `--continue`) it lints only what `--continue RUN`
would run: tasks that passed in RUN (even a run still marked running; this
is read-only) are skipped and listed (`skipped N passed task(s) of run X:
...`), so a finding in a prompt that already passed needs no `allow`
comment. With `--project` and no `--base`, protected tests are read at RUN's
continuation base. `gosplan run --dry-run --continue RUN` filters the same
way (read-only; without a state db it says so and lints the full spec).

Every test a task adds is protected for every later task, so a test that
asserts a stub (a 501, `not_implemented`, a "stub" or "todo" value, an owner
id such as `detail == "3.a"`) of something a later task owns is a block
written into the spec. The lint is mechanical (no model call) and prints
one line per (writer, owner) pair, exit 1 if any, 0 if clean, 2 on errors:

- `test-asserts-stub`: a line of task X's prompt asks for a test (names a
  test file, says assert, or sits under a Tests heading), names placeholder
  behaviour, and names a later task Y by id (on the line or in its heading)
  or by a path in Y's `scope`. Lines that forbid the assertion ("do not
  assert", "prints nothing") do not count.
- `stub-names-owner`: X has `allow_new_protected`, defines placeholder
  output that reports its owner (`not_implemented(owner_task)`, `"<owner>"`),
  says nothing against asserting stubs, and gives something in the same
  section (a table row or list item) to a later task Y.
- `base-test-asserts-stub` (with `--project`): as in preflight above. Not
  reported when the owning task's `supersedes_tests` covers the file (that
  task may modify it), unless the file is also locked.

"Later" is any other task that is not an ancestor of X. A reviewed pair is
silenced with `<!-- gosplan-lint: allow stub-owner Y -->` in X's prompt
(without `Y`, all of X's pairs). It does not find a test whose owner the
writer's prompt never names (an owner given only in `spec.md`).

With `--project`, two more checks run over the base tree:

- **Scope conflicts** (findings, exit 1): the preflight refusal above,
  printed as `scope conflict: ...` lines.
- **Advisory lint** (printed as `lint: ...`, never changes the exit
  status). Rule `exact-set-pin`: a protected test pins an exact collection
  that a task grows, so the task cannot pass without editing the test. It
  fires only when three mechanical facts hold at once:
  1. *pin*: a protected test line asserts equality between an expression
     and a literal collection of two or more scalars (`assert_eq!` with
     `vec![..]`/`[..]`/`&[..]`; `reflect.DeepEqual`, `slices.Equal`,
     `cmp.Equal` with a `[]T{..}`; `strings.Join(x, "sep")` compared with a
     string; Python `assert x == [..]` and `assertEqual`; JS/TS
     `expect(x).toEqual([..])`);
  2. *family*: at least two of its elements are each the token at the same
     position of distinct non-protected files of one directory whose
     basenames share the tokens before it and the extension
     (`migrations/502_sale_photos.sql`, `migrations/503_sale_photos_index.sql`);
  3. *growth*: a task names, in its scope or backticked in its prompt, a new
     path of that family with a new token at that position
     (`migrations/601_*.sql`).

  Known gaps: an exact-set pin of an in-code enum with no file family (say
  `[RATE_LIMITED RETRY_STORM SAME_FAILURE]` in a Go test) is not caught,
  and neither is a prompt that says "add migration 601" without naming a
  path. Flagging every exact collection assertion instead gave 57 findings
  on Gosplan's own tree, so the rule stays narrow.

`gosplan run --dry-run` (spec only) also prints `lint:` lines for scope
entries that overlap between concurrent tasks, literal or through a glob;
see Flags.

## `[env]`: pin the environment in the config

```toml
[env]
path = "/run/current-system/sw/bin:$PATH"  # PATH for workers, gosplan verify and every gate
claude = "/home/me/.local/bin/claude"      # worker binary, unless --claude is given
gosplan = "/home/me/.local/bin/gosplan"    # verify binary, unless --gosplan-bin is given
```

`[env]` is read from `nightrunner.toml` at the run base, like the rest of
the config, so a tmux, cron or sandbox PATH cannot change what a run sees.
In `path`, only `$PATH` and `$HOME` expand (to the launching environment's
values). Explicit flags win over `claude` and `gosplan`.

## Continuing a halted run

An ended run (`complete` or `halted`) is never reopened; its record stays
as it ended. To finish its work, start a continuation run:

```
gosplan run --spec DIR --project DIR --continue <halted run>
gosplan run --spec DIR --project DIR --on-run <ended run> --only 4.a,4.b
```

A continuation run is a new run whose base is the ended run's integration
tip (or, if it halted before integrating, its base with its passed heads
merged in), and whose tasks are `--only`'s, or with `--continue` every task
that did not pass there. A dependency outside the subset must have passed
in the ended run (its work is in the base) and is dropped from the task's
deps; any other dependency is an error naming the task to add. The spec
may have changed since the ended run (fix the failing prompts first).
The subset is recorded in `<state>/runs/<run>/subset.json`, so
`--run <continuation run>` resumes it like any other run. The ended run's
passed heads are taken as that run recorded and verified them; the
continuation verifies only its own tasks. `gosplan status` on a halted run
prints the `--continue` command.

If the run row still says `running` but nothing holds its run lock (the
orchestrator was killed, or its run directory deleted), `--continue` says so
(`run X is marked running but its orchestrator is gone ... marking it halted
(orchestrator_dead)`), kills the run's lease-verified workers, marks the run
halted and continues; a held lock is a live orchestrator and is still
refused. `gosplan status` shows such a run as `running (stale: ...)` and
preflight notes it as `stale run X`.

The base is the ended run's record, not its integration branch ref: a
commit added to `gosplan/<run>/integration` by hand is ignored. To build on
an operator commit (a fix to a protected test no task may edit), pass it:

```
gosplan run --spec DIR --project DIR --continue <halted run> --base <commit>
```

`<commit>` must descend from the recorded base, the ended run's integration
tip (else the run refuses with "does not descend from", before a run is
imported: it would drop passed work). gosplan prints the adopted commits
and files, the new run's base is `<commit>`, and `subset.json` records
`base` and `recorded_base`. The `run_started` event of every continuation
records `base_sha`, `on_run` and `on_run_base` (the recorded base), so the
log shows where the base came from. The ended run's record is not changed. Without `--base`
nothing changes; with `--run` (a resume) `--base` is ignored with a warning.

### Answering a blocked task

A worker that ends with `GOSPLAN_BLOCKED: <reason>` is usually asking a
question the prompt did not answer, or pointing at a contradiction in the
spec. Instead of editing the prompt, you can answer it:

```
gosplan unblock --project DIR --run <halted run> --task 2.c --answer "Write the marker under ~/.config/app, not ~/.cache."
gosplan unblock --project DIR --run <halted run> --task 2.c --answer-file answer.md   # or - for stdin
gosplan run --spec DIR --project DIR --continue <halted run>
```

`unblock` takes a task that is `blocked` (or `failed`) in a `halted` or
`aborted` run and writes `<state>/runs/<run>/answers/<task>.json` with the
answer and the reason the task recorded. A second `unblock` of the same
task replaces the answer. Nothing else in the ended run changes.

When `--continue` (or `--on-run … --only`) creates the new run, it copies
the answers for its tasks into the new run's own `answers/` and says so
(`operator answers from run <id> for 2.c`). Every attempt of those tasks
then gets, after the preamble and before any failure summary, the blocked
reason and the answer, introduced as overriding the task text where they
disagree. A resume of the continuation reads the same files, so it builds
the same prompt. `gosplan status` prints the `unblock` command under each
blocked task of a halted run.

An answer is prompt text, not a verdict: the task is still verified like
any other. With `--sandbox off` the state dir is writable by workers
([trust-until-d7.md](trust-until-d7.md)), the same as the spec dir.

**The answer must be possible under the task's gates.** An answer that
tells the worker to edit a locked test, a protected test the task does not
supersede, or a file outside its scope only blocks the task again. `unblock`
reads the gates as the verifier will (locked and protected globs from
`nightrunner.toml` at the run base, the tree at that base, the task's
`scope`, `allow_new_protected` and `supersedes_tests` from its sidecar),
extracts the paths the answer names (a word is a path only if it exists at
the base or matches a gate glob, so "e.g." and "v1.2" are not paths) and
**refuses** (exit 2, nothing written) with the path and why:

```
gosplan unblock: the answer names paths task 2.b cannot change; it would block again:
  tests/test_how.py: protected and not in this task's supersedes_tests: a modify fails protected_paths
fix the test in a human commit and `gosplan run --continue <run> --base <fix>`, add the file to 2.b's supersedes_tests, or pass --force to record the answer anyway
```

`--force` records the answer with the problems in the answer file's
`warnings`. This is text analysis: it catches the answer that names a file
the task cannot touch, not every impossible instruction.

**A live run takes the answer in place.** A run with only blocked work left
waits for an answer until each blocked task's deadline (`--answer-wait`,
12h by default; see [night-shift.md](night-shift.md#the-answer-loop)).
Meanwhile `gosplan unblock` on it (its row says `running`, whether or not
its orchestrator is alive) needs no `--continue`:

```
gosplan unblock --project DIR --run <running run> --task 2.c --answer "use 8080"
gosplan unblock: delivered to run <run> for 2.c (<id>)
```

It takes only a `blocked` task (`task <T> is <status> in run <R>; only a
blocked task of a live run takes an answer`), runs the same path gate, and
drops the answer into `<run dir>/inbox/new/<id>.json`. The running
orchestrator applies it within one poll: the task goes back to `pending`
with reason `answered: <id>`, its attempts reset, an `answer` event is
written, and its next attempt carries the answer. A run that is down when
the answer lands applies it when it is resumed (`gosplan run --run R`).
`gosplan status` prints the `unblock` line without `(then --continue)` under
a blocked task of a running run.

## Cleaning up: `gosplan clean`

Task worktrees are never removed by `gosplan run` (a resume reuses them),
so they pile up: a Rust `target/` or a `node_modules/` per task is
gigabytes. `gosplan clean` finds what can go and, with `--yes`, deletes it.

```
gosplan clean [--project DIR | --state-dir DIR] [--yes] [--older-than DUR] [--run ID]
              [--caches-only] [--into REF ...] [--json]
```

Without `--yes` it is a dry run: one line per candidate with its size,
path and reason, a one-line count of the worktrees it kept and why, and the
total reclaimable. Candidates:

- **Merged.** A task worktree whose branch tip (with commits of its own) is
  an ancestor of the project's `HEAD`, `main`, `master` or an `--into REF`.
  In a run that is not terminal, only a passed task counts.
- **Ended runs.** In a `complete`, `aborted` or `halted` run, the worktrees
  of passed tasks. With `--older-than DUR` (`36h`, `7d`), only runs that
  finished longer ago than DUR, and then their not-passed tasks too. (A
  not-passed task of an *aborted* run cannot be redone by a resume of that
  run once its worktree is gone; `--continue` still can.)
- **Caches** (`--caches-only`). Instead of whole worktrees: the regenerable
  build dirs of passed tasks (`node_modules/`, `target/` beside a
  `Cargo.toml`, `.next/`, `.svelte-kit/`, `.turbo/`, `__pycache__/`,
  `.pytest_cache/`, `.gradle/`, `zig-out/` and similar). A dir holding a
  git-tracked file is never one.
- **Exports.** `gosplan-export-*`, `gosplan-home-*` and gosplan's
  `mutation-*` dirs in the temp dir untouched for 6h (or `--older-than`),
  left by a verify or mutation run that was killed. Skipped with `--run`
  and `--caches-only`.

Never touched: a **live** run (its run lock is held, or a lease names a
living worker process) — `--yes` takes the run lock itself while it
deletes, so a `gosplan run` cannot start on it halfway; anything outside
`<state>/worktrees/<run>/<task>/` (a symlink out, a dir with a `.git`
directory, the project checkout); git branches and refs (the worktree is
`git worktree remove`d, its branch stays); `gosplan.db`, `runs/<run>/`
(verdicts, reports, events, attempts, attestations) and `budget.toml`.
Exit 0, or 1 when `--yes` had to skip something (it went live, or a delete
failed), 2 on bad flags or state.

## `[clean]`: sweep caches as tasks pass

```toml
[clean]
sweep_caches_on_pass = true   # delete a task's regenerable caches right after it passes
reclaim_on_disk_low = true    # under --min-free-disk, sweep passed tasks' caches before halting
```

Both default to off. Read from `nightrunner.toml` at the run base, like
`[env]`. `sweep_caches_on_pass` removes the `--caches-only` dirs of a task
once its verdict passes (verify ran on a clean export, so the worktree's
caches are no longer needed); the source, the branch and the worktree stay.
`reclaim_on_disk_low`: when free space falls under `--min-free-disk`, the
run first adds up the caches of passed tasks in every run of the state dir
that is not live (its own included); if deleting them would bring free
space back over the floor it deletes them and carries on, otherwise it
deletes nothing and halts `disk_low` with a note saying how much they would
have freed.

## State directory

```
<state>/gosplan.db                                    SQLite state (one writer process)
<state>/worktrees/<run>/<task>/                  git worktrees (branch gosplan/<run>/<task>)
<state>/runs/<run>/lock                          flock held by the gosplan run driving the run
<state>/runs/<run>/events.jsonl                  M1 event log (orchestrator outbox + gosplan verify --log)
<state>/runs/<run>/state.json                    flat {task: status}, for gosplan replay --check
<state>/runs/<run>/report.json                   run report, gosplan.run-report/v1
<state>/runs/<run>/attempts/<task>.<n>.stream.jsonl   raw stream-json from the worker
<state>/runs/<run>/attempts/<task>.<n>.stderr
<state>/runs/<run>/attempts/<task>.<n>.argv.json      the worker argv (no environment)
<state>/runs/<run>/attempts/<task>.<n>.claude-argv.json  the claude argv argv_sha256 hashes (before any sandbox wrapping), mode 0600
<state>/runs/<run>/prompts/index.json            {task: sha256 of its prompt} at import
<state>/runs/<run>/prompts/<sha256>.md           the prompt snapshot, one file per distinct content, mode 0600; workers get their prompt only from here
<state>/runs/<run>/merge-gates/<tree>.json       one merge or tip gate run (inputs, runs, result); logs in merge-gates/<tree>/<k>/
<state>/runs/<run>/verify/<task>.<n>.<seq>/verdict.json | verdict.stderr | verdict.exit
<state>/runs/<run>/verify-logs/<task>/<n>/<seq>/          (<n>-resume/<seq>/ for a resume re-verify, <n>-resume-2/ and -3/ for its flaky reruns)
<state>/runs/<run>/attest/<task>.<n>.dsse.json
<state>/runs/<run>/mutation/<task>.<n>.json
<state>/runs/<run>/subset.json                   continuation runs only: {on_run, only} and, with --base, {base, recorded_base}
<state>/runs/<run>/answers/<task>.json           operator answers (gosplan unblock), with any --force warnings; one applied on the live run carries its "id"
<state>/runs/<run>/inbox/{tmp,new,cur,rejected}/<id>.json  answers delivered to a live run: written in tmp/, renamed into new/, moved to cur/ when applied or rejected/ (with <id>.reason)
<state>/runs/<run>/results/<task>.<n>/result.json  the worker's result file ($GOSPLAN_RESULT_FILE, gosplan.result/v1); the worker writes it, gosplan only reads it
<state>/runs/<run>/notify.jsonl                  notifications, gosplan.notify/v1 (task_blocked, parked, run_finished)
<state>/runs/<run>/admission.jsonl               memory admission decisions, gosplan.admission/v1 (one line per changed decision)
<state>/runs/<run>/verify-logs/.../peaks.jsonl   one gosplan.peak/v1 line per gate command, beside its log (also under merge-gates/<tree>/<k>/)
<state>/resources/peaks.jsonl                    the project's peak history admission reads; each verify's and gate run's peaks appended once
<state>/runs/<run>/budget.jsonl                  budget events (budget_*; never in events.jsonl)
<state>/budget.toml                              budget config (optional; read once per run)
<state>/verify-cache/<partition>/                verify cache (see "The verify cache"); only written when it is on
<state>/preflight/                               preflight base-gate passes and failure logs
```

`gosplan.db` opens with `synchronous=FULL` (every commit fsyncs the WAL), and
`gosplan run` refuses a DB that reads back anything else (`synchronous is N,
want 2 (FULL)`): with `NORMAL`, a power loss could drop the last commits
while `events.jsonl` (fsynced on every append) kept their events, and the
resume would halt `state_tampered` on a false alarm. This is asserted by the
pragma and its refusal, not tested: a power-loss test needs a VM or
dm-flakey, and none is in the suite. The orchestrator's event outbox reads
`events.jsonl` once per process and then appends, re-reading only when the
file was replaced or truncated.

**The prompt snapshot.** At import every task's prompt file is copied into
`<run>/prompts/<sha256>.md` and indexed in `<run>/prompts/index.json`.
Workers get their prompt only from the snapshot, so an edit to the spec dir
mid-run (by a worker or anyone) does not change what later attempts get. A
resume whose spec hash changed is refused with each changed prompt named
(`prompt changed on disk: 1.a (snapshot <sha>, now <sha>)`; or "the sequence
or a sidecar changed"): restore the file, or start a new run or a
continuation. A run created before snapshots existed is snapshotted when it
is resumed (`prompts snapshotted on resume`). A prompt that cannot be built
at dispatch blocks its task with `prompt: <error>` and spends no attempt
(it would not fix itself). The argv is built and hashed inside the dispatch
transaction and rebuilt after the worktree is prepared; if the two differ
the attempt is a start failure (`worker argv changed between the launch
record and the launch`), refunded like any other.

Every `gosplan verify` invocation gets its own `<seq>` (the lowest free one,
claimed with an atomic mkdir), so a verify left running by a crashed
`gosplan run` can never write the files a live one reads.

Run one `gosplan run` per state dir at a time. A second writer fails with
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

Environment: the orchestrator's environment minus `GOSPLAN_CLAUDE`,
`GOSPLAN_BUDGET_CONFIG` (operator settings for gosplan itself) and every variable whose name
starts with `GOSPLAN_ATTEST` or `NIGHTRUNNER_` (`GOSPLAN_RUN`, `GOSPLAN_TASK`, `GOSPLAN_ATTEMPT` and
`GOSPLAN_ATTEMPT_NONCE` are dropped from the inherited environment too, so only the values below reach the worker), plus `GOSPLAN_RUN`, `GOSPLAN_TASK`,
`GOSPLAN_ATTEMPT`, plus `GOSPLAN_ATTEMPT_NONCE` (a per-attempt nonce the orchestrator
uses to recognise its own orphaned workers after a restart), plus `GOSPLAN_RESULT_FILE` (the absolute path
`<state>/runs/<run>/results/<task>.<n>/result.json`; its directory is made empty before the launch). The attest key path is never in the argv, prompt or environment.

**Effort.** A sidecar `effort = "<level>"` adds `--effort <level>` after
`--model <m>` on every attempt of the task; preflight refuses a `claude`
whose `--help` does not list `--effort` (`claude: <path> (<version>) does
not list --effort, which <ids> set (sidecar effort)`).

**The workspace outside the scope is read-only** with the sandbox on: a
scoped task can write only `.git` and, per scope glob, the directory that
holds what it names (its longest literal directory prefix, or the nearest
existing ancestor). A write elsewhere fails with `Read-only file system`.
The result file's directory is the one writable path of the state dir in
the worker's view ([sandbox.md](sandbox.md#the-workspace)).

**The result file.** The worker may write `{"schema":"gosplan.result/v1",
"status":"done"|"blocked"|"gave_up", ...}` to `$GOSPLAN_RESULT_FILE`; when
present and valid it decides instead of the final message
([night-shift.md](night-shift.md#the-workers-result-file)).

**Retries start fresh.** Before every launch, the runner resets the task
worktree and branch to the recomputed task base (`git reset --hard <base>`,
`git clean -fdx`). The new attempt sees the previous failure only as a summary
in its prompt.

**GOSPLAN_BLOCKED.** If the worker's final result text has a line
`GOSPLAN_BLOCKED: <reason>`, the task goes to `blocked` without verification
(a result file, when there is one, wins over the marker; the marker stays
accepted for one release). Its descendants wait, as `pending`, for its
answer until its deadline (`--answer-wait`), then are abandoned. A line whose reason only says there is no
blocker (empty, `none`, `n/a`, `none - task complete`) is ignored and the task
is verified as usual.

## Retry, backoff and stall rules

- A worker silent on stdout for `--stall-timeout` is SIGKILLed with its whole
  process group; the attempt ends `stalled`. An attempt ends when its
  leader exits: the rest of the group is killed and stdout is read for at
  most 2s more, so a `setsid` child that keeps stdout open cannot hold the
  attempt (it can keep running, though: docs/trust-until-d7.md).
- **Finished, then silent, is not a failure.** When the stall kill finds
  the worker's stream ending in a success `result` line (nothing started
  after it), the turn had ended and the silence was a background Bash,
  Monitor or ScheduleWakeup left waiting. The attempt is recorded `stalled`
  but goes to verify like a clean exit; it uses no retry. The 2026-11-26
  audit found all 8 stall kills on the homelab were this.
- **SIGINT/SIGTERM** abort the run: workers are killed, `gosplan run` waits at
  most 2s (stdout) + 10s (workers, verifies) and then records the run
  `aborted` and exits 2; with a responsive `gosplan.db` that is within about 15s.
  A second signal ends `gosplan run` at once.
- A non-zero exit, a stall (other than finished-then-silent) or a `fail` verdict takes the retry path: back to
  `pending` with `not_before = now + min(retry-base*2^(n-1), 5m)` while
  attempts remain, else `failed`.
- **A usage limit does not use up an attempt.** When the worker's final
  `result` line is an error with `api_error` `usage_limit_reached` (or
  status 429 with type `rate_limit_error`) and the exit is non-zero, the
  plan's window refused the session; the task did not fail. The attempt is
  refunded (its row still ends `exited`), the task goes back to `pending`
  with reason `usage limit: waiting for reset at <time>`, and `not_before`
  is set to the latest `resetsAt` of a `rejected` `rate_limit_event` in the
  stream plus 2 minutes (5 minutes from now if the stream names no future
  reset). Every other pending task that would be ready sooner gets the same
  `not_before`, so the run does not spend one refused launch per task. No
  backoff growth, no same-failure breaker, `last_failure` unchanged. The run
  waits for the reset however far away it is; `--deadline` bounds that. Both
  waits are policy (`reconcile.Config.UsageResetSlack`, `UsageLimitBackoff`;
  no flag). The fields are undocumented claude output.
- **Infrastructure failures do not use up attempts.** An attempt whose
  worker never started (`start_failed`: worktree, prompt, launch, or
  `events.jsonl` not writable) or was lost with a crashed orchestrator
  (`lost`) is given back: `attempts_used` is not consumed and the task is
  retried after the backoff. These count toward a run-level counter
  instead: each one below `--infra-budget` parks worker starts for
  `min(--infra-backoff-base x 2^(k-1), --infra-backoff-cap)` (10s doubling
  to 5m), and `--infra-budget` (10) in a row with no worker launched in
  between halt the run `infrastructure`. A worker that never started cannot have failed. They
  are bounded per task too, across restarts: once a task has
  `--max-attempts` attempts that ended `lost` or `start_failed` (counted
  from the `attempts` table), its next dispatch blocks it with reason
  `infrastructure: N lost/start_failed attempts` instead of launching it
  again.
- `--verify-timeout` (2h) bounds one `gosplan verify`. On timeout (or SIGINT)
  `gosplan verify` gets SIGTERM, which cancels it and makes it kill its gate
  commands' process groups; after 10s its own group is SIGKILLed. A timeout
  is a could-not-verify result.
- `gosplan verify` exit 2 (could not verify) retries the verify once after 30s;
  two in a row block the task ("could not verify"). Each could-not-verify
  result also opens a `verifier` park for the same backoff as a failed
  launch: no verify or gate run starts until it ends. Could-not-verify is never
  a pass.
- **Disk soft floor.** Under `--disk-soft-floor` (default twice
  `--min-free-disk`) the run starts no worker, verify or gate run and waits
  as a `disk` park until free space is back at the floor; under
  `--min-free-disk` it still halts `disk_low`.
- **Parks** never charge an attempt, never change a task's status and never
  kill. A `disk`, `memory` or `credential` park open for `--max-park` (12h)
  halts `parked_too_long`. See [night-shift.md](night-shift.md#parks).
- **Resume.** `gosplan run --run ID` after a crash treats `gosplan.db` as untrusted:
  the task rows' static columns (tier, prompt path, deps source, deps,
  scope, allow_new_protected) and the task set must match the spec as it
  is on disk, the run base and spec hash must match the log's
  `run_started` event, the log must replay to it, the integration tip must match, and every
  passed task is verified again by SHA (no cache) before anything runs.
  Then it kills its orphaned workers and ends those attempts `lost`. A lease
  records the leader's pid, pgid and `/proc/<pid>/stat` start time, and the
  per-attempt nonce the worker got as `GOSPLAN_ATTEMPT_NONCE` (written in the
  dispatch transaction, before launch). A group is killed only if its
  pgid is the leader's pid and the leader's `/proc` pgrp, and the
  leader's start time matches or its environment carries the nonce (or,
  once the leader has exited, a live member of the group still carries
  the run's nonce or `GOSPLAN_RUN`); any
  other process holding the pid (reuse, another user's, EPERM) is left
  alone and the attempt still ends `lost`. Every live process carrying one
  of the run's nonces is killed too, which covers a crash between launch
  and recording the pid. `gosplan verify` runs with
  `GOSPLAN_ATTEMPT_NONCE=<run>.verify.<task>.<n>`, so the same sweep stops a
  crashed run's verifies before the resume starts verifying: SIGTERM, so
  `gosplan verify` cancels and kills its gate commands (which run with a
  scrubbed environment and carry no nonce), then SIGKILL after 10s. Only one `gosplan run` drives a run at a time: it holds
  an exclusive `flock` on `<state>/runs/<run>/lock`, and a second
  `gosplan run --run ID` exits 2 with "run ID is in use by another gosplan run".
  Passed tasks are not re-run. Resuming a run that already ended
  (`complete`, `halted`) reports it and changes nothing: it prints the
  report rebuilt from `gosplan.db` and exits 0 for `complete`, 1 for `halted`,
  without running the checks above and without writing any DB row, log
  line, `state.json` or `report.json` (a run finished by an older `gosplan`,
  whose log has no `integration_sha=`, is reported as it ended). Use
  `gosplan replay --check` and `gosplan status` to inspect an ended run. An
  `aborted` run (SIGINT/SIGTERM) is resumed like a crashed one: the checks
  run, it goes back to `running` and continues.

## Verdicts

The verdict comes only from `gosplan verify --base <recomputed task base> --head
<head SHA resolved at worker exit>`, run as a subprocess, with `--cache` only
when the verify cache is on (see "The verify cache"; never for a resume's
re-verification). A pass counts only if its JSON names that same base and
head. Nothing in the worktree (`DONE.md`, `VERDICT`, ...) counts.

## Signing: what a signature does and does not mean

Without `--attest-key`, verdicts are **unsigned** and the report notes
"signing is opt-in". With `--attest-key PATH` every verdict that has JSON
(pass and fail) is signed: an in-toto v1 statement with an SLSA VSA
predicate in a DSSE envelope, ed25519, at `attest/<task>.<n>.dsse.json`. A
missing key file means unsigned plus a warning, unless `--require-attest`
is set, which then fails before any task runs.

A valid signature means only: **the holder of this key made this statement
about this tree.** It does not show that the tests ran, or ran honestly.

**Workers run sandboxed by default** ([sandbox.md](sandbox.md)): the key file
and the state directory are not in the worker's view, and the key is kept out
of the repo, the workspace and the worker's argv, prompt and environment. With
`--sandbox off` workers run as the same OS user and can read the key file and
the whole state dir (`gosplan.db`, verdicts, envelopes), so a signature can
look authoritative without being unforgeable.

Check an envelope offline:

```
gosplan verify-attestation --envelope <state>/runs/<run>/attest/<task>.<n>.dsse.json \
  --pubkey <key>.pub [--tree <tree_sha>] [--verifier ID] [--resource-uri URI] \
  [--level L ...] [--allow-failed] [--json]
```

It follows the consumer steps of the SLSA VSA spec ("How to verify"):

1. the DSSE signature with `--pubkey` (always);
2. the subject: the statement is about git tree `--tree` (when given);
3. the predicate type is the SLSA VSA (always);
4. `verifier.id` equals `--verifier`, default gosplan's own
   (`https://gosplan.local/gosplan-verify`); it must not be empty;
5. `resourceUri` equals `--resource-uri` (checked only when given);
6. `verificationResult` is `PASSED`; `--allow-failed` accepts `FAILED`, to
   inspect a failed verdict's statement;
7. `verifiedLevels` contains every `--level` (repeatable).

Exit 0 when the signature is valid and every expectation is met; 1 when the
envelope is invalid (`INVALID: ...`) or any expectation is unmet (one
`REJECTED: ...` line per unmet expectation); 2 on usage errors or unreadable
files. `--json` always prints one object: `ok` (true only on exit 0),
`failures` (every unmet expectation, or the invalid-envelope error), and,
for a valid signature, `valid`, `result`, `tree_sha` and `commit_sha`.

## Mutation (advisory)

With `--mutation advisory` (default), after each **pass** the runner starts
`gremlins unleash --diff <base> ...` on a detached worktree of the head SHA, in
the background. The result is an **advisory signal about test strength on
changed lines**. It is stored on the attempt and shown with `advisory: true`.
It never changes a task's status, never blocks a dependent and never enters
the signed verdict. A missing gremlins binary is status `unavailable`. The run
waits for in-flight mutation runs before it writes the report.

Where it runs: each mutation run makes a temp dir `$TMPDIR/mutation-*` (Go's
`os.TempDir()`, usually `/tmp`), holding the detached worktree of the head
(`tree/`, registered in the project repo with `git worktree add --detach`)
and its `gremlins.yaml`. The dir and the worktree registration are removed
when the run ends. The report is `<state>/runs/<run>/mutation/<task>.<n>.json`.

## Windows and cost

Window rows come from the workers' `rate_limit_event` / `api_retry` stream
lines and the `/usage` probe text. `unifiedWindows`, `rateLimitType` and the
`/usage` text layout are **undocumented**: rows from them carry
`documented: false`. Only the budget gate (below) decides anything from
them, and only in `enforce` mode or for the run flags; in `observe` mode it
logs what it would decide. `cost_usd_estimate` is the client-side list-price
estimate claude reports, not billing or plan usage.

## Budget

`gosplan run` has a budget gate that can hold back an attempt when the plan's
rate-limit windows look too full for it. The full operator guide, with the
config keys, the surfaces and what the numbers do and do not mean, is
[gosplan-budget.md](gosplan-budget.md). This section covers what `gosplan run` itself does.

**Modes.** `--budget off|observe|enforce`. Without the flag the mode is
`budget.mode` of the config file (`--budget-config FILE`, default
`<state>/budget.toml`). A config file must set `budget.mode`, or the run
exits 2 with `budget.mode must be set`. With no config file the mode is
`observe`, and `gosplan run` prints
`gosplan run: budget: no config at <path>; observe mode (decisions logged, not enforced)`
(the same text is a report note).

| mode | what `gosplan run` does |
|---|---|
| `observe` (default) | every admission decision, breaker evaluation and settlement is computed and logged with `"enforced": false`; dispatch proceeds as without a gate |
| `enforce` | refusals park the task (it stays `pending` with a later `not_before`), breakers act, belts (`--max-budget-usd`, when `belt.usd_factor` is set) are passed to the worker. Requires an explicit `budget.cold.unit_fraction` |
| `off` | no budget code runs; `--deadline`, `--cap-window` and `--cap-usd-estimate` are rejected (exit 2) |

**Run flags** `--deadline`, `--cap-window` and `--cap-usd-estimate` are
enforced whenever they are given, in `observe` and `enforce` mode alike:
they are the operator's explicit request for this run. A deadline stops the
run (halt `deadline`); a cap drains it (halt `cap:…`). Either way the
pending tasks stay `pending` (parked, not abandoned), the report's
`budget.halt.parked` lists them, and `gosplan run --run ID` can resume them later.

**Two flags are always on**, in every mode and with no gate at all, because
they are not budget code:

- `--max-verify-errors N` (default 3, **policy**): N consecutive
  could-not-verify results across the run halt it `verifier_error`
  (the per-task limit of two still blocks the task first).
- `--stall-quiet-max D` (default 15m, **policy**): a worker's
  `system/api_retry` line extends its stall deadline by
  `min(retry_delay_ms, D)`, so claude's own rate-limit wait is not killed as
  a stall, and one line cannot buy an unbounded wait.

**Where the events are.** Budget events go to
`<state>/runs/<run>/budget.jsonl` (types `budget_input`, `budget_decision`,
`budget_settle`, `budget_breaker`, `budget_fit`, `budget_probe`,
`budget_halt`), with the same envelope as `events.jsonl` but never in it.
They are written to `gosplan.db` (`budget_events`) inside the transaction that
made the decision and flushed to the file on every tick and at the end of the
run. `gosplan replay --check` recomputes every recorded decision from its recorded
inputs when `budget.jsonl` sits next to `--log`; that shows each decision
follows from its inputs, not that the inputs were true.

**What it does not claim.** Admission reduces rate-limit stalls; it does not
prevent them. Token and USD figures are estimates. Window utilisation from
`unifiedWindows`, `rateLimitType` and `/usage` text is undocumented.
`--max-budget-usd` does not cap plan usage. Every budget default is policy.

Inspect it with `gosplan budget`, `gosplan budget explain TASK` and
`gosplan budget calibrate` ([gosplan-budget.md](gosplan-budget.md)); `gosplan status` prints one
`budget:` line and `report.json` has a `budget` block.

## Inspecting a run

```
gosplan status --state-dir <state> [--run ID] [--json]     # tasks, attempts, verdicts, windows; text mode ends with "why:" (halt reason, each failed task's reason and last gate log line)
cat <state>/runs/<run>/report.json
gosplan replay --log <state>/runs/<run>/events.jsonl --state <state>/runs/<run>/state.json --check   # + budget.jsonl when present
gosplan budget --state-dir <state> [--json]                  # pools, headroom at the horizon, reservations, breakers
gosplan budget explain TASK --state-dir <state> [--run ID]   # why a task is or is not admitted now
gosplan budget calibrate --state-dir <state> [--json]        # estimate and projection checks
gosplan verify-attestation --envelope ... --pubkey ... --tree ...
gosplan stats [--project P | --state-dir <state>] [--json]  # baseline metrics of every run, and their total
git -C <project> log gosplan/<run>/integration
```

On a running run `gosplan status` prints every open park, one line each
(`parked: <kind>[ (<task>)]: <reason>`, then `; until <RFC 3339>` and/or
`; rechecking every <duration>`), and `--json` has
`"parks": [{"kind","task","reason","since","until","recheck_seconds","rule"}]`
(`[]` for a run that is not running). `<run dir>/notify.jsonl` and
`<run dir>/admission.jsonl` say what the run told the operator and why a
start waited ([night-shift.md](night-shift.md)).

### Baseline metrics (`metrics`, `gosplan stats`)

`report.json` has a `metrics` block, computed only from what gosplan already
records (attempt and task rows, the run's `answer` events, the run dir's
`subset.json` and `answers/`).
`gosplan stats` prints it for every run of a state dir, oldest first, and a
`total` that sums every count and token object and recomputes each rate from
the summed numerator and denominator (`--json`: schema `gosplan.stats/v1`
with `runs[]` and `total`; it opens the DB read-only).

| key | definition |
|---|---|
| `attempts`, `passed_attempts` | attempts of the run; those whose verdict is pass |
| `first_attempts`, `first_attempt_passes`, `first_attempt_pass_rate` | attempts numbered 1; those that passed; their ratio (null when `first_attempts` is 0) |
| `verified_attempts` | attempts with a pass or fail verdict (not could-not-verify, not never verified) |
| `false_claims`, `false_claim_rate` | attempts whose worker said done (exit 0, no `GOSPLAN_BLOCKED`) and whose verdict is fail; over `verified_attempts` (null when 0) |
| `tokens_passing`, `tokens_not_passing` | token sums of passing and of all other attempts, each `{input, output, cache_read, cache_create}`; never weighted into one number (weights are prices, which are policy) |
| `tasks`, `tasks_passed` | tasks of the run; those that passed |
| `interventions` | one per `answer` event of the run (an answer given with `gosplan unblock` on the live run and applied in place), plus 1 if the run is a continuation and one per answer the operator gave on the ended run it continues; the latter are recorded in `subset.json` (`answered`) when the continuation is created, so they never change later and an answer carried down a chain counts once. An answer applied on a live run is counted in that run only: its `answers/<task>.json` carries an `"id"`, and a continuation that copies it does not count it again. A `subset.json` from before `answered` counts the copied answers whose `run` is the on-run and that have no `id`. A run dir file that cannot be parsed drops `metrics` with a report note instead of failing the report |
| `waste_per_passed_task` | `tokens_not_passing / tasks_passed` per component (null when no task passed) |
| `by_model[]` | the attempt counters and token sums per model |

### `argv_sha256`

Every `launch` event in `events.jsonl` carries `argv_sha256`: the lowercase
hex sha256 of the worker's claude argv (the one in
`attempts/<task>.<n>.claude-argv.json`, before any sandbox wrapping) with
its elements joined by single NUL bytes, no trailing NUL. Recompute it:

```
jq -j 'join("\u0000")' <state>/runs/<run>/attempts/1.a.1.claude-argv.json | sha256sum
```

The argv includes the prompt, so this ties each launch to the exact prompt
text from the snapshot. Secrets reach a worker through its environment,
never its argv.
