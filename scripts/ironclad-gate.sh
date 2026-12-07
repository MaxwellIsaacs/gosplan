#!/usr/bin/env bash
# OPERATION_IRONCLAD ratchet gate (locked: no task may change this file).
#
# Before `gosplan run` defaults to the sandbox this gate is a no-op: the
# conformance suite already runs in `test`, where red tests may stay red.
# Once the default is "on" (task 3.a flips it), every SB-* and IC-*
# conformance test must pass: a default-on sandbox that does not meet its
# clauses is not allowed to land.
#
# The default is read from the built binary's own help for -sandbox, with
# GOSPLAN_SANDBOX removed from the environment.
set -u
if ! command -v go >/dev/null 2>&1; then
	if [ -z "${IRONCLAD_GATE_REEXEC:-}" ] && command -v nix >/dev/null 2>&1; then
		export IRONCLAD_GATE_REEXEC=1
		exec nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git nixpkgs#sqlite nixpkgs#bubblewrap nixpkgs#passt nixpkgs#nftables -c bash "$0" "$@"
	fi
	echo "ironclad-gate: go not found" >&2
	exit 1
fi
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
CGO_ENABLED=0 go build -o "$tmp/gosplan" ./cmd/gosplan || exit 1
help=$(env -u GOSPLAN_SANDBOX "$tmp/gosplan" run -h 2>&1 || true)
block=$(printf '%s\n' "$help" | awk '/^  -sandbox( |$)/{f=1; print; next} f && /^  -/{f=0} f{print}')
if [ -z "$block" ]; then
	echo "ironclad-gate: no -sandbox flag yet: nothing to enforce"
	exit 0
fi
if ! printf '%s\n' "$block" | grep -Eq 'default "?on"?\)'; then
	echo "ironclad-gate: -sandbox does not default to on yet: nothing to enforce"
	exit 0
fi
echo "ironclad-gate: -sandbox defaults to on: every SB-* and IC-* clause must pass"
GOMEMLIMIT=2GiB go test -count=1 -timeout 40m -run '^(TestSandbox|TestIronclad)' ./conformance/
