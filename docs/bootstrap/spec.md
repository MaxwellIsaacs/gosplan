# Spec: bash nightrunner calls `nr verify` behind a flag

Phase after M1 of the nightrunner Go rewrite. Source of truth for the Go side:
`~/specs/nightrunner-go/m1/01-verify-contract.md` (rev 4) and
`00-event-schema.md`. Everything the agents need from those is restated here.

## Goal

The bash orchestrator (`nightrunner/` in the pack-runner repo; `lib/`,
`bin/`, `templates/`) can verify a finished task with the Go verifier
`nr verify` instead of, or next to, its own bash verifier. A global flag picks
the engine. The bash verifier stays; it decides in `bash` and `shadow` mode.
In `nr` mode it never stands in for `nr`: a "could not verify" is retried a
bounded number of times and then blocks the task. Default behaviour (flag
unset) is exactly today's.

Done means: with `VERIFY_ENGINE=bash` nothing changes; with `shadow` both run,
bash decides, and disagreements are recorded; with `nr` the Go verdict decides,
and any "could not verify" is retried (bounded) and then BLOCKED, never
passed through the bash verifier. Each
mode is covered by tests that run without network, without Claude and without
a Go toolchain (a stub `nr`), plus one optional end-to-end test with the real
binary.

## Non-goals

- No change to how tasks are scheduled, launched, retried or merged.
- No Go code. The `nr` binary is an input (built from `nightrunner-go`).
- No verdict cache (`--cache` stays off; see Invariants).
- No change to bash gates 1–3 (`session_sanity`, `done_schema`,
  `tests_present`): they read harness sentinels in the worktree and keep
  running in every mode.

## Background: the `nr verify` contract (inline copy)

```
nr verify --project DIR --task ID --base SHA --head SHA
          [--scope GLOB ...] [--allow-new-protected]
          [--logs DIR] [--json]
          [--log FILE [--run ID] [--task-base SHA] [--attempt N]]
```

- `--base`, `--head`: full 40-char lowercase hex commit SHAs. Refs are rejected (exit 2).
- `--project`: the repo whose object store holds base and head. Worktrees share
  the main repo's objects, so pass the **project dir**, not the worktree.
- Config (`nightrunner.toml`) is read from the **base commit**, never the
  worktree. If `nightrunner.toml` is not committed at base, `nr` exits 2.
- Exit codes: `0` pass, `1` one or more gates failed, `2` could not verify
  (bad refs, missing config, git failure, signal). Anything else (124 from
  `timeout`, 127 not found) must be treated like 2.
- Gates, in order (all run): `object_integrity`, `committed_work`,
  `locked_paths`, `protected_paths`, `scope`, `commands_present`,
  `clean_checkout`, `cmd:test`, `cmd:lint`, `cmd:build`, `cmd:custom[0]`, ...
  Status is `pass`, `fail` or `skip`.
- Default locked files (any change fails): `nightrunner.toml`,
  `.gitattributes`, `.mcp.json`, `.claude/**`, `CLAUDE.md`.
- Default protected globs (modify/delete fails; adding fails unless
  `--allow-new-protected`): `**/*_test.go`, `tests/**`, `**/testdata/**`.
- Commands run in a fresh export of head with a minimal env and fresh `HOME`.
  There is no `.venv` activation (the bash verifier's `.venv` sourcing has no
  equivalent).
- `--json` prints one object on stdout:

```json
{
  "task": "2.a", "base": "<sha>", "head": "<sha>",
  "base_sha": "<sha>", "head_sha": "<sha>", "tree_sha": "<sha or empty>",
  "scope_unrestricted": true, "cache_hit": false,
  "gates": [ {"name": "object_integrity", "status": "pass", "detail": "", "duration_ms": 0}, ... ],
  "commands": [ {"name": "test", "argv": ["bash","-c","..."], "exit_code": 0, "duration_ms": 812} ],
  "result": "pass",
  "failed_gates": []
}
```

  `commands` may be `null` when no command ran. `result` is `pass` only if no
  gate failed; then `failed_gates` is empty.
- `--log FILE` appends JSONL events (`launch` if `--task-base`/`--attempt`
  given, one `gate` per gate, one `verdict`). Each append holds an exclusive
  `flock` on FILE and takes its seq from the file's last line, so other
  writers that use the same lock keep seq contiguous. We still wrap each
  whole `nr` run in our own `flock` so one run's events stay together.
- `--logs DIR` keeps each command's output as `DIR/<task>.<cmd>.log`.

## Design

### 1. Flag and config (`lib/config.sh`)

Global config keys (in `_NIGHTRUNNER_CONFIG`, read via `config_get`):

| key | default | env override |
|---|---|---|
| `VERIFY_ENGINE` | `bash` | `NIGHTRUNNER_VERIFY_ENGINE` |
| `NR_BIN` | `nr` | `NIGHTRUNNER_NR_BIN` |
| `NR_VERIFY_TIMEOUT_SECONDS` | `7200` | none |
| `NR_VERIFY_MAX_TRIES` | `2` | none |
| `NR_VERIFY_RETRY_DELAY_SECONDS` | `30` | none |

`VERIFY_ENGINE` is one of `bash`, `shadow`, `nr`. Any other value logs an
error and behaves as `bash`.

### 2. Orchestrator-owned base record (`lib/git_manager.sh`)

The existing `<wt>/.nightrunner-base` marker lives in the worktree, which the
worker can write. `nr` must get its base from somewhere the worker does not
control. Anything under `<project>/` is out: the worktrees live at
`<project>/.worktrees/<task>`, and the worker runs as the same user, so a
record next to them is in its reach.

New record, in the orchestrator's state dir, outside every project and
worktree:

```
$HOME/.nightrunner/bases/<project-slug>/<task_id>     # one line: 40-char SHA
```

`<project-slug>` is `<basename>-<h12>`: the basename of the project's
absolute physical path (`cd -P`) and the first 12 hex chars of the sha256 of
that path, so two projects with the same name never share records.
`nr_base_record_path PROJECT_DIR TASK_ID` prints this path; nothing else
builds it.

Alongside the record, the orchestrator saves an anchor ref in the project
repo, `refs/nightrunner/bases/<task_id>`, pointing at the same commit. It
keeps the base reachable (no `gc` can prune it) and gives the reader a
second, independent fact to check.

- Written only by the orchestrator, by `git_create_worktree` and
  `git_create_worktree_with_merge` right after the worktree is created and
  any merges are done, which is **before the worker is launched** (HEAD before
  the agent starts). A cold create always overwrites both.
- Not written by the warm-resume path (it keeps the record from the original
  cold create) and not deleted by `git_remove_worktree`.
- Read only by the orchestrator, by `nr_task_recorded_base PROJECT_DIR
  TASK_ID`: prints the SHA and returns 0 only if the record holds a full SHA
  that names a commit in the project repo **and** that SHA is an ancestor of
  (or equal to) the anchor ref saved before launch
  (`git merge-base --is-ancestor <sha> refs/nightrunner/bases/<task>`).
  Otherwise prints nothing and returns 1. It never reads the worktree or
  anything else under `<project>/`.

Threat model, stated plainly: the worker runs as the same OS user, so if the
harness does not confine it to its worktree it could still write
`$HOME/.nightrunner` and move the anchor ref. The two checks must then both
be forged to the same commit; a mismatch fails closed (no base → `nr` mode
blocks, see section 4). Full protection needs a separate user or sandbox
(D7), the same condition as `--cache`.

### 3. `lib/nr_verify.sh` (new)

Public functions (the API is fixed by task 1.a; 2.a implements it):

| function | contract |
|---|---|
| `nr_verify_engine` | prints the effective engine: `bash`, `shadow` or `nr` |
| `nr_verify_available` | 0 if `$(config_get NR_BIN)` resolves and `"$NR_BIN" version` exits 0 |
| `nr_verify_run_id PROJECT_DIR` | prints a run id `YYYYMMDD-HHMMSS-xxxx`, created once and stored in `<project>/.nightrunner/nr-run-id` |
| `nr_verify_sidecar_args SPEC_DIR TASK_ID` | prints extra `nr verify` args, one per line, from `SPEC_DIR/prompts/<task>.task.toml`: one `--scope` line plus one glob line per `scope` entry, and `--allow-new-protected` if `allow_new_protected = true`. No sidecar → prints nothing |
| `nr_verify_invoke PROJECT_DIR TASK_ID BASE HEAD ATTEMPT OUT_JSON [EXTRA_ARGS...]` | runs `nr verify` (flags below); writes stdout to `OUT_JSON`, stderr to `OUT_JSON.stderr`, the raw exit code to `OUT_JSON.exit`; returns 0, 1 or 2 (see mapping) |
| `nr_verify_gate_lines OUT_JSON` | prints one report line per gate: `[PASS] nr:<name> — <detail>` (`PASS`/`FAIL`/`SKIP`; detail = first line, at most 300 chars; no ` — ` part if detail is empty) |
| `nr_verify_failed_gates OUT_JSON` | prints `nr:<name>` for each failed gate, one per line |

`nr_verify_invoke` runs, under `flock -x` on `<project>/.nightrunner/events.jsonl.lock`
and `timeout --kill-after=30 $NR_VERIFY_TIMEOUT_SECONDS`:

```
"$NR_BIN" verify --project PROJECT_DIR --task TASK_ID --base BASE --head HEAD --json \
  --logs <project>/.nightrunner/nr-logs/<task>/<attempt> \
  --log <project>/.nightrunner/events.jsonl --run <run id> \
  --task-base BASE --attempt ATTEMPT [EXTRA_ARGS...]
```

Return mapping: nr exit 0 with valid JSON whose `result` is `pass` and
`failed_gates` is empty → 0. nr exit 1 with valid JSON whose `result` is
`fail` → 1. Everything else → 2 (including exit 0 or 1 with missing,
unparseable or inconsistent JSON, exit 2, 124, 127). Never pass `--cache`.

### 4. `verify_task` engine dispatch (`lib/verifier.sh`)

Gates 1–3 run first in every mode, unchanged. Then:

- **bash**: today's gate 3.5 (`committed_work`) and gate 4 (`verify.*`). Unchanged.
- **nr**: resolve `base` with `nr_task_recorded_base`, `head` with
  `git -C "$wt_path" rev-parse HEAD` (must be 40 hex), `attempt` =
  `state_get_task_retries + 1`, extra args from
  `nr_verify_sidecar_args "${_NR_SPEC_DIR:-}" TASK` (empty if
  `_NR_SPEC_DIR` unset). The bash `committed_work` and `verify.*` gates
  **never** run in `nr` mode; there is no bash fallback.
  - `nr_verify_invoke` returns 0 or 1 → add `nr_verify_gate_lines` to the
    gate results and every `nr_verify_failed_gates` entry to `failed_gates`.
  - `nr_verify_invoke` returns 2 (nr exit 2, 124 timeout, 127, bad JSON)
    → **bounded retry**: invoke again, up to `NR_VERIFY_MAX_TRIES`
    invocations in total, sleeping `NR_VERIFY_RETRY_DELAY_SECONDS` between
    them. This is the contract's "exit 2 = retry". Each invocation logs its
    own `launch` event with the same attempt number.
  - Still 2 after the last try, or a precondition that a retry cannot fix
    (`nr` unavailable, no trusted base record, invalid head, malformed task
    sidecar; these are not retried) → **BLOCKED**: add
    `[FAIL] nr_verify — BLOCKED: could not verify (<reason>) after <n> tries; no bash fallback in nr mode`
    to the gate results and `nr_verify` to `failed_gates`, and `log_error`
    the same text. `verify_task` returns 1 and writes
    `VERIFICATION_FAILED.md`, so the orchestrator's existing retry and
    escalation path holds the task for the operator. It is never a PASS.
- **shadow**: run bash gates 3.5 and 4 (they decide the result), then run
  `nr` once (no retry) with the same inputs as in `nr` mode, if possible. Append a
  `## Shadow: nr verify` section to `VERIFICATION.md` with the nr exit code,
  its result, and its gate lines. Append one TSV row to
  `<project>/.nightrunner/nr-shadow.tsv`:
  `ts<TAB>task<TAB>attempt<TAB>bash_result<TAB>nr_exit<TAB>nr_result<TAB>nr_failed_gates`
  (`nr_result` is `pass`, `fail` or `error`; gates comma-separated). The nr
  outcome never changes the verdict in shadow mode.

In `shadow` and `nr` mode, `VERIFICATION.md` gains a line
`## Engine: <nr|nr (blocked)|shadow>` under the `## Result:` line
(`bash` mode adds nothing). The rest of the report format, the sentinels
(`VERIFIED.md`, `VERIFICATION_FAILED.md`) and the `verify_task` return codes
are unchanged, so `_orchestrator_handle_verification` needs no change.

### 5. Docs and end-to-end test

- `docs/nr-verify.md` in the nightrunner repo: what each mode does, how to
  turn it on for one run (`NIGHTRUNNER_VERIFY_ENGINE=shadow nightrunner ...`),
  where the shadow TSV and events log are, the known interactions below, and
  how to roll back (unset the flag).
- One end-to-end test that runs the real `nr` binary against a temp project
  when `NR_E2E_BIN` points at it, and skips (exit 0 with a `SKIP` line)
  otherwise.

## Known interactions (to watch in shadow mode)

1. **Tracked `CLAUDE.md`.** The harness copies its template `CLAUDE.md` into
   each worktree. If the project tracks its own `CLAUDE.md` and the agent
   commits with `git add -A`, `nr` fails `locked_paths`. Bash never checked this.
2. **`nightrunner.toml` not committed.** The bash orchestrator reads the toml
   from the project dir; `nr` reads it from the base commit. An uncommitted
   toml makes `nr` exit 2 → in `nr` mode every task blocks after its retries
   (shadow mode records `error`). Commit the toml before switching to `nr`.
3. **New tests.** `tests_present` asks agents to add tests; `nr` fails
   `protected_paths` on any added `tests/**` or `*_test.go` file unless the
   task sidecar sets `allow_new_protected = true`.
4. **`.venv`.** The bash verifier sources `.venv/bin/activate`; `nr` does not.
   Python projects that rely on it fail `cmd:*` under `nr`.
5. **Warm resume.** The base record keeps the original cold-create base, so
   `nr` counts all of the task's commits, including those from before the
   resume. The worktree marker is rewritten on warm resume; bash counts only
   new commits.

6. **Harness `.gitignore` edit.** `git_prepare_worktree` appends the
   harness ignore block to the worktree's `.gitignore`. If the agent commits
   it, `nr` counts `.gitignore` as a changed path, which fails the `scope`
   gate whenever the task sidecar sets a scope that does not include it.

## Invariants

- The worker's worktree and `.git` are untrusted. Nothing `nr` is given
  (base, scope, flags, config) may come from a file the worker can write.
  Head is the one exception: it is the worker's output by definition. The
  base comes only from `$HOME/.nightrunner/bases/<project-slug>/<task>`,
  written by the orchestrator before launch, read only by the orchestrator,
  and accepted only if it is an ancestor of `refs/nightrunner/bases/<task>`.
- `VERIFY_ENGINE` unset or `bash` → byte-for-byte today's behaviour.
- An `nr` "could not verify" is never a PASS. In `nr` mode it is retried at
  most `NR_VERIFY_MAX_TRIES` times in total and then BLOCKED; it never falls
  back to the bash verifier, so a worker cannot downgrade `nr` mode to the
  bash verdict by making `nr` fail. The
  bash fallback exists only in `bash` and `shadow` mode, where bash decides
  anyway; in shadow mode a could-not-verify only records `error`.
- No `--cache`: `nr` commands run as the same OS user and could write the
  cache dir. Turning the cache on needs a separate user or sandbox (D7).
- Appends to `events.jsonl` are serialised with `flock`.
