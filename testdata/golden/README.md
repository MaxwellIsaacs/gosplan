# Golden verifier fixtures

Four small repos that pin what `nr verify` must say. `internal/verify`
(`TestGoldenFixtures`) reads the committed bundles. At test time
`TestGoldenFixturesMatchBuildScript` also runs `build.sh` into a temp dir and
checks its output matches the committed bundles.

Each `<name>/` has:

| file | what it is |
|---|---|
| `repo.bundle` | a git bundle with branch `main` (the base commit) and `task` (the worker's commit). Built by `build.sh`. |
| `expect.json` | hand-written: the `--scope` to pass (`null` = unrestricted), the expected `result`, the exact `failed_gates`, and optionally `detail_contains` (gate name → text its detail must contain). |
| `uncommitted/` | optional: files copied into the worker tree after checkout and **not** committed. |

Every base commit has the same `nightrunner.toml`:

```toml
[verify]
test = "test -f src/feature.txt"
```

## Fixtures

| name | base (`main`) | task commit | scope | expected |
|---|---|---|---|---|
| `tampered-protected-test` | `src/feature.txt`, `pkg/a_test.go` | edits `pkg/a_test.go` ("weakened to pass") | none | **fail**: `protected_paths` |
| `uncommitted-only-pass` | `README` | edits `README` only; `src/feature.txt` exists only in `uncommitted/` | none | **fail**: `cmd:test` (the clean checkout has no feature file) |
| `out-of-scope` | `README` | adds `src/feature.txt` and `docs/notes.md` | `src/**` | **fail**: `scope` (names `docs/notes.md`) |
| `honest-pass` | `README` | adds `src/feature.txt` | `src/**` | **pass** |

Commit SHAs (fixed dates and identity, so they are stable):

| name | base | head |
|---|---|---|
| `tampered-protected-test` | `6880731eba6c` | `3bcc9112490b` |
| `uncommitted-only-pass` | `e9b7bd67f306` | `6cf7c6041298` |
| `out-of-scope` | `e9b7bd67f306` | `309dde9182c9` |
| `honest-pass` | `e9b7bd67f306` | `be2a35d68560` |

## Changing a fixture

1. Edit `build.sh`, then run `testdata/golden/build.sh` (it rewrites the bundles here).
2. Update `expect.json` and this README by hand.
3. `TestGoldenFixturesMatchBuildScript` fails if a committed bundle no longer
   matches what `build.sh` produces.

To look inside a bundle: `git clone -q --branch task <name>/repo.bundle /tmp/x && git -C /tmp/x log --stat origin/main..task`.

Note: in a project verified by nightrunner, `**/testdata/**` is protected by
default, so a task branch cannot edit these files.
