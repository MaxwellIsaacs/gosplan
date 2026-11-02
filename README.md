# nightrunner (`nr`)

`nr` is the Go core of nightrunner, the overnight orchestrator that runs one
`claude` worker per task of a spec and accepts a task only when the verifier
passes it. Today it ships the M1 verifier and event log; the orchestrator
commands (OPERATION_DYNAMO) are landing task by task and print
`not implemented yet` until theirs does.

## Commands

| command | what it does |
|---|---|
| `nr verify` | verify a task's `base..head` in a clean export: scope, protected and locked paths, the project's `[verify]` commands. Exit 0 pass, 1 fail, 2 could not verify |
| `nr replay` | fold an `events.jsonl` into task statuses; `--check` compares them with a `state.json` |
| `nr run` | schedule a spec's tasks by dependency, supervise the workers, verify each task |
| `nr status` | read-only view of a run: tasks, attempts, verdicts, observed windows |
| `nr keygen`, `nr attest`, `nr verify-attestation` | ed25519 DSSE envelopes over verdicts and their offline check |
| `nr version` | print the version |

`nr` with no or an unknown command prints usage and exits 2.

## Build and test

```
nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git -c bash -c 'gofmt -l . ; go vet ./... && go test -race -count=1 ./...'
CGO_ENABLED=0 go build -o nr ./cmd/nr
```

The SQLite store (`internal/state`) uses `modernc.org/sqlite`, so the
binary builds with `CGO_ENABLED=0`.

## Trust boundary

Workers run as the same uid as `nr run` until D7; see
[docs/trust-until-d7.md](docs/trust-until-d7.md) for what is defended,
what is detected and what is still open.

`internal/verify`, `internal/gitx` and `testdata/golden` change only by
human-reviewed commits.
