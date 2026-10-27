# OPERATION_TORCH

**Source spec:** `docs/bootstrap/spec.md` (this directory; written for this
operation from `~/specs/nightrunner-go/m1/01-verify-contract.md` rev 4 and
`00-landscape-and-decisions.md`).

## Overview

The bash nightrunner orchestrator learns to verify finished tasks with the Go
verifier `nr verify`, behind a global flag (`VERIFY_ENGINE=bash|shadow|nr`,
default `bash`). The bash verifier stays and decides in `bash` and `shadow`
mode. Shadow mode runs both and records disagreements, so `nr` can be
trialled on real runs before it decides anything. In `nr` mode there is **no
bash fallback**: when `nr` cannot give a verdict (exit 2, timeout, bad JSON)
the orchestrator retries it a bounded number of times
(`NR_VERIFY_MAX_TRIES`, default 2) and then marks the task BLOCKED.

## Execution Graph

```
1.a -> (2.a || 2.b) -> 3.a -> 4.a
```

(also in `prompts/sequence.txt`)

## Phase Breakdown

1. **Foundation**
   - `1.a`: config keys and env overrides, `lib/nr_verify.sh` API skeleton,
     source line in `bin/nightrunner`, test harness `tests/nr_verify/`
     (`run.sh`, `lib.sh` with `mk_project` and a stub `nr`).
2. **Parts** (parallel, disjoint files)
   - `2.a`: implement `lib/nr_verify.sh` (invoke `nr` under `flock` and
     `timeout`, exit-code mapping, JSON to report lines, task sidecar).
   - `2.b`: orchestrator-owned base record
     `$HOME/.nightrunner/bases/<project-slug>/<task>` (outside every project
     and worktree) plus anchor ref `refs/nightrunner/bases/<task>`, in
     `lib/git_manager.sh`.
3. **Wiring**
   - `3.a`: engine dispatch in `verify_task` (`lib/verifier.sh`): bash
     unchanged, `nr` with bounded retry then BLOCKED (no bash fallback),
     `shadow` with TSV.
4. **Proof and docs**
   - `4.a`: optional end-to-end test with the real binary (`NR_E2E_BIN`),
     `docs/nr-verify.md`.

## How to Run

Max decides when. This operation is **not** launched by the job that wrote it.

1. The project is the bash nightrunner source tree (`<pack-runner>/nightrunner`,
   holding `bin/`, `lib/`, `templates/`).
2. Copy the operation where the harness looks for it, and the toml to the project root:
   ```
   cp -r docs/bootstrap ~/specs/OPERATION_TORCH
   cp ~/specs/OPERATION_TORCH/nightrunner.toml.example <pack-runner>/nightrunner/nightrunner.toml
   ```
3. Run with today's bash verifier (do **not** set `NIGHTRUNNER_VERIFY_ENGINE`;
   the feature does not exist yet):
   ```
   bin/nightrunner ~/specs/OPERATION_TORCH <pack-runner>/nightrunner
   ```

## Residual risk: this operation verifies itself

The operation runs under today's bash verifier, and its only test command
is `tests/nr_verify/run.sh`, which task 1.a writes. Bash enforces no locked
or protected paths. "Later tasks never edit `run.sh`/`lib.sh`" is prose in
the prompts, not a gate, and the task sidecars stay inert until shadow mode.
So a worker in 2.a, 3.a or 4.a could weaken the blocking logic and its own
tests and still go green. The design is kept (there is no stronger verifier
to run it under yet), and this risk is closed by a person instead.

**Required before merge to master.** Max reads the full diffs (not just the
stat) of these paths over the whole operation, from the operation's base to
the head that would be merged:

```
git diff <operation-base>..<head> -- lib/verifier.sh lib/nr_verify.sh tests/nr_verify/
```

What to look for: `nr` mode never calls the bash gates (no fallback) and
never returns 0 without nr exit 0 plus pass JSON; retries are bounded; base
comes only from `nr_task_recorded_base`; no `--cache`; tests in
`tests/nr_verify/` assert those things rather than skip or stub them out.

The RESULT of the run (the report that hands this operation back for merge,
and 4.a's `DONE.md`) must list those three paths under a **Manual review
required** heading, with `git diff --stat` for each. A RESULT without that
list is not ready to merge.

## Notes

- **Location.** The spec-ops-nightrunner skill writes operations to
  `~/specs/OPERATION_<NAME>/`. The job brief asked for `docs/bootstrap/` in the
  nightrunner-go repo, so it lives here; step 2 above copies it into place.
  `~/specs/OPERATION_TORCH` did not exist when this was written.
- **Source tree not inspected directly.** `~/devdev/pack-runner` is not on
  the homelab. The prompts are grounded in the deployed copy
  (`/nix/store/p1bgz6v0646qcph59ziawvrzkw46dn4l-nightrunner-0.1.0/share/nightrunner`):
  function names, file names and call sites were read there. If the source
  repo has moved on since that build, check `verify_task`,
  `git_create_worktree*`, `git_prepare_worktree`, `load_config` before launch.
- **Existing test suite unknown.** The deployed copy has no `tests/`. The
  verify commands use only the new `tests/nr_verify/` suite plus `bash -n`.
  If the repo's existing suite is green, add it as `custom` in the toml.
- **Graph shape.** Hub files (`lib/verifier.sh`, `lib/git_manager.sh`,
  `lib/config.sh`) are single-owner per tier. Only tier 2 fans out; 3.a
  needs both tier-2 parts, and 4.a needs 3.a. Honest sequential tiers.
- **File isolation, tier 2.** 2.a: `lib/nr_verify.sh`,
  `tests/nr_verify/test_nr_verify_lib.sh`. 2.b: `lib/git_manager.sh`,
  `tests/nr_verify/test_base_record.sh`. `run.sh` discovers tests by glob,
  so nobody edits an aggregator.
- **Sidecars.** `prompts/<task>.task.toml` (scope, `allow_new_protected`)
  are inert under today's harness (it reads only `prompts/*.md`). They exist
  so a later shadow run of this operation has real scopes to check.
- **Retry, not fallback.** The M1 contract says the orchestrator maps `nr`
  exit 2 to *retry*. In `nr` mode this phase retries `nr` up to
  `NR_VERIFY_MAX_TRIES` times inside `verify_task`, then fails the
  verification with `[FAIL] nr_verify — BLOCKED`; the existing harness
  retry/escalation then holds the task for the operator. An earlier draft
  fell back to the bash verifier on exit 2. That let a worker downgrade `nr`
  mode to bash at will (break HEAD, or kill `nr` from a test command, both as
  the same user), so `nr` mode was never stronger than bash. The fallback
  now exists only in `bash` and `shadow` mode, where bash decides anyway.
  Cost: each BLOCKED verification uses one harness attempt, because
  `lib/orchestrator.sh` is not changed in this phase.
- **Known interactions** (spec.md): tracked `CLAUDE.md` overwritten by the
  harness template (fails `locked_paths`); uncommitted `nightrunner.toml`
  (exit 2, every task blocks in `nr` mode); new tests vs protected paths; `.venv`;
  warm resume base; harness `.gitignore` edit vs scope. Shadow mode will show
  how often each one hits.

## System invariants

- The worker's worktree and `.git` are untrusted. Nothing given to `nr`
  (base, scope, flags, config) comes from a file the worker can write. The
  base comes only from `$HOME/.nightrunner/bases/<project-slug>/<task>`, an
  orchestrator state dir outside every project tree. The orchestrator writes
  it before launching the worker and is its only reader. A recorded base is
  accepted only if it is an ancestor of `refs/nightrunner/bases/<task>`, the
  ref the orchestrator saved at the same moment. If the worker is not
  confined to its worktree (same OS user), it could forge both; that residual
  risk ends only with a separate user or sandbox (D7).
- `VERIFY_ENGINE` unset or `bash` → byte-for-byte today's behaviour,
  including `VERIFICATION.md`.
- An `nr` "could not verify" (exit 2, timeout, missing binary, bad JSON,
  missing base record) is never a PASS and never a bash verdict in `nr` mode:
  bounded retry, then BLOCKED. Shadow mode
  records `error`.
- `nr` never gets `--cache` (same OS user could write the cache; needs D7).
- Appends to `<project>/.nightrunner/events.jsonl` are serialised with `flock`.
- `lib/nr_verify.sh`'s API is fixed by 1.a; `tests/nr_verify/run.sh` and
  `lib.sh` are owned by 1.a and not edited later.
