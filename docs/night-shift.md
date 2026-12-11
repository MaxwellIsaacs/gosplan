# Night shift: what a run does without a human

A `gosplan run` left alone overnight waits out what it can wait out, says
so, tells the operator when it needs them, takes the answer without being
restarted, and does not start more verifies than the host has memory for.
This page covers parks, the answer loop, memory admission, notifications
and the self-hosting launch. Flags are in [gosplan-run.md](gosplan-run.md#flags);
the sandbox is in [sandbox.md](sandbox.md).

## Parks

A **park** is the run, or one task, starting nothing (or nothing of one
class) and waiting to resume by itself. A park never changes a task's
status, never charges an attempt and never kills a process. Only a halt
kills, and a halt ends the run.

| kind | what begins it | what it stops | what ends it |
|---|---|---|---|
| `credential` | the worker's credential is missing or has less than `--sandbox-token-min-life` left (sandbox on, `--sandbox-credential token`) | worker starts | the next dispatch that finds a usable credential; the source is re-read every `--sandbox-credential-recheck` |
| `usage_limit` | a worker is refused by the usage limit | worker starts | the first dispatch at or after the window's reset |
| `disk` | free space under `--disk-soft-floor` | workers, verifies, merge and tip gate runs | free space back at the soft floor |
| `infrastructure` | the k-th failed launch in a row, k below `--infra-budget` | worker starts | its `until`: `min(--infra-backoff-base x 2^(k-1), --infra-backoff-cap)` after the begin |
| `verifier` | the k-th could-not-verify result, k below `--max-verify-errors` | verifies, merge and tip gate runs | its `until`, the same backoff |
| `memory` | memory admission refuses a start (see Admission) | the refused start (the run-level park is rechecked every poll) | no start is waiting for memory any more |
| `answer` | a blocked task whose answer wait is above 0 (see The answer loop) | nothing (it holds the run open) | the answer, or its deadline |

Every park is a `park` event in the run's log, with a `kind`, a `state`
(`begin` once, `end` once), a `reason`, and when it has them an `until`
(RFC 3339), a `recheck_seconds` and, for an `answer` park, the `rule`. The
envelope's task is the task for an `answer` park and empty for the others.
Parks live in the orchestrator's memory: a park open when the orchestrator
dies has a `begin` and no `end`, and the resumed run (`gosplan run --run R`)
re-derives what is still open and writes a new `begin`. The replay check
passes with that.

`disk`, `infrastructure` and `verifier` parks print one line when they
begin and one when they end (`gosplan run: parked (disk): ...`,
`gosplan run: park ended (disk): ...`). The credential park prints its own
reason.

**`--max-park`** (12h, policy). A `disk`, `memory` or `credential` park open
this long halts the run `parked_too_long: <kind> for <duration>
(--max-park): <reason>`, with the park's `end` written first. The other
kinds end by themselves.

**`gosplan status`** on a running run prints every open park:

```
parked: disk: 1.0 GB free; rechecking every 2s
parked: answer (1.a): which port?; until 2026-12-10T15:00:00Z
```

`; until <RFC 3339>` and `; rechecking every <duration>` appear when the
park has them. `--json` has `"parks": [{"kind", "task", "reason", "since",
"until", "recheck_seconds", "rule"}]`, `[]` for a run that is not running.

**Infrastructure and verifier.** A failed launch (the worker never started
or was lost) below `--infra-budget` (10) parks worker starts for the
backoff; the failure that reaches the budget halts `infrastructure: <n>
infrastructure failures in a row, no worker launched; last: ...`. A
could-not-verify result waits the same backoff as a `verifier` park;
`--max-verify-errors` (3) in a row still halts `verifier_error`.

**Disk.** Under `--disk-soft-floor` (default twice `--min-free-disk`) the
run starts nothing new and waits; under `--min-free-disk` it still halts
`disk_low`.

**No progress.** `--progress-timeout` (2m) is the time a task may sit with
nothing running, verifying, waiting or parked before the run halts
`no_progress`. A blocked task waiting for its answer, the pending tasks
behind it, and a start admission refused are not stuck.

**After an abort or a halt** the reconciler kills what still holds one of
this run's attempt nonces (a worker's child in its own session included).

## The answer loop

### The wait

When nothing is running or ready and a task is `blocked`, the run does not
end at once. Each blocked task has a **deadline**: the time of its
`task_state` event to `blocked` (the `ts` column of that row of the
`events` table, the transition time) plus its answer wait. While any
deadline is ahead the run stays `running` and the descendants of blocked
tasks stay `pending`. When every deadline has passed the run ends as
before: `not passed: ...`, descendants `abandoned`, exit 1.

The wait is `reconcile.AnswerWaitFor`. The most specific rule wins:

| rule | from |
|---|---|
| `task` | the task's sidecar `answer_wait` |
| `kind:<k>` | `--answer-wait-kind <k>=<duration>`, where `<k>` is the block's kind by its reason's prefix: `question` (`GOSPLAN_BLOCKED:`), `merge_gate` (`merge_gate:`), `verify_error` (`could not verify:`), `infrastructure` (`infrastructure:`), `merge_conflict` (`merge conflict preparing worktree:`), `prompt` (`prompt:`), `other` |
| `run` | `--answer-wait`, or `$GOSPLAN_ANSWER_WAIT` |
| `default` | 12h (policy, Max's decision of 2026-12-08: "if you aren't on your phone at 3am you might be at 3pm") |

A wait of 0 ends the run at once, as before, with no park. `--answer-wait 0`
(or `GOSPLAN_ANSWER_WAIT=0`) turns the loop off for a run. A `failed` task
never waits. A block made by a halt (`integration_conflict`, `tip_gate`) is
not waited for: the run has ended. A budget halt is never delayed by a park.

Within one poll (2s) of the block, the run writes an `answer` park for the
task: `until` the deadline, `rule` the rule, reason the first line of the
blocked reason. One `begin` per block. It ends when the task is answered or
its deadline passes.

A blocked task whose deadline passed while another's is still open can
still be answered: the run is live, so its inbox is still read.

### The notification

With the notifier (see Notifications) a `task_blocked` line is written for
the block, with `deadline` the same instant as the park's `until`, and
`next` the command that answers it:

```
["gosplan","unblock","--project",P,"--state-dir",S,"--run",R,"--task",T,"--answer"]
```

The consumer appends the answer text and runs it.

### `gosplan unblock` on a live run

On a run whose row is `running` (whether or not its orchestrator is alive):

- the task must be `blocked`, else exit 2 with `task <T> is <status> in run
  <R>; only a blocked task of a live run takes an answer`;
- the path gate runs as for an ended run: an answer that names paths the
  task cannot change is refused (exit 2, `the answer names paths task <T>
  cannot change; it would block again: ...`) unless `--force`, which turns
  the problems into the answer's `warnings` and sets `"forced": true`;
- the answer is written to `<run dir>/inbox/tmp/<id>.json` (0600,
  directories 0700) and renamed into `inbox/new/`. `<id>` is
  `<UTC time 20060102T150405.000000000Z>-<task>-<8 hex>`;
- it prints `gosplan unblock: delivered to run <R> for <T> (<id>)` and exits
  0. It never writes `gosplan.db` or `answers/`: the reconciler does.

On every poll the reconciler takes `inbox/new/*.json` in name order. A file
that is not a valid answer for a blocked task of this run moves to
`inbox/rejected/<id>.json` with the reason in `<id>.reason`. A valid one is
applied **once**: `answers/<task>.json` is written (with the `id`), then in
one transaction the task goes `blocked -> pending` with reason
`answered: <id>`, its attempts and verify errors reset to 0, its backoff
cleared, an `answer` event `{id, sha256, forced}` appended (the sha256 of
the inbox file), and the `answer` park ended; then the file moves to
`inbox/cur/`. A crash between the commit and the move leaves the file in
`new/`; the next poll (or the resumed run) finds its `answer` event and only
moves it. The next attempt's prompt carries the answer.

On a `halted` or `aborted` run `gosplan unblock` works as before (it writes
`answers/<task>.json`, prints `recorded for ...`, and the answer reaches a
`--continue` run). A `complete` run takes no answer.

Known limit: an answer to a task blocked with `infrastructure: <n>
lost/start_failed attempts` resets its attempts, but that bound counts
attempt rows and blocks the task again at its next dispatch.

### The worker's result file

Every worker has `GOSPLAN_RESULT_FILE` in its environment:
`<state>/runs/<run>/results/<task>.<attempt>/result.json`. The directory is
made, empty, before the launch, outside the worktree; with the sandbox on it
is the one writable directory of the state dir in the worker's view. The
worker may write one JSON object there:

```
{"schema": "gosplan.result/v1", "status": "done"}
{"schema": "gosplan.result/v1", "status": "blocked", "question": "<what you need>"}
{"schema": "gosplan.result/v1", "status": "gave_up", "reason": "<why>"}
```

After the worker exits (and only when the exit was not usage-limited, not
an environment failure and not a budget stop: those decide first), the file
is read if it is a regular file (opened without following a symlink) of at
most 64 KiB:

- `blocked`: the task is blocked with reason `GOSPLAN_BLOCKED: <question>`,
  whatever the final message or the exit code said;
- `gave_up`: the attempt is consumed, not verified, and retried with the
  failure `gave up: <reason>`;
- `done`: nothing is trusted; the exit code, the commits and verify decide.
  A `GOSPLAN_BLOCKED:` marker in the final message is then ignored.

The file wins over the marker. With no file the final message decides as
before: the `GOSPLAN_BLOCKED:` marker is still accepted for one release. A
file that is not valid (a symlink, not a regular file, over 64 KiB, not
JSON, another schema, an unknown status, `blocked` with no question) is
ignored with one line, `gosplan run: task <id> attempt <n>: result file
ignored: <why>`. An attempt reads only its own file.

## Admission

**Verify slots.** `--verify-slots` (1, policy) bounds the verifies, merge
gate runs and tip gate runs in flight together. A task waiting for a verify
slot holds no `--max-parallel` slot. The two bounds are separate:
`--max-parallel` is checked when a worker is dispatched (workers plus
verifies already started), and a verify starts as soon as a verify slot is
free, without waiting for a `--max-parallel` slot. So while workers fill
`--max-parallel`, a verify can still start, and workers plus verifies can
briefly reach `--max-parallel` + `--verify-slots`. On a small host, lower
`--max-parallel` rather than counting on it to bound verifies.

**Memory.** Before a worker, a verify or a gate run starts, gosplan reads
`MemAvailable` from `/proc/meminfo` and admits the start when

```
mem_available - outstanding >= need + mem_reserve
outstanding = max(0, sum(need of starts in flight) - max(0, base_available - mem_available))
```

`base_available` is `MemAvailable` when the oldest start still in flight was
admitted: the drop since then is taken as memory those starts already use.
`mem_reserve` is `--mem-reserve` (1 GiB, policy). A worker's `need` is 0:
workers are not measured. A verify's or gate run's `need` is the largest,
over its gate commands, of the `--mem-quantile` (0.9) nearest-rank quantile
of that gate's recorded peaks (matched by gate name and the sha256 of its
command) in the project's history, `<state>/resources/peaks.jsonl`. A gate
with no recorded peak **runs alone**: no other verify or gate run is in
flight while it runs, and its run is the observation.

A refused start begins a run-level `memory` park (rechecked every poll) and
waits. Each changed decision is a line of `<run dir>/admission.jsonl`
(`gosplan.admission/v1`).

**Peaks.** Every gate command `gosplan verify` runs leaves one
`gosplan.peak/v1` line in `peaks.jsonl` in its log's directory: `schema, ts,
gate, cmd_sha256, exit_code, timed_out, duration_ms, peak_bytes, source,
lower_bound`. After each verify and gate run the reconciler appends those
lines to the history, each once.

What is unverified, and what to expect from it:

- `source` `rusage` (the default) is the largest single process, a
  **lower bound**. `cgroup` peaks (the whole tree) exist only in a systemd
  scope gosplan made, that is with `--sandbox-memory-max` or
  `--sandbox-tasks-max`.
- The drop in `MemAvailable` is attributed to gosplan's starts, though other
  processes move it too: the rule is conservative when they free memory
  and optimistic by what they take.
- Two orchestrators on one host each see only their own starts.
- Workers are not measured (`need` 0).

## Notifications

The notifier follows the run's `events.jsonl` and appends one
`gosplan.notify/v1` line per notification to `<run dir>/notify.jsonl`:

| kind | when |
|---|---|
| `task_blocked` | one per `task_state` event to `blocked`, with the question, the `deadline` (empty when the run does not wait) and the `next` command that answers it |
| `parked` | a park of any kind but `answer` that has been open for `--notify-after` (10m, policy) with no `end`; once per park, however long it lasts |
| `run_finished` | the run ended `complete` or `halted` (never `aborted`) |

Fields: `schema, seq, ts, kind, run, project, state_dir, spec_dir, task,
status, reason, question, park_kind, deadline, event_seq, next, headline,
body`. Each event is notified exactly once per run, across resumes: the
lines already in `notify.jsonl` are read first.

**`--notify-cmd PROG`** runs `PROG <headline> <body>` for every line, with
the line's JSON on stdin, no shell, in its own process group, stopped after
`--notify-timeout` (30s, policy). Lines are delivered one at a time, in
order. A failure prints `gosplan run: notify: <PROG>: <what>` and changes
nothing else: not the run, its exit code or `notify.jsonl`.

A minimal PROG:

```sh
#!/bin/sh
# $1 headline, $2 body; the gosplan.notify/v1 line on stdin.
cat >> "$HOME/gosplan-notify.jsonl"
exec notify-send "$1" "$2"
```

Keep secrets (a bot token, say) out of the program's own argv: read them
from a file or the environment inside it.

## The self-hosting launch

Gosplan runs its own operations. Its gate needs the user systemd bus
(`systemd-run --user --scope`, for the limits tests and the ratchets) and
the Nix daemon socket (`nix shell`), which a sandboxed verify does not get
by default. Two flags give them to verify, and to verify only:

- `--sandbox-verify-socket PATH` (repeatable): a unix socket bound
  read-write into the verify and mutation profiles, never a worker's or the
  extract profile;
- `--sandbox-verify-env NAME` (repeatable): a variable of gosplan's
  environment passed to sandboxed verify and mutation commands, when set.

With `--sandbox on`, preflight runs the base gates in the verify sandbox: if
the gate cannot run sandboxed, the launch is refused before a token is
spent. The launch shape for Gosplan's own runs:

```
gosplan run --sandbox on --sandbox-verify-net pasta \
  --sandbox-verify-socket /run/user/<uid>/bus \
  --sandbox-verify-socket /nix/var/nix/daemon-socket/socket \
  --sandbox-verify-env DBUS_SESSION_BUS_ADDRESS \
  --sandbox-memory-max 5G ...
```

`--sandbox-memory-max 5G` is policy, with no observed basis.

**The accepted risk.** A verify command that holds the user bus can start
units outside the sandbox, and one that holds the Nix daemon socket can ask
the daemon to build. Verify runs code a worker wrote, its tests included, so
this is a self-verify mode and not a boundary against an adversarial worker:
workers stay confined, but a test they write can reach the host when verify
runs it. It is narrower than `--sandbox off` only in that a worker's own
session never holds either socket. ([sandbox.md](sandbox.md#verify-only-sockets-and-environment)
says the same.)

Stage 2 of OPERATION_STAMINA itself ran with `--sandbox off` (the documented
fallback), so this launch shape has not yet carried a full operation.

## The numbers and their basis

| flag | default | basis |
|---|---|---|
| `--verify-slots` | 1 | policy: on the 4-core, 7.5 GB host a second concurrent suite made a verify time out |
| `--mem-reserve` | 1 GiB | policy, no observed basis |
| `--mem-quantile` | 0.9 | the budget governor's quantile |
| `--progress-timeout` | 2m | the existing `ProgressTimeout` |
| `--disk-soft-floor` | 2 x `--min-free-disk` | the level preflight warns at |
| `--infra-backoff-base` | 10s | the retry path's `core.BaseRetryDelay` |
| `--infra-backoff-cap` | 5m | the retry path's `core.MaxRetryDelay` |
| `--infra-budget` | 10 | the existing `MaxInfraFailures` |
| `--max-park` | 12h | policy, Max's decision |
| `--answer-wait` | 12h | policy, Max's decision |
| `--notify-after` | 10m | policy, no observed basis |
| `--notify-timeout` | 30s | policy, no observed basis |

Two environment variables set flag defaults, and the test suites set both:

- `GOSPLAN_MIN_FREE_DISK` sets `--min-free-disk`'s default. The suites set
  256M, because the verify sandbox's `/tmp` is a tmpfs under the disk soft
  floor.
- `GOSPLAN_MEM_RESERVE` sets `--mem-reserve`'s default. The suites set 1
  (byte), so a green test is not refused for want of the 1 GiB reserve on a
  busy host.

A wrapper that expects a blocked run to end at once sets
`GOSPLAN_ANSWER_WAIT=0`, as the conformance fixture and the `cmd/gosplan`
test binary do.
