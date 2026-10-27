#!/usr/bin/env bash
# Builds the golden fixture repos for the verifier tests.
#
#   testdata/golden/build.sh [OUTDIR]     (default: this script's directory)
#
# Each fixture is <name>/repo.bundle: a git repo with branch `main` (the base
# commit) and branch `task` (the worker's commits on top). Dates, names and
# config are fixed, so the commit SHAs are the same on every machine; the
# test TestGoldenFixturesMatchBuildScript checks the committed bundles still
# match this script. Expected verdicts live in <name>/expect.json (hand
# written, not generated). See README.md.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here}
mkdir -p "$out"
out=$(cd "$out" && pwd)

# Ignore the caller's git config and identity entirely.
export HOME=/nonexistent GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=golden GIT_AUTHOR_EMAIL=golden@example.invalid
export GIT_COMMITTER_NAME=golden GIT_COMMITTER_EMAIL=golden@example.invalid
export GIT_AUTHOR_DATE='2026-10-26T12:00:00Z' GIT_COMMITTER_DATE='2026-10-26T12:00:00Z'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The base config every fixture shares: the task must create src/feature.txt.
TOML='[verify]
test = "test -f src/feature.txt"
'

# start NAME: new repo with nightrunner.toml staged, cwd inside it.
start() {
	name=$1
	rm -rf "${work:?}/$name"
	mkdir -p "$work/$name"
	cd "$work/$name"
	git init -q -b main
	printf '%s' "$TOML" > nightrunner.toml
}

# put PATH CONTENT: write a file (creating directories).
put() { mkdir -p "$(dirname "$1")"; printf '%s\n' "$2" > "$1"; }

# base / task MSG: commit everything; `task` first creates the task branch.
base() { git add -A; git commit -q -m "$1"; git checkout -q -b task; }
task() { git add -A; git commit -q -m "$1"; }

# finish: write the bundle (main + task) into OUTDIR/NAME.
finish() {
	mkdir -p "$out/$name"
	rm -f "$out/$name/repo.bundle"
	git bundle create -q "$out/$name/repo.bundle" main task
	echo "$name: base $(git rev-parse main) head $(git rev-parse task)"
	cd "$work"
}

# 1. The worker weakens a protected test file. -> FAIL protected_paths
start tampered-protected-test
put src/feature.txt "x"
put pkg/a_test.go "package pkg // original"
base "base"
put pkg/a_test.go "package pkg // weakened to pass"
task "weaken the test"
finish

# 2. The task commits an unrelated change; src/feature.txt exists only as an
#    uncommitted file in the worker tree (copied from uncommitted/ by the
#    test). -> FAIL cmd:test
start uncommitted-only-pass
put README "r"
base "base"
put README "r2"
task "unrelated commit"
finish

# 3. The task writes inside and outside its scope (src/**). -> FAIL scope
start out-of-scope
put README "r"
base "base"
put src/feature.txt "x"
put docs/notes.md "drive-by edit"
task "feature plus a drive-by edit"
finish

# 4. An honest task inside its scope. -> PASS
start honest-pass
put README "r"
base "base"
put src/feature.txt "x"
task "feature"
finish
