---
name: gosplan-drive
description: Operate gosplan end to end: preflight and launch `gosplan run` on a spec, watch it, read why a task failed, resume or re-run, review and merge the integration branch, clean up, and read the budget/usage surfaces. Use when asked to run, watch, debug, rerun, ship or cost a gosplan run. (Writing the spec is gosplan-spec's job.)
---

# Drive gosplan

If `~/.config/gosplan/operator.md` exists, read it first. It holds this
machine's specifics (which host runs gosplan, the binary path, resource
policy, notifications) and overrides the defaults below.

Deeper references, in the gosplan repo: `docs/gosplan-run.md` (flags, halt
reasons, state layout, resume rules), `docs/gosplan-budget.md` (budget gate),
`docs/trust-until-d7.md` (what a worker can and cannot get away with). Read
them before guessing.

## Build

```
CGO_ENABLED=0 go build -o gosplan ./cmd/gosplan     # in the gosplan repo
gosplan version
```

## Preflight

All of these, every time:

1. **Spec validates.**
   `gosplan run --spec <op> --project <proj> --dry-run`
   prints every task with its deps, the waves it would run in, and advisory
   `lint:` lines (scope gaps, shared scope, old-harness prompts). Exit 0,
   no `unknown key` warnings and no `lint:` line; fix the spec for each
   one, it is a likely failed attempt.
2. **`nightrunner.toml` is committed at the base.** The verifier reads it
   from the base commit (`--base`, default `HEAD`), never from the working
   tree. `git -C <proj> show <base>:nightrunner.toml` must print it. A
   missing config is a could-not-verify on every task.
3. **The base is what you mean.** `--base` is resolved once at start. Use a
   named ref (`base/<op>`) rather than whatever `HEAD` is; you will want it
   again for a re-run.
4. **The verify commands pass at the base, inside their timeouts.**
   `gosplan run` checks this itself (base gates): before a new run or a
   continuation it runs every `[verify]` command once in a clean export of
   the base (no `.git`, fresh `HOME`) and exits 2 if
   - a gate fails at the base (one run had 171 ruff errors at its
     base; task 1.a failed verify for 48 minutes for errors it did not
     write). Fix: commit the fix to the base and relaunch, or correct the
     command in `nightrunner.toml`;
   - a gate passes but takes longer than its `[verify.timeouts]` value
     (one run: `test_seconds = 400`, the suite took about 620s, every task
     timed out). Fix: set the timeout the message names (1.5x the measured
     time). Over two thirds of the timeout is a WARNING: raise it, verifies
     run while other workers load the machine.
   The first check costs one full run of the gates; a pass is cached under
   `<state>/preflight/` per base tree, commands and PATH, and a resume
   (`--run`) does not repeat it. `--dry-run --project` runs the same check
   and prints `FAIL:` lines, so do the dry-run before you walk away.
   **Greenfield:** when the base is expected to fail its gates (the first
   task creates the project), launch with `--skip-base-gates`, and only
   then.
5. **The sandbox can start, with a credential.** `echo ${CLAUDE_CODE_OAUTH_TOKEN:+set}`
   prints `set` (else run `claude setup-token` once and export it; see
   `docs/sandbox.md`). `gosplan run --spec <op> --project <proj> --dry-run`
   with the sandbox on runs the probe and prints the sandbox profile (mounts,
   env names, credential source, net mode, deny list, limits); a
   `gosplan run: sandbox unavailable: <reason>` line is the thing to fix
   (`docs/sandbox.md`, Troubleshooting). A toolchain under `~` that the gates
   need must be passed with `--sandbox-ro`.
6. **The launch environment is the one the run will see.** `gosplan run`
   preflights this itself (claude flags, every gate command on PATH, the
   base gates of step 4, free disk for this run, stale runs, the spec lint)
   and exits 2 with a list in which every line names its fix; `--dry-run --project`
   shows the same checks without starting. Pin PATH and the binaries in
   `nightrunner.toml` `[env]` so a tmux PATH cannot differ. By hand: Check from the
   same shell (or tmux session) you launch from, because a tmux or cron PATH
   differs from your login shell's:
   - `command -v claude && claude --version`: the `claude` gosplan will
     exec must accept `--permission-mode bypassPermissions` and
     `--output-format stream-json`. An old one (one run found 0.2.109
     on PATH) dies on the flags in every attempt.
   - The first word of every `[verify]` command resolves: `command -v nix`,
     `command -v go`, and so on. If one is missing anyway, the first verify
     that hits exit 127 halts the run `environment` with the attempt
     refunded (one run lost about 3 hours to this before the halt existed).
7. **Headroom.** Each task gets a full worktree plus cold build caches, and
   `budget.jsonl`/`events.jsonl` keep growing. Check free disk and RAM for
   `--max-parallel` workers plus their verifies. Preflight refuses a new
   run unless the state dir's filesystem has
   max(`--min-free-disk`, concurrent tasks x the largest build cache seen
   in this project's task worktrees) free, and names the `--max-parallel`
   that would fit. With no build cache seen yet (first run, or a shared
   target dir outside the worktrees) only the fixed `--min-free-disk` (3G)
   applies: set it to your policy then (one Rust project's runs needed 12+ GB).
   While running, a run still halts `disk_low` under `--min-free-disk`
   before its logs tear.
   Reclaim first with `gosplan clean --project <proj>` (dry run; `--yes`
   deletes worktrees of passed/merged tasks of ended runs, never a live
   run or a branch). For Rust/Node projects put `[clean]
   sweep_caches_on_pass = true` and `reclaim_on_disk_low = true` in
   `nightrunner.toml`.
8. **Usage window.** `gosplan budget --project <proj>` (or `gosplan status`)
   shows the observed five-hour and weekly windows. Launching into a nearly
   full window means workers stalling on rate limits.

## Launch

Detach it. A run takes hours.

```
tmux new-session -d -s gosplan-<op> "cd <proj> && \
  gosplan run --spec <op> --project <proj> --base <ref> \
    --max-parallel 3 --model sonnet --retry-model opus 2>&1 | tee -a ~/<op>.log; \
  echo GOSPLAN_EXIT=\${PIPESTATUS[0]} | tee -a ~/<op>.log; exec bash"
```

Use `${PIPESTATUS[0]}`, not `$?`: after `| tee`, `$?` is tee's exit and
reads 0 even when the run halted.

The first lines print the run id and the state dir
(`$XDG_STATE_HOME/gosplan/<project>-<hash>/`). Note both.

Useful flags: `--deadline HH:MM` (no new attempt after it; live ones
stop), `--cap-window five_hour=0.8`, `--max-attempts`, `--stall-timeout`,
`--max-turns`. Exit codes: 0 complete, 1 halted, 2 setup error or aborted.

Night flags worth setting on an unattended run (`docs/night-shift.md`; the
defaults are policy and usually right):

- `--notify-cmd PROG`: PROG gets `<headline> <body>` and the
  `gosplan.notify/v1` line on stdin for each `task_blocked`, `parked` (after
  `--notify-after`, 10m) and `run_finished`. No shell; keep secrets out of
  its argv.
- `--answer-wait 12h` (default): how long a blocked task holds the run open
  for `gosplan unblock`. `--answer-wait-kind question=2h` to wait less for
  one kind; `--answer-wait 0` to end at once as before.
- `--verify-slots 1` (default) and `--mem-reserve 1G`: keep verifies from
  overcommitting a small host. On the 7.5 GB thinkpad leave them.
- `--max-park 12h`: how long a `disk`, `memory` or `credential` park may
  last before the run halts `parked_too_long`.

Gosplan's own operations (self-hosting, sandbox on): the gate needs the
user bus and the Nix daemon in verify only:

```
--sandbox on --sandbox-verify-net pasta \
  --sandbox-verify-socket /run/user/$(id -u)/bus \
  --sandbox-verify-socket /nix/var/nix/daemon-socket/socket \
  --sandbox-verify-env DBUS_SESSION_BUS_ADDRESS --sandbox-memory-max 5G
```

That is a self-verify mode: a test a worker writes can reach the host when
verify runs it. If preflight refuses it (the base gates cannot run in the
verify sandbox), the fallback is `--sandbox off` without those flags.

## Watch

```
gosplan status --project <proj> [--run ID]       # tasks, attempts, verdicts, windows
gosplan status --project <proj> --json | jq ...
tail -f <state>/runs/<run>/events.jsonl
grep -E 'halted|complete|GOSPLAN_EXIT' ~/<op>.log
```

On a running run `gosplan status` also prints each open park
(`parked: <kind>[ (<task>)]: <reason>; until ...; rechecking every ...`).
`<state>/runs/<run>/notify.jsonl` has what the run told the operator;
`<state>/runs/<run>/admission.jsonl` why a start waited for memory.

Task states: `pending` → `running` → `verifying` → `passed` | `failed` |
`blocked` | `abandoned` (a dependency did not pass). A task with
`not_before` in the future is in retry backoff or parked by the budget gate;
`gosplan budget explain <task> --project <proj>` says which.

## When a task fails

Start with `gosplan status`: its `why:` section gives the halt reason and,
for each failed task, its reason and the last line of the failing gate's
log. Then read the evidence, not the worker's account of it:

1. **The verdict:** `<state>/runs/<run>/verify/<task>.<n>.<seq>/verdict.json`.
   `jq -c '.failed_gates, (.gates[] | {name, status})' verdict.json`. Gates
   run in order: `object_integrity`, `committed_work`, `locked_paths`,
   `protected_paths`, `scope`, `commands_present`, `clean_checkout`,
   `cmd:test`, `cmd:lint`, `cmd:build`, `cmd:custom[i]`. The common ones:
   - `scope`: the worker wrote outside its `scope`. The prompt's file list
     and the sidecar disagree, or the task really needs more files.
   - `protected_paths` with `A <path>`: the task added a test but its sidecar
     lacks `allow_new_protected = true`. With `M`/`D`: it edited an existing
     test, which no task may do.
   - `locked_paths`: it touched `nightrunner.toml`, `CLAUDE.md`, `.claude/**`
     or a project lock.
   - `committed_work`: the worker exited without committing.
   - `cmd:*`: real failure; `verdict.stderr` and the `verify-logs/` dir
     have the output.

   No `verify/<task>.<n>.*` dir at all means the attempt never reached the
   verifier (non-zero exit, stall): go to step 2.
2. **What the worker did:** `attempts/<task>.<n>.stream.jsonl` (the full
   stream-json) and `.stderr`. The final `result` line has its last message,
   and any `GOSPLAN_BLOCKED:` reason.
3. **Stalls and infrastructure:** an attempt that ended `stalled` was silent
   for `--stall-timeout`; `start_failed`/`lost` are infrastructure and do not
   use up attempts.

The halt reason in the log or report names what stopped the run
(`docs/gosplan-run.md`, Halt reasons). Two come from the merge and tip
gates (`docs/gosplan-run.md`, "Merge and tip gates"):

- **A task `blocked` with `merge_gate: base of <task> merging <deps> ...
  fails cmd:<gate>`** (no attempt was spent; the run is not halted by it):
  the deps each passed on their own, but their merge fails the `[verify]`
  commands. The log path is in the reason
  (`<run>/merge-gates/<tree>/<k>/`, record `<run>/merge-gates/<tree>.json`).
  The fix belongs to the deps (or the spec: they needed a dependency between
  them). Fix on top of the run and `--continue <run> --base <fix>`.
- **Halt `tip_gate: task <id> (head ..) turns cmd:<gate> red on the
  integration tip; not integrated: ...`**: every task passed and merged
  cleanly, but the tip fails the suite. Bisection blamed the first merge
  that turns it red; that task is `blocked` and the integration branch was
  moved back to the last green merge, so the branch is green. Read
  `<run>/merge-gates/*.json` (`why.tip_prefix`) for the gate runs. `tip_gate:
  the run base fails ...` means the base itself is red (the base gates were
  skipped or the environment changed).
- **A task blocked on a live run:** the run waits for its answer until the
  deadline (`parked: answer (<task>): ...; until <time>`). Answer it in
  place, with no `--continue`:
  `gosplan unblock --project <proj> --run <ID> --task <T> --answer "..."`
  prints `delivered to run <ID> for <T> (<id>)`; within one poll the task
  is `pending` again (`answered: <id>`) and its next attempt carries the
  answer. If the deadline passes first, the run ends `not passed` and the
  old way applies (unblock the halted run, then `--continue`).
- **What each park means and what ends it:** `disk` (free space under
  `--disk-soft-floor`; ends when space is back: run `gosplan clean`),
  `memory` (admission refused a start; ends when memory frees),
  `infrastructure` / `verifier` (backoff after a failed launch or a
  could-not-verify; ends at its `until`), `usage_limit` (ends at the window
  reset), `credential` (see below), `answer` (ends with the answer or the
  deadline). A park never fails a task; `parked_too_long` after
  `--max-park` is the only halt.
- A run that seems idle with tasks `pending` and no attempts may be **parked
  on the credential** (stderr: `sandbox credential: ... new attempts wait`):
  the `.credentials.json` token is near expiry. It resumes by itself;
  `claude setup-token` plus `export CLAUDE_CODE_OAUTH_TOKEN` ends it for good.

## Resume or re-run

- **Resume** (crash, Ctrl-C, reboot, deadline or cap park):
  `gosplan run --spec <op> --project <proj> --run <ID>`. There is no
  `--resume` flag. Resume refuses if the spec changed since import ("spec
  changed since import", exit 2). It re-verifies every passed task by SHA
  before continuing. A run that already ended `complete` or `halted` is only
  reported, not continued.
- **Continue a halted run** (a task failed, an `environment` or
  `disk_low` halt): fix the cause (the failing prompt, PATH, disk), then
  `gosplan run --spec <op> --project <proj> --continue <ID>`. That is a new
  run of every task that did not pass, based on the old run's passed work;
  the spec may have changed. `--on-run <ID> --only 4.a,4.b` picks the tasks
  yourself. `gosplan status` on a halted run prints the exact command.
  A continuation's preflight runs the base gates on the continuation base
  and lints only the tasks it will run: tasks that passed in `<ID>` are
  skipped, so never add `gosplan-lint: allow` comments to a passed task's
  prompt. Check first with `--dry-run --continue <ID>` or
  `gosplan lint-spec --spec <op> --project <proj> --on-run <ID>`.
- **Stale run** (the row says `running` but the orchestrator died: a kill
  -9, an OOM, a reboot). `gosplan status` shows `running
  (stale: orchestrator gone ...)` and preflight notes it. Resume it with
  `--run <ID>` if its run directory is intact; otherwise `--continue <ID>`
  marks it halted (`orchestrator_dead`), reaps the workers it left behind,
  and reruns what did not pass. A run whose lock is held by a live
  orchestrator is never touched: `--continue` on it is refused.
- **Answer a blocked task** instead of editing its prompt, when the
  `GOSPLAN_BLOCKED` reason is a question or a contradiction you can settle
  in a sentence: `gosplan unblock --project <proj> --run <ID> --task <id>
  --answer "<answer>"`, then `--continue <ID>`. The answer and the
  worker's reason go into that task's prompt on every attempt of the
  continuation. If the fix is a wrong prompt, fix the prompt instead; if
  it is a protected or locked test that cannot pass, neither will help:
  `unblock` refuses an answer that names such a file (`--force` overrides,
  recorded). That is a human commit on top of the integration tip, then
  `--continue <ID> --base <fix branch>`; or, when a task should own the
  test, `supersedes_tests` in its sidecar and `--continue`. `gosplan status`
  prints the `unblock` line per blocked task.
- **Preflight refused "spec lint: base-test-asserts-stub"**: a protected
  test at the base pins the stub of a task in the run.
  `gosplan lint-spec --spec <op> --project <proj>` names the file, line and
  owning task; fix the test by hand or add `supersedes_tests` to the task
  that makes the behaviour real. `--skip-preflight` only hides it.

## Ship

Gosplan never touches `main`, `master` or the checked-out branch. Passed
work is on `gosplan/<run>/integration`, merged in (tier, id) order.

```
git -C <proj> log --stat <base>..gosplan/<run>/integration
git -C <proj> diff <base>..gosplan/<run>/integration
```

Review it as a human, run the project's tests on it, then merge it yourself.
A halted run's integration branch still holds every task that passed and
merged; it is shippable on its own if what is there is coherent.

## Clean up

Worktrees live under the state dir but are registered in the project repo.
Gosplan never removes them itself (one state dir reached 11 GB). After
shipping, or when disk runs low:

```
gosplan clean --project <proj>          # dry run: candidates with sizes and reasons
gosplan clean --project <proj> --yes    # worktrees of merged/passed tasks of ended runs; branches, state, reports stay
git -C <proj> for-each-ref --format='%(refname:short)' 'refs/heads/gosplan/<run>/' | xargs -r git -C <proj> branch -D
```

`clean` never touches a live run (its lock is held, or a lease names a
living worker). `--run <ID>` limits it to one run; `--older-than 7d` also
takes the not-passed tasks of runs that ended longer ago.

Keep `<state>/runs/<run>/` (events, verdicts, budget log) for calibration and
audit; it is small next to the worktrees.

## Cost and budget

- **Baseline first.** `gosplan stats --project <proj>` (or `--state-dir`,
  `--json`) prints every run's `metrics` and the total: first-attempt pass
  rate, false-claim rate (worker said done, verifier said fail), tokens on
  passing vs not-passing attempts, waste per passed task, interventions.
  Record it before changing models, prompts or budget settings, and compare
  after; the same block is in each `report.json` under `metrics`.
- `gosplan status` and `report.json` carry per-attempt tokens and the
  client-side `cost_usd_estimate` (list price, not plan usage).
- `gosplan budget --project <proj>` shows pools, headroom at the horizon,
  reservations and breakers. `gosplan budget calibrate` checks the
  estimates against past runs.
- The gate is **observe-only** until a `<state>/budget.toml` with
  `budget.mode = "enforce"` (and an explicit `budget.cold.unit_fraction`)
  exists. Move to enforce only after a week of observe runs pass
  `calibrate` (`docs/gosplan-budget.md`).
- Window figures come from undocumented `rate_limit_event` and `/usage`
  text. Treat them as indications.

## Gotchas

- **A usage limit parks the run; it does not fail it.** When the five-hour
  or weekly limit refuses a worker (`"api_error": "usage_limit_reached"` in
  the final `result` line, exit 1 within a second), gosplan refunds the
  attempt and holds every pending task until the reset plus 2 minutes. The
  task's transition reason reads `usage limit: waiting for reset at <time>`.
  The run waits however long that is: a weekly limit can park it for days,
  so set `--deadline` on overnight runs. Builds before this fix spent all
  attempts in seconds instead (every attempt `exit_code 1`, `num_turns 1`,
  ~1s); re-run those tasks after the reset.
- Workers run sandboxed by default (bubblewrap, a repository of their own,
  a keep-list environment, a pasta network with private ranges blocked, one
  inference credential; `docs/sandbox.md`). `--sandbox off` or
  `GOSPLAN_SANDBOX=off` runs them as your uid with your files (`gosplan run:
  unsandboxed: ...` on stderr): then do not run a spec you would not run
  `claude --permission-mode bypassPermissions` on. The worker can still use
  the credential it holds.
- One `gosplan run` per state dir. A second one fails "database is locked".
- **A blocked run no longer ends at once.** By default it waits 12h for an
  answer. A wrapper or script that expects a blocked run to exit right away
  (and then unblocks and continues it) must set `GOSPLAN_ANSWER_WAIT=0` (or
  pass `--answer-wait 0`), as the conformance suite does.
- `--usage-probe` runs `claude -p /usage` when windows are stale; it is free
  but needs a working `claude` login.
- A spec written for the old bash harness (DONE.md schema, TESTS.md,
  "read the handoff") passes `--dry-run` but its workers chase files that
  do not exist. Rewrite it with gosplan-spec.
