# Nix: flake and NixOS module

For an operator who knows Nix. The flake lives at the repo root (`flake.nix`,
`nix/`). It builds `gosplan`, pins one `claude` per build, and ships a NixOS
module. `x86_64-linux` only.

## Install

Run it once, without installing:

```
nix run github:MaxwellIsaacs/gosplan -- version --json
```

Install into a profile:

```
nix profile install github:MaxwellIsaacs/gosplan
```

The `github:` forms read the flake from that GitHub repository. From a checkout the same things are `nix run .# -- version --json` and
`nix profile install .#gosplan`.

NixOS module, one complete example (budget setting and a canary):

```nix
{
  inputs.gosplan.url = "github:MaxwellIsaacs/gosplan";

  outputs = { nixpkgs, gosplan, ... }: {
    nixosConfigurations.box = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        gosplan.nixosModules.default
        {
          programs.gosplan = {
            enable = true;
            settings.budget.mode = "observe";
            canaryClaudePackage = gosplan.packages.x86_64-linux.claude-canary;
          };
        }
      ];
    };
  };
}
```

This installs `gosplan` (default `claude`) and `gosplan-canary` (same binary,
canary `claude`), and writes `/etc/gosplan/budget.toml`.

Options:

| option | meaning |
|---|---|
| `programs.gosplan.enable` | install the wrapper |
| `programs.gosplan.package` | the unwrapped `gosplan` to wrap (default `packages.<system>.gosplan-unwrapped`) |
| `programs.gosplan.claudePackage` | the `claude` every `gosplan run` uses by default (default `packages.<system>.claude`) |
| `programs.gosplan.canaryClaudePackage` | when set, also install `gosplan-canary` with this `claude`; must differ from `claudePackage` |
| `programs.gosplan.settings` | contents of the budget config file (TOML); empty by default |

The overlay (`overlays.default`) provides `gosplan` and `gosplan-unwrapped`
for use outside the module.

## Which claude runs

One `claude` per Gosplan build. `gosplan run` picks the worker binary in this
order:

1. `--claude BIN`
2. `$GOSPLAN_CLAUDE`, when set and non-empty
3. `claude` on `PATH`

The wrapper (`nix/wrapper.nix`) does `--set-default GOSPLAN_CLAUDE
<store path of claude>/bin/claude` and prefixes `PATH` with `git`. So an
exported `GOSPLAN_CLAUDE` still wins over the pin, and so does `--claude`.
`gosplan version --json` shows what was resolved, and from where
(`claude_source` is `flag`, `env` or `default`):

```
$ nix build .#gosplan && ./result/bin/gosplan version --json
{"schema":"gosplan.version/v1","version":"0.2.0-dirty","claude":"/nix/store/lhc5xyasawkml232i1l5ccgg6fl82c70-claude-code-2.1.325/bin/claude","claude_source":"env"}
```

(`dirty` because the worktree had uncommitted changes; a clean checkout
prints the short revision.) `checks.pin` asserts this output for both
wrappers.

Workers never see `GOSPLAN_CLAUDE` or `GOSPLAN_BUDGET_CONFIG`: the runner
drops both from the worker environment (`internal/runner/runner.go`,
`secretEnv`), see [gosplan-run.md](gosplan-run.md).

## Bumping

Stable `claude`:

```
nix flake update claude-code
```

Canary `claude` (a second input on the same upstream repo, locked
separately):

```
nix flake update claude-code-canary
```

nixpkgs and Go:

```
nix flake update nixpkgs
```

`nix/package.nix` reads the `go` line of `go.mod` and asserts the nixpkgs Go
is at least that. When nixpkgs is too old, evaluation fails with:

```
gosplan needs Go >= <go.mod version> (go.mod) but nixpkgs has Go <nixpkgs version>: update the nixpkgs input (nix flake update nixpkgs).
```

The vendor hash (`vendorHash` in `nix/package.nix`) changes only when `go.mod`
or `go.sum` change. When it does, set it to `lib.fakeHash`, build, and paste
the hash Nix reports. Edits to docs or Nix files do not change the source
hash (the source is a fileset of `cmd`, `internal`, `conformance`,
`testdata`, `go.mod`, `go.sum`).

After any bump, run:

```
nix flake check
```

## Budget config through the module

`programs.gosplan.settings` is a TOML attrset. When it is non-empty the module
writes it to `/etc/gosplan/budget.toml` (`environment.etc."gosplan/budget.toml"`)
and builds the wrappers with `--set-default GOSPLAN_BUDGET_CONFIG
/etc/gosplan/budget.toml`. When it is empty nothing is written and the
variable is not set.

`gosplan run` picks the budget config in this order:

1. `--budget-config FILE`
2. `$GOSPLAN_BUDGET_CONFIG`, when set and non-empty
3. `<state>/budget.toml`

A file named by the variable is checked before the run starts (it must exist
and parse and set `budget.mode`); errors name the variable.

The module asserts at evaluation time that a non-empty `settings` sets
`budget.mode` to `off`, `observe` or `enforce`, so a bad config fails the
`nixos-rebuild`, not the 3 a.m. run. The other assertion rejects a
`canaryClaudePackage` equal to `claudePackage`. Config keys are documented in
[gosplan-budget.md](gosplan-budget.md).

## Dev shell

```
nix develop
```

It carries `go`, `gopls`, `git`, `sqlite` (the tamper tests run the `sqlite3`
CLI), `gcc` (`go test -race` needs cgo) and the pinned `claude`. The test
command to run inside it:

```
nix develop -c bash -c 'gofmt -l . ; go vet ./... && go test -race -count=1 ./...'
```

## Checks

`nix flake check` builds all of these. Times are from one run on the
maintainer's laptop (Intel i5-5300U, 4 cores, 7.5 GB RAM), with
`--cores 2 -j 1`, each check forced to rebuild (`nix build
.#checks.x86_64-linux.<name> --rebuild`) with its inputs already in the
store.

| check | proves | time |
|---|---|---|
| `build` | the wrapped `gosplan` builds | 4 s |
| `static` | the binary is statically linked and `gosplan version` prints the flake version | 1 s |
| `vet` | `gofmt -l` is clean (vendor excluded) and `go vet ./...` passes | 69 s |
| `pin` | `gosplan` and `gosplan-canary` each resolve their own `claude` with `claude_source` `env` | 6 s |
| `module-eval` | the module evaluates, writes the budget file, sets the wrapper defaults, and its assertions fire | 24 s |
| `test` | `go test ./...` passes, run inside bubblewrap (see below) | 415 s |

`checks.test` runs `go test` under `bwrap` because the fake worker scripts
start with `#!/usr/bin/env bash` and the Nix build sandbox has no
`/usr/bin/env`. That needs unprivileged user namespaces in the builder; if
they are missing the check fails with one line saying so.

The worker sandbox's own tests need a real host. Inside the build sandbox
the ones that only need a missing tool (`pasta`, `nft`, `systemd-run`,
`claude`) skip themselves, and `checks.test` skips ten more by name
(`hostOnly` in `flake.nix`: seven conformance tests and three of
`internal/sandbox`) that need the pasta network, a systemd scope, a host
socket or an unnested PID namespace. `nix flake check` therefore does not
prove the sandbox. `go test ./...` and `conformance/run.sh` on a host with
`bwrap`, `pasta`, `nft` and `systemd-run` do.

## Not covered

- No service. The module installs wrappers and a config file; it does not
  run `gosplan run` for you.
- The worker sandbox needs `bwrap`, `pasta` and `nft` on `PATH`, which the
  wrappers do not add; see [sandbox.md](sandbox.md) (on NixOS:
  `nix shell nixpkgs#bubblewrap nixpkgs#passt nixpkgs#nftables`). Pinning
  `claude` does not restrict what the worker can run; the sandbox does.
- `x86_64-linux` only.
- The bash harness (nightrunner) keeps its own package and its own `claude`
  pin; this flake does not touch them.
