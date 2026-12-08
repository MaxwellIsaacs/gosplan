#!/usr/bin/env bash
# OPERATION_TOUCHSTONE ratchet gate (locked: no task may change this file).
#
# Until scripts/demo-tamper.sh exists this gate is a no-op: the conformance
# suite already runs in `test`, where the TC-* tests may stay red (RED.md).
# Task 3.a (integration) is the only task whose scope may create
# scripts/demo-tamper.sh; once it exists, every TC-* conformance test
# (TestTouchstone*) must pass, so the operation cannot land its last task
# with any clause unmet.
#
# Weakness, checked in review: a 3.a that does not write the demo passes
# this gate trivially (TC-DEMO then stays red in conformance/run.sh).
set -u
if ! command -v go >/dev/null 2>&1; then
	if [ -z "${TOUCHSTONE_GATE_REEXEC:-}" ] && command -v nix >/dev/null 2>&1; then
		export TOUCHSTONE_GATE_REEXEC=1
		exec nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git nixpkgs#sqlite nixpkgs#bubblewrap nixpkgs#passt nixpkgs#nftables -c bash "$0" "$@"
	fi
	echo "touchstone-gate: go not found" >&2
	exit 1
fi
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
if [ ! -e scripts/demo-tamper.sh ]; then
	echo "touchstone-gate: no scripts/demo-tamper.sh yet: nothing to enforce"
	exit 0
fi
echo "touchstone-gate: scripts/demo-tamper.sh exists: every TC-* clause must pass"
if [ -z "${GOSPLAN_CONF_SQLITE3:-}" ] && command -v sqlite3 >/dev/null 2>&1; then
	GOSPLAN_CONF_SQLITE3=$(command -v sqlite3)
	export GOSPLAN_CONF_SQLITE3
fi
GOMEMLIMIT=2GiB go test -count=1 -timeout 40m -run '^TestTouchstone' ./conformance/
