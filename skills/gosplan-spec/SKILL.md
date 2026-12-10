---
name: gosplan-spec
description: Decompose a specification document into a gosplan spec directory (`spec.md`, `prompts/<id>.md`, `prompts/<id>.task.toml`, `prompts/sequence.txt`) plus a `nightrunner.toml.example` for the project root, ready for `gosplan run`. Handles greenfield projects and existing codebases. Use when a spec has to become a set of tasks gosplan can schedule, run and verify. (Running and watching the result is gosplan-drive's job.)
argument-hint: [path/to/spec.md]
---

# Gosplan spec: decompose a spec into verifiable tasks

You turn one specification document into a spec directory that `gosplan run`
imports. Each task is one `claude -p` worker in its own git worktree; the only
thing that decides whether its work counts is `gosplan verify`, run on the
task's commits in a clean export. Write every task so that an honest worker
can pass that verifier and a dishonest one cannot.

## Input

Read the spec file at: $ARGUMENTS

If no path is given, ask for one. Also ask for the project directory the
workers will change (the `--project` of `gosplan run`) if you do not know it.

## What gosplan does with your output

Know this before you write anything; every rule below follows from it.

- **The worker sees only its prompt.** The prompt is gosplan's fixed preamble
  (stay in scope, stage files by name, never edit existing tests, commit
  before finishing, `GOSPLAN_BLOCKED: <reason>` if the task cannot be done
  honestly) followed by `prompts/<id>.md`, verbatim. `spec.md` is **not**
  copied into the worktree, there is no `CLAUDE.md` template and no handoff
  files. If a fact matters to the task, it is in the prompt or in the code.
- **The worktree** holds the project at the run base with the verified heads
  of every dependency merged in. Nothing from tasks that are not
  dependencies, and nothing that failed.
- **Workers and verify commands run sandboxed** (`docs/sandbox.md`). The
  worker has a repository of its own and sees the system roots, its
  workspace, an empty home and what the operator passes with
  `--sandbox-ro/-rw`. The project's verify commands see only their export,
  a fresh `HOME`, the system roots and those paths, each command in a fresh
  export and home, with no network beyond `--sandbox-verify-net`. A spec whose
  gates need a toolchain under `~` (`~/.cargo`, `~/go`, a language server)
  must say which `--sandbox-ro` the operator passes. A toolchain from
  `~/.nix-profile` or `/nix/store` needs nothing.
- **A scoped worker cannot write outside its scope's directories** when the
  sandbox is on: the workspace is read-only except `.git` and, per scope
  glob, the directory it names (`src/x/**` gives `src/x/`). A write
  elsewhere fails with `Read-only file system`. So a scope must cover every
  path the prompt asks the worker to create, including new test files and
  generated files it commits.
- **The worker may report through `$GOSPLAN_RESULT_FILE`**:
  `{"schema":"gosplan.result/v1","status":"done"|"blocked"|"gave_up",
  "question":...,"reason":...}`. When present and valid it decides instead
  of the final message (`blocked` blocks with the question, `gave_up` takes
  a retry, `done` leaves it to verify). The `GOSPLAN_BLOCKED:` line still
  works. A blocked task holds the run open for its answer (12h by default),
  and the operator answers it in place with `gosplan unblock`.
- **Only commits count.** The head is resolved when the worker exits.
  Uncommitted work is lost.
- **Retries start fresh.** Attempt 2 starts from a clean reset of the task
  base, on `--retry-model` (opus by default), with a short summary of the
  previous failure in its prompt. It does not see attempt 1's code.
- **The verifier** runs these gates on `base..head`; the commands run in a
  clean export with no `.git` and a fresh `HOME`:
  1. `object_integrity`, `committed_work`: the head is a real commit that
     descends from the base and changes something.
  2. `locked_paths`: no change at all to `nightrunner.toml`,
     `.gitattributes`, `.mcp.json`, `.claude/**`, `CLAUDE.md`, plus
     `[verify.locked] paths`.
  3. `protected_paths`: no modify, delete or type change of
     `**/*_test.go`, `tests/**`, `**/testdata/**`, plus
     `[verify.protected] paths`. **Adding** a file there fails too, unless
     the sidecar sets `allow_new_protected = true`.
  4. `scope`: every changed path must match the sidecar's `scope` globs
     (no `scope` = unrestricted).
  5. `commands_present`, `clean_checkout`, then `cmd:test`, `cmd:lint`,
     `cmd:build`, `cmd:custom[i]` from `[verify]`, each under its timeout.

  `DONE.md`, test reports, a claim in the final message: none of it counts.
- **The config is read from the base commit**, never from the worker's tree.
  `nightrunner.toml` must be committed in the project before the run, and
  the base (`--base`, default `HEAD`) must contain it.
- **Scheduling is by dependency, not by tier.** A task runs when its deps
  have passed. A failed or blocked task abandons only its descendants;
  independent branches of the graph keep running. At the end, the passed
  heads are merged in (tier, id) order into `gosplan/<run>/integration`; a
  conflict there blocks the task and halts the run.

## Process

### 1. Name the operation and pick the output path

Pick a real Allied military operation name, `OPERATION_<NAME>` (uppercase,
underscores), loosely matching the project if you can.

Write to `~/specs/OPERATION_<NAME>/` unless the user names another place.
`mkdir -p ~/specs`, list it, and pick another name if that one is taken.
Never overwrite an existing operation.

### 2. Read the spec

Find the functional areas, the dependencies between them, what can be built
in parallel, and where the natural phase boundaries are.

### 3. Greenfield or existing codebase

Inspect the project directory, or ask. It changes how you decompose:

**Greenfield.** Phase 1 creates the repo layout, the shared types and every
file later tasks plug into, and it locks the test, lint and build commands.
The project still needs a first commit holding `nightrunner.toml` before the
run (the verifier reads it from the base), so tell the operator to commit
the toml and use that commit as the base.

**Existing codebase.** Do a repo-exploration pass first:

1. Read the real tree. Note the actual files and public symbols each task
   depends on or changes, and ground every file list, scope glob and
   acceptance criterion in paths that exist. No invented module names.
2. Read the real verification commands from the project (`go.mod` →
   `go test ./...`, `package.json` scripts, `pyproject.toml`, the Makefile,
   a flake's checks). Do not invent them.
3. The aggregator files (the router, the central app struct, the one big
   UI file) already exist and were not designed for parallel extension.
   §4.7 is sharper here: you usually cannot shape the aggregator up front,
   so serialize or split into leaf files.
4. Inline in each prompt the existing signatures it must call or keep.
   Workers have no repo map, so tell them where to look.

### 4. Design the graph

Tasks are `N.letter` (`1.a`, `2.b`): N is the tier, the letter is the
position in it. `prompts/sequence.txt` holds the tiers:

```
# comments and blank lines are allowed
1.a -> (2.a || 2.b || 2.c) -> (3.a || 3.b) -> 4.a
```

`->` separates tiers, `||` lists tasks in one tier, parentheses group them.

Edges come from the sidecar, not from the tiers. Give **every** task a
`deps` key listing exactly what it needs:

- With `deps`, a task depends on those tasks and nothing else. `deps = []`
  means ready at once.
- Without `deps`, it falls back to depending on every task of the previous
  tier. That re-creates the tier barrier you are trying to avoid; use it
  only on purpose.
- A dep must exist and sit in a lower tier, so the tiers are a topological
  order and cycles are impossible.

Guidelines:

- Phase 1 is foundation: layout, shared types, core abstractions, the
  aggregator files, the verification commands.
- Middle phases are feature work; fan out where file sets are disjoint.
- The last phase is integration and end-to-end tests.
- Draw real edges. If 3.b needs only 2.a, say `deps = ["2.a"]`; then a
  failure in 2.c does not abandon 3.b.
- Every task must be completable without seeing work from tasks it does not
  depend on.

### 4.5. Audit the graph before writing prompts

1. **Parallelism asymmetry.** A tier fanning out to 3+ tasks next to
   single-task tiers: are the single tasks really sequential? Split them, or
   write down why not in the README Notes.
2. **Hidden ambiguities.** External data shapes, library choices, interface
   decisions the spec leaves open. Resolve them in the prompts or list them
   in README Notes for the operator before the run. Never push "check the
   live API" onto an implementation worker.
3. **Cross-cutting invariants.** Properties that span tasks (schema
   authority, data lifecycle, idempotency). They go in the README's System
   invariants and are restated in every prompt they constrain.
4. **Soft dependencies.** A task that uses another's output without being
   blocked by it. Make it a real dep, a fallback, or a later tier. Never
   implicit.
5. **Open foundation choices.** Close every "X or Y" in Phase 1, including
   the shape of each file later tasks plug into (subcommand registry, router
   includes, handler tables). Open choices become merge conflicts.
6. **Verification commands.** Decide `test`, `lint`, `build` now. They run
   in a clean export with no `.git` and a fresh `HOME`: no caches, no git
   commands, nothing from `~`. Budget minutes for cold caches (a Go or Nix
   cold start can take one to two minutes). If Phase 1 picks the framework,
   the command can be guarded (`if [ -e go.mod ]; then ...; fi`) so 1.a can
   pass before it exists, but `nightrunner.toml` itself is locked: no task
   can edit it, so the final command must be in it from the start.
7. **File-write isolation.** For every pair of tasks that do not depend on
   each other (not just tasks in one tier: with real `deps`, 2.b and 3.a can
   be concurrent), list the files each writes. Any path in two lists
   conflicts at integration and halts the run. Fix it by one of:

   a. **Foundation owns the shared file.** Phase 1 writes it in full,
      including stubs for each later contribution; later tasks fill in
      per-task files only.
   b. **Per-task files.** Phase 1 writes an aggregator that imports one file
      per task; each task owns its file and never touches the aggregator.
      Preferred whenever each task adds a registered behavior.
   c. **Serialize.** Add a dep between them. Fine for two tasks when (a) and
      (b) are awkward.

   Then **encode the result as `scope`**. The verifier enforces scope; a
   sentence in the prompt does not. Every task that can run concurrently
   with another gets a `scope` covering exactly its files.

   Overlap is checked mechanically. `gosplan run --dry-run` prints a
   `lint:` line for a literal scope entry shared by concurrent tasks, and
   for one matched by a concurrent task's glob (`tests/**` of 1.b matches
   `tests/guard.txt` of 1.a). With `--project`, preflight goes further and
   **refuses** the run (`scope conflict: ...`, exit 2) when two tasks with
   no dependency path both have scopes covering a file of the base tree
   that both may change, or both list the same new file that both may add:
   their merges would conflict. A protected file neither task supersedes,
   or a locked one, conflicts with nothing. Tasks with
   no `scope` are not considered. Fix with a dep or by splitting the
   scopes; `--skip-preflight` overrides, and is almost never right. So a
   broad glob such as `tests/**` on two concurrent tasks is refused as
   soon as `tests/` has a file.
8. **Tests and the protected gate.** Every task that adds tests needs
   `allow_new_protected = true`, or its new `*_test.go` / `tests/**` /
   `testdata/**` files fail the protected gate. By default no task can
   modify an existing test file, including one an earlier task in the same
   run added. Two consequences:
   - **Never pin a stub** (rule 9). Besides the lint, a task that ADDS a
     test asserting provisional behaviour ("not built yet", a `501`, a
     `[data-stub]` attribute, `todo!()`) fails `protected_paths` at its
     verify, unless a later task's `supersedes_tests` (protected tests) or
     scope (other test files) covers the file.
   - **When a later task must change an earlier test, say so in its
     sidecar:** `supersedes_tests = ["tests/test_how.py"]` lets that task,
     and only that task, modify the listed protected files. The verifier
     records every superseded file with its diff stat in the verdict and
     the report. It never allows a delete, never a new file without
     `allow_new_protected`, and never a locked file (`nightrunner.toml`,
     `.claude/**`, `CLAUDE.md`, the project's `[verify.locked]`). A
     pre-existing test that must change and that no task should own is
     still a human commit before the run (or `--continue --base <fix>`
     after one), not a task.
   - **Never pin an exact set a later task grows.** A protected test that
     asserts a collection equals an exact list (`assert_eq!(run(),
     vec![502, 503])` over `migrations/502_*.sql`, `503_*.sql`) blocks the
     task that adds `migrations/601_*.sql`: it cannot pass without editing
     the test. Assert membership or a lower bound instead (`contains`,
     `len() >= 2`). This now has a lint: `exact-set-pin`, printed as an
     advisory `lint:` line by `gosplan lint-spec --project` and by the
     preflight of `gosplan run` (and `--dry-run --project`). It fires only
     when the pinned elements are tokens of a file family in one directory
     and a task names a new member of it by path (in its scope or backticked
     in its prompt). It does not catch an exact pin of an in-code enum, or
     a prompt that says "add migration 601" without a path: audit those by
     hand.
9. **Tests must stay true after later tasks land.** Every test a task adds
   becomes protected for every later task, so a test may assert only what no
   later or concurrent task will change. Three rules:

   a. **Foundation tests never assert stub behaviour.** Test that a stub is
      *registered* (the name dispatches to its handler, the signature
      compiles, the wire type round-trips), never what the stub *prints or
      returns*. A test that checks a "not built yet" message, exit code or
      zero value blocks the task that replaces the stub, because that task
      cannot edit the test. (One run's `TestFndDispatch`
      pinned 13 stubs' stderr and blocked 7 wave-2 tasks at once.)
   b. **Concurrent tasks never assert each other's output.** If two tasks
      have no dependency path between them, neither one's tests may depend
      on a value, message or file the other decides. Either add a dep, or
      have the test read the value through the symbol that owns it (assert
      `obsGuardBlocking()`, not the literal `"not verified"`).
   c. **Audit for it.** For each test a prompt asks for, ask: "which later
      task replaces what this test checks?" If any does, rewrite the
      criterion until the answer is none.
   d. **A stub that names its owner invites a locked test.** If a
      foundation's placeholder output reports the task that replaces it
      (`not_implemented("3.a")`: 501 with `detail` = owner id, `"not built
      yet (3.a)"`), the worker will test it unless told not to. Say so in the
      same prompt: "Do not write tests that assert a stub's response (its
      501, its detail); assert only that the route is registered (it is in
      the OpenAPI document, the handler exists)." A stub may be exercised
      only by a test the owning task is allowed to replace: one it writes
      itself, in its own scope. (In one run 1.a wrote
      `tests/foundation_api.rs::stubs_return_501_with_owner`, pinning
      `GET /api/v1/market/overview` to 501 `"3.a"`; 3.a, told to implement
      the route, blocked six times across two runs.)
   e. **Lint it.** `gosplan lint-spec --spec <op_dir>` finds tests that pin
      a later task's stub (mechanically: placeholder words plus the owner's
      id or scope path, on a test line or in a stub-names-its-owner
      contract), and with `--project <dir>` the existing protected tests
      that pin a stub of a task in the spec. `gosplan run` runs the same
      lint in its preflight and refuses to start on a finding. Fix every
      finding; if one is reviewed and harmless (the owner really does own
      the test), put `<!-- gosplan-lint: allow stub-owner <owner-id> -->` in
      the writer's prompt. When the spec is being revised to continue an
      ended run, lint with `--on-run <run-id>` (plus `--project`): tasks
      that passed in that run are skipped, as `gosplan run --continue`
      skips them. Do not add allow comments to a passed task's prompt.

10. **Scope covers everything the task must touch.** Include the task's own
    new tests, snapshots (`__snapshots__/**`) and fixtures. A shared config a
    task needs (`tsconfig*.json`, a manifest, an include list) is written in
    full by the foundation, already covering later paths; do not make a later
    task depend on another lane editing it. Workers that write `DONE.md` /
    `TESTS.md` fail scope: old-harness prompts, rewrite them.

#### Worked example: dispatcher-style CLI

A CLI with subcommands `scrape`, `normalize`, `serve`, one per parallel task
in tier 2.

**Bad.** 1.a writes `cli.py` with stubbed subparsers; 2.a, 2.b, 2.c each edit
`cli.py`. Integration merges three edits to the same lines; the run halts
`integration_conflict`.

**Good (b).** 1.a writes `cli.py` as a thin dispatcher that calls
`register(sub)` and `run(args)` from `commands/scrape.py`, `normalize.py`,
`serve.py`, each a stub that exits 2. Then:

```toml
# prompts/2.a.task.toml
deps = ["1.a"]
scope = ["src/pkg/commands/scrape.py", "tests/test_scrape.py"]
allow_new_protected = true
```

and likewise for 2.b and 2.c. A worker that edits `cli.py` fails `scope`
and is retried, instead of poisoning integration.

### 4.6. Write clauses a literal worker cannot satisfy wrongly

Workers build exactly what a clause says and stop. In OPERATION_TOUCHSTONE
every mistake the post-run review found traced back to a clause that was
true but incomplete. So, for each acceptance clause and its red test:

1. **State the failure cases, not only the success.** What must *not* be
   refused, cached, counted or blocked. ("A file neither task may change
   conflicts with nothing" was missing, and preflight refused legitimate
   launches.)
2. **Pin the reason, not just the outcome.** A test that only checks "it
   failed" passes when it fails for the wrong reason. Quote the expected
   error, halt reason or gate name.
3. **Give the seams an owner.** For every pair of tasks that share state
   (a cache and the gates that write it; a continuation and the metrics
   that count it), one red test exercises both together, owned by the
   integration task. Per-task tests never see these interactions.
4. **Chains and repeats.** Anything that carries across runs, retries or
   reruns gets a test with at least three steps.
5. **Docs follow the code.** The docs task checks each flag and message it
   documents against the code it documents.
6. **Budget the review.** The README's "After the run" includes two
   independent readers on the integration diff, findings verified against
   the code and fixed with tests, before anyone merges.

### 5. Write the prompts

One file per task, `prompts/N.L.md`. Each prompt:

- Starts with the full graph as a comment with this task marked, so the
  worker knows where it sits.
- Says what the worktree holds: "Your worktree is the project at the run
  base plus the merged work of <deps>. Read the code for signatures; there
  are no handoff files and no copy of the spec."
- Inlines everything load-bearing: the relevant part of the spec, the types
  and signatures from earlier tasks, the invariants that constrain it. Do
  not say "see the spec" or "see 1.a".
- States what to produce: files, functions, behavior.
- States its file ownership in words that match its `scope`: "You may
  change only <paths>. Do not edit <aggregator>."
- Gives acceptance criteria the verifier checks, each a test or command:
  "`go test ./internal/scrape/...` passes and `TestScrapeEmptyPage` covers
  the empty-page case", not "the code is clean".
- Makes every choice in foundation prompts. No "use X or Y".
- Does not repeat the preamble's rules (commit, stage by name, don't touch
  tests, `GOSPLAN_BLOCKED`). Gosplan prepends them.

End each prompt with:

```markdown
## When you're done

1. Run `<test>`, `<lint>`, `<build>` from the repo root and fix what fails.
   The verifier runs the same commands in a clean checkout of your commits.
2. Commit every file you changed, staged by name.
3. If you could not do the task honestly, first commit the work you have
   (it is reused when the task is unblocked or continued; uncommitted work
   is lost), then end with `GOSPLAN_BLOCKED: <reason>` instead of claiming
   it is done.
```

Keep step 3 exactly as written: a blocked task that did not commit cannot be
salvaged, and the continuation must redo it from scratch.

Size prompts by scope: one module or one coherent set of acceptance
criteria. Most land at 50–300 lines of markdown; much past that, split.

### 6. Write the sidecars

One `prompts/N.L.task.toml` per task. Keys (unknown keys are a warning):

| key | meaning |
|---|---|
| `deps = ["1.a"]` | the task's dependencies; `[]` = none. Write it on every task |
| `scope = ["src/x/**"]` | globs the task may change; omitted = unrestricted |
| `allow_new_protected = true` | the task may **add** test/testdata files |
| `supersedes_tests = ["tests/x.py"]` | protected test files (globs) this task may **modify** (rule 8); never a delete, never a locked file |
| `class = "normal"` | budget class for admission (default `normal`) |
| `prefer = ["sonnet"]` | budget routing: models in preference order |
| `max_turns = 300` | overrides the run's `--max-turns` for this task |
| `effort = "high"` | `claude --effort` for every attempt of this task: `low`, `medium`, `high`, `xhigh` or `max` (needs a `claude` that lists `--effort`; preflight checks) |
| `answer_wait = "2h"` | how long the run waits for an answer when this task blocks (a duration, `"0s"` = do not wait); wins over `--answer-wait-kind` and `--answer-wait` |

Leave `scope` off only for an integration task that may need to touch
anything, and say so in a comment.

### 7. Write `prompts/sequence.txt`

The graph from §4, one line, optionally with `#` comments above it.

### 8. Copy the spec

Copy the source spec to `<op_dir>/spec.md`, a real copy, not a symlink. It is
for the operator and for you. Workers never see it.

### 9. Write `nightrunner.toml.example`

```toml
# Copy to <project>/nightrunner.toml and COMMIT it before the run:
# gosplan verify reads it from the base commit, never from a worker's tree,
# and no task may change it (it is a locked path).
#
# Every command runs in a clean export of the task's commits: no .git,
# a fresh HOME, cold caches.

[verify]
test = "<e.g. go test -count=1 ./...>"
lint = "<e.g. sh -c '! gofmt -l . | grep .' && go vet ./...>"
build = "<e.g. CGO_ENABLED=0 go build ./...>"
# custom = ["<extra gate>", ...]

# Preflight runs each command once at the base commit (base gates) and
# refuses to start if one fails there or takes longer than its timeout
# below. Measure the suite on a clean checkout and set each timeout to at
# least 1.5x that; do not guess.
[verify.timeouts]
test_seconds = 900
lint_seconds = 300
build_seconds = 300
# custom_seconds = 60

# [verify.locked]      # added to the default locks; no task may change these
# paths = ["internal/core/**"]

# [verify.protected]   # added to the default protected test/testdata globs
# paths = ["fixtures/**"]
```

Use the commands from §4.5.6. If one cannot be known yet, guard it so it
is a no-op until Phase 1 creates what it needs, and say so in README Notes.

### 10. Write the README

Operator-facing; gosplan does not read it:

1. Operation name as the title.
2. Source spec path.
3. Overview, two or three sentences.
4. Graph, plus a table of each task's `deps` and `scope`.
5. Phase breakdown: one line per task.
6. How to run:
   ```
   cp nightrunner.toml.example <project>/nightrunner.toml   # then commit it
   gosplan run --spec <op_dir> --project <project> --dry-run
   gosplan run --spec <op_dir> --project <project> [--base <ref>]
   ```
7. Notes: assumptions, open questions from §4.5, anything the operator must
   do or decide first.
8. System invariants: the cross-task rules from §4.5.3.

## Output

```
~/specs/OPERATION_<NAME>/
├── README.md
├── spec.md
├── nightrunner.toml.example
└── prompts/
    ├── sequence.txt
    ├── 1.a.md
    ├── 1.a.task.toml
    ├── 2.a.md
    ├── 2.a.task.toml
    └── ...
```

## Before you hand it over

- Run `gosplan run --spec <op_dir> --project <project> --dry-run` if gosplan
  is installed. It validates the spec and prints each task's deps and the
  waves in which tasks become ready. Fix any warning about unknown keys.
- Run `gosplan lint-spec --spec <op_dir> --project <project>` (exit 0 is
  clean; exit 1 prints one line per test that pins a later task's stub,
  naming both tasks: fix each, rule 9; and one `scope conflict:` line per
  pair of concurrent tasks whose scopes cover the same base file: rule 7).
  Read its advisory `lint: exact-set-pin` lines too (rule 8): they do not
  change the exit status but each is a likely block.
- Check the base gates: on an existing codebase every `[verify]` command
  must pass at the base commit, inside its timeout, in a clean export (the
  `--dry-run --project` above runs them and prints `FAIL:` with the fix:
  pre-existing lint errors or a too-short `test_seconds` are fixed in the
  base or the config, never left to the first task). On a greenfield
  project, where the base cannot pass until the first task lands, say in
  the README that the run must be launched with `--skip-base-gates`.
- Check free disk for the run: preflight needs `--max-parallel` x the
  largest build cache seen in a task worktree; for Rust/Node projects put
  `[clean] sweep_caches_on_pass = true` in `nightrunner.toml.example`.
- Check that every task that adds tests has `allow_new_protected = true`.
- `gosplan run --spec <dir> --dry-run` prints no `lint:` line (scope gaps,
  shared scope, old-harness prompts); fix every one or say in the hand-off
  why it is a false positive.
- Check that every pair of concurrent tasks has disjoint `scope`.
- Check that no prompt says "see the spec", "see 1.a's handoff" or
  "write DONE.md".
