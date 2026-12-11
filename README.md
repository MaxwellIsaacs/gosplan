<p align="center">
  <img src="assets/gosplan-building.jpg" alt="The Gosplan building on Okhotny Ryad, Moscow, 1930s postcard" width="600">
</p>

<h1><img src="assets/icon.png" alt="" width="40" align="top"> Gosplan</h1>

[![CI](https://github.com/MaxwellIsaacs/gosplan/actions/workflows/ci.yml/badge.svg)](https://github.com/MaxwellIsaacs/gosplan/actions/workflows/ci.yml)

Central planning for coding agents, written in Go.

Gosplan takes a spec that has been broken into tasks, runs one `claude`
worker per task, and accepts a task only when its own verifier passes it.
It schedules the work against the one resource that is actually scarce: the
plan's usage window.

The original Gosplan failed because the factories padded their figures and
nobody could check. This one checks.

> Formerly nightrunner (`nr`). State directories and attestations written
> by `nr` are not read by `gosplan`. The project config file is still
> `nightrunner.toml`, shared with the bash harness until that retires.

## What it does

- **Plans.** Reads a spec directory (`spec.md`, `prompts/`,
  `prompts/sequence.txt`) and schedules tasks by declared dependency, not
  by tier barrier.
- **Supervises.** One worker per task in its own git worktree, with a lease
  and heartbeat. State lives in SQLite plus an append-only `events.jsonl`
  that can be replayed.
- **Inspects.** Every task is verified in a clean export of its commits:
  file scope, protected and locked paths, then the project's own test, lint
  and build commands. The worker's word counts for nothing.
- **Rations.** Observes the five-hour and weekly usage windows, reserves
  headroom before launching a task, and parks the run until the window
  resets. Observe-only by default.
- **Never merges to your main branch.** Passed tasks land on an integration
  branch. A human merges.

## Try it

```
git clone https://github.com/MaxwellIsaacs/gosplan && cd gosplan
bash scripts/demo-tamper.sh
```

Needs Go, git, `bwrap` and `sqlite3`; no model, a few seconds (advertised:
under a minute). The scenarios use no network; the first build in a fresh
clone fetches Go modules. A fake `claude` plays three cheating workers:

1. `--sandbox off`, the worker commits failing work and sets its own task
   `passed` in `gosplan.db`: the run halts `state_tampered`.
2. Sandbox on, the same worker: sqlite3 runs (a control query succeeds) but
   cannot open the DB, because the state dir is not in its view; the
   clean-export verify fails the work.
3. Sandbox on, the worker edits a protected test: the verdict fails
   `protected_paths`.

The sandbox keeps workers off the state; the verifier judges what they
commit; `state_tampered` catches what writes the state from outside a sandbox.

## Status

| Part | State |
|---|---|
| Verifier (`gosplan verify`, `gosplan replay`, attestations) | On `main` |
| Orchestrator (`gosplan run`, `gosplan status`) | On `main` |
| Budget governor (`gosplan budget`, `--budget`) | On `main`; observe-only by default |
| Nix flake and module | On `main`; see [docs/nix.md](docs/nix.md) |
| Worker sandbox | On `main`, on by default (bubblewrap); see [docs/sandbox.md](docs/sandbox.md). `--sandbox off` runs are described in [docs/trust-until-d7.md](docs/trust-until-d7.md) |

An 18-task spec against an existing Go and PWA codebase (2026-11-12) ran
clean: all 18 tasks passed and integrated in 3h07m, 15 of them on the first
attempt. The bash harness this replaces has run specs like it for about a
year.

## Commands

| command | what it does |
|---|---|
| `gosplan run` | preflight the environment, schedule a spec's tasks by dependency, supervise the workers, verify each task; `--continue` finishes a halted run (`--base` adopts an operator fix on top of it) |
| `gosplan lint-spec` | find tests that pin a later task's stub (run by `gosplan run`'s preflight too); with `--project`, also scope conflicts over the base tree (a finding, exit 1) and advisory `lint: exact-set-pin` lines (protected tests pinning an exact set a task grows) |
| `gosplan status` | read-only view of a run: tasks, attempts, verdicts, observed windows |
| `gosplan stats` | baseline metrics of every run of a state dir and their total (first-attempt pass rate, false-claim rate, tokens spent on passing and failing attempts); `--json` |
| `gosplan unblock` | answer a blocked task. A live run (still waiting, see Night shift) takes the answer in place: the task goes back to `pending` and its next attempt carries the answer, no `--continue`. On a halted run the next `--continue` puts it in the prompt. Refuses an answer that names files the task's gates would reject (`--force` records it anyway) |
| `gosplan clean` | dry-run (or `--yes`) reclaim of disk: worktrees of merged/passed tasks and ended runs, build caches, leftover exports; never a live run, a branch or the run records |
| `gosplan verify` | verify a task's `base..head` in a clean export. Exit 0 pass, 1 fail, 2 could not verify |
| `gosplan replay` | fold an `events.jsonl` into task statuses; `--check` compares them with a `state.json` |
| `gosplan budget show`, `explain`, `calibrate` | inspect budget decisions and fit estimates from past runs |
| `gosplan keygen`, `gosplan attest`, `gosplan verify-attestation` | ed25519 DSSE envelopes (SLSA VSA) over verdicts and their offline check; `verify-attestation` requires `PASSED` (`--allow-failed` to inspect) and gosplan's verifier id (`--verifier`), checks `--tree`, `--resource-uri` and repeatable `--level`, exits 1 on any unmet expectation |
| `gosplan version` | print the version |

Operator guides: [docs/gosplan-run.md](docs/gosplan-run.md),
[docs/night-shift.md](docs/night-shift.md),
[docs/gosplan-budget.md](docs/gosplan-budget.md), [docs/nix.md](docs/nix.md).

## Night shift

A run left alone overnight waits out what it can: a short credential, a
usage limit, low disk, failed launches and could-not-verify results become
**parks** (the run starts nothing of that kind and resumes by itself; no
attempt is charged). A task that blocks holds the run open for an answer
(12h by default, `--answer-wait`), and `gosplan unblock` answers it in
place. Memory admission and `--verify-slots` keep verifies from
overcommitting the host, and `--notify-cmd` tells you when a task blocks, a
park lasts, or the run ends. See [docs/night-shift.md](docs/night-shift.md).

## Workflow

Two Claude Code skills cover the parts the binary does not:

- [skills/gosplan-spec](skills/gosplan-spec/SKILL.md) turns a spec document
  into a spec directory: tasks, dependencies, scopes, and verify commands a
  worker can pass honestly.
- [skills/gosplan-drive](skills/gosplan-drive/SKILL.md) preflights,
  launches, watches, debugs, re-runs and ships a run.

Symlink them into `~/.claude/skills/`. Machine-specific notes (which host
runs gosplan, resource policy) go in `~/.config/gosplan/operator.md`, which
gosplan-drive reads first.

## Install

```
go install github.com/MaxwellIsaacs/gosplan/cmd/gosplan@latest
gosplan version
```

Needs Go 1.26 or newer, `git`, and the `claude` CLI on PATH for real runs.
No cgo: the SQLite store is pure Go.

## Docker

```
docker build -t gosplan .
docker run --rm --cap-drop ALL --device /dev/net/tun \
  --security-opt seccomp=docker/seccomp-gosplan.json \
  --security-opt systempaths=unconfined \
  --security-opt apparmor=unconfined \
  gosplan gosplan-demo
```

Linux hosts only. The run flags let the worker sandbox start in the
container without `--privileged`; [docs/docker.md](docs/docker.md) explains
each one and how to run a real spec.

- **AppArmor.** `apparmor=unconfined` turns Docker's AppArmor profile off for
  the container (it denies the mounts bwrap needs); on hosts without AppArmor
  it does nothing. The container then has no AppArmor confinement; its other
  limits (no capabilities, the seccomp profile, uid 1000, no setuid binaries)
  still hold. [docker/apparmor-gosplan](docker/apparmor-gosplan) is a
  narrower profile, not yet tested on an AppArmor host: load it with
  `sudo apparmor_parser -r -W docker/apparmor-gosplan` and pass
  `--security-opt apparmor=gosplan` instead.
- **Ubuntu 23.10 and later.** With `apparmor=unconfined`, the host's
  AppArmor policy also denies the container user namespaces if
  `sysctl kernel.apparmor_restrict_unprivileged_userns` prints `= 1`, and
  `gosplan-demo` says so. Docker cannot change that from inside: either use
  `apparmor=gosplan` above (the restriction applies only to unconfined
  processes; untested like the profile), or turn it off on the host with
  `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0` (until
  reboot; to keep it, also
  `echo kernel.apparmor_restrict_unprivileged_userns=0 | sudo tee /etc/sysctl.d/60-gosplan.conf`).
  That lowers a protection for every program on the host: any local user can
  then create user namespaces and reach the kernel code behind them.
  [docs/docker.md](docs/docker.md#apparmor) has the details.

## Build and test

With Nix (flake, `x86_64-linux`; details in [docs/nix.md](docs/nix.md)):

```
nix develop -c bash -c 'gofmt -l . ; go vet ./... && go test -race -count=1 ./...'
nix build
nix flake check
```

Without the flake, using a throwaway shell, or plain Go:

```
nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git -c bash -c 'gofmt -l . ; go vet ./... && go test -race -count=1 ./...'
CGO_ENABLED=0 go build -o gosplan ./cmd/gosplan
```

The SQLite store uses `modernc.org/sqlite`, so the binary builds with
`CGO_ENABLED=0`.

## Trust boundary

Workers run in the sandbox below unless you pass `--sandbox off`.
[docs/trust-until-d7.md](docs/trust-until-d7.md) lists what is defended,
what is detected and what is still open for `--sandbox off` runs.

## Sandbox

`gosplan run` runs workers, the verify commands on their code and mutation
runs inside bubblewrap by default, and refuses to start rather than run
unsandboxed. `--sandbox off` (or `GOSPLAN_SANDBOX=off`) opts out. Set up the
credential once: run `claude setup-token`, then
`export CLAUDE_CODE_OAUTH_TOKEN=...` (keep it in a file only you can read,
sourced by your shell). Needs `bwrap`, and `pasta` and `nft` for the default
network mode. A gate that needs a host socket (the user systemd bus, the Nix
daemon) gets it in verify only, never in a worker, through
`--sandbox-verify-socket PATH` and `--sandbox-verify-env NAME`; a test a
worker writes can then reach the host when verify runs it (a self-verify
mode, see [docs/night-shift.md](docs/night-shift.md#the-self-hosting-launch)).
Everything else, including what the sandbox does not protect, is
in [docs/sandbox.md](docs/sandbox.md).

`internal/verify`, `internal/gitx` and `testdata/golden` change only by
human-reviewed commits.

## Roadmap

1. ~~Merge the budget governor.~~ Done.
2. ~~Nix: one flake, one pinned `claude`, the project's dev shell as the
   worker and verifier environment.~~ Done; see [docs/nix.md](docs/nix.md).
3. ~~Sandbox: systemd scope, bwrap, credentials and keys out of the worker's
   reach.~~ Done; see [docs/sandbox.md](docs/sandbox.md).
4. ~~Bisecting integration.~~ Done: the tip gate bisects a red integration
   tip to the breaking merge (docs/gosplan-run.md, "Merge and tip gates").
   Fresh-context retries, a stall watchdog, an offline evidence bundle.
5. Open-source release, with `verify` usable on its own.

## Glossary

| Term | Here |
|---|---|
| Five-Year Plan | the spec |
| OTK (factory quality control) | the verifier |
| Gossnab (state supply) | the budget governor |
| Brigade | tasks that run in parallel |
| Norm | a task's token estimate |
| Pripiski (padded output figures) | what the verifier is for |
| Perestroika | restructuring a codebase to fit the plan |

## Image

The header is a 1930s postcard of the building on Okhotny Ryad in Moscow
that housed Gosplan (now the State Duma), from an open archive. The logo in
`assets/logo.svg` is drawn from it.

## License

Apache-2.0. See [LICENSE](LICENSE).
