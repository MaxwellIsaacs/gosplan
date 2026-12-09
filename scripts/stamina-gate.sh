#!/usr/bin/env bash
# OPERATION_STAMINA ratchet gate (locked: no task may change this file).
#
# Until docs/night-shift.md exists this gate is a no-op: the conformance
# suite already runs in `test`, where the NS-* tests may stay red (RED.md).
# Task 4.a (seams, docs, integration) is the only task whose scope may
# create docs/night-shift.md; once it exists, every NS-* conformance test
# (TestStamina*) must pass, so the operation cannot land its last task with
# any clause unmet.
#
# Weakness, checked in review: a 4.a that does not write the doc passes this
# gate trivially (NS-DOCS then stays red in conformance/run.sh).
set -u
if ! command -v go >/dev/null 2>&1; then
	if [ -z "${STAMINA_GATE_REEXEC:-}" ] && command -v nix >/dev/null 2>&1; then
		export STAMINA_GATE_REEXEC=1
		exec nix shell nixpkgs#go nixpkgs#gcc nixpkgs#git nixpkgs#sqlite nixpkgs#bubblewrap nixpkgs#passt nixpkgs#nftables -c bash "$0" "$@"
	fi
	echo "stamina-gate: go not found" >&2
	exit 1
fi
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
if [ ! -e docs/night-shift.md ]; then
	echo "stamina-gate: no docs/night-shift.md yet: nothing to enforce"
	exit 0
fi
echo "stamina-gate: docs/night-shift.md exists: every NS-* clause must pass"
if [ -z "${GOSPLAN_CONF_SQLITE3:-}" ] && command -v sqlite3 >/dev/null 2>&1; then
	GOSPLAN_CONF_SQLITE3=$(command -v sqlite3)
	export GOSPLAN_CONF_SQLITE3
fi
GOMEMLIMIT=2GiB go test -count=1 -timeout 40m -run '^TestStamina' ./conformance/
