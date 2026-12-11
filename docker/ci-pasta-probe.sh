#!/bin/sh
# CI check (.github/workflows/docker.yml), run inside the gosplan image: a
# dry run with the sandbox on and --sandbox-net pasta, which runs gosplan's
# own sandbox probe (bwrap, pasta, nftables, the claude in the image) and
# prints the resolved profile. gosplan-demo runs with --sandbox-net none, so
# this is what covers pasta mode. A dry run prints a refused probe instead of
# failing, so the output is checked here.
set -eu
tmp=$(mktemp -d)
spec=$tmp/spec proj=$tmp/proj
mkdir -p "$spec/prompts" "$proj"
echo '# pasta probe' >"$spec/spec.md"
echo 1.a >"$spec/prompts/sequence.txt"
echo '# 1.a' >"$spec/prompts/1.a.md"
git -C "$proj" init -q -b main
printf '[verify]\ntest = "true"\n' >"$proj/nightrunner.toml"
git -C "$proj" add nightrunner.toml
git -C "$proj" -c user.name=ci -c user.email=ci@example.invalid -c commit.gpgsign=false commit -q -m base
out=$(gosplan run --dry-run --spec "$spec" --project "$proj" --state-dir "$tmp/state" \
	--sandbox on --sandbox-net pasta --sandbox-credential none)
printf '%s\n' "$out"
printf '%s\n' "$out" | grep -q '^sandbox: on (bwrap ' || {
	echo "ci-pasta-probe: the sandbox probe refused (see the sandbox: line above)" >&2
	exit 1
}
printf '%s\n' "$out" | grep -q '^  net: pasta, ' || {
	echo "ci-pasta-probe: the worker network is not pasta" >&2
	exit 1
}
echo "ci-pasta-probe: pasta mode starts in the container"
