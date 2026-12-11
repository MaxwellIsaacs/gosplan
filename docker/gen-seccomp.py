#!/usr/bin/env python3
"""Generate docker/seccomp-gosplan.json from Docker's default seccomp profile.

Usage: python3 docker/gen-seccomp.py DEFAULT_JSON > docker/seccomp-gosplan.json

DEFAULT_JSON is default.json of github.com/moby/profiles/seccomp (the profile
dockerd compiles in; v0.3.0 when this file was written). The output is that
profile with exactly these changes, and no others:

- clone, clone3, unshare, setns, mount, umount2 and pivot_root are allowed
  without CAP_SYS_ADMIN. bwrap (and pasta) create user, mount, PID, IPC, UTS,
  cgroup and network namespaces as an unprivileged user and pivot into a new
  root; Docker's default profile allows those calls only to a container that
  holds CAP_SYS_ADMIN, which we do not want to grant. The conditional clone
  rules and clone3's ENOSYS rule are dropped, since the new rule covers them.
- keyctl is allowed only with KEYCTL_JOIN_SESSION_KEYRING (1) as its first
  argument. `gosplan sandbox-exec` joins a fresh anonymous session keyring
  before it installs its own filter that denies keyctl, add_key and
  request_key; Docker's profile denies keyctl entirely, which would make
  every sandboxed launch exit 125. add_key and request_key stay denied.

Everything else Docker denies (bpf, perf_event_open, ptrace on old kernels,
open_tree, fsopen, move_mount, the other CAP_SYS_ADMIN calls, ...) stays denied.
"""
import json
import sys

NS_CALLS = ["clone", "clone3", "unshare", "setns", "mount", "umount2", "pivot_root"]
KEYCTL_JOIN_SESSION_KEYRING = 1


def main(path):
    with open(path) as f:
        prof = json.load(f)
    out = []
    for rule in prof["syscalls"]:
        names = [n for n in rule["names"] if n not in NS_CALLS]
        if not names:
            continue  # the conditional clone rules and clone3's ENOSYS rule
        rule = dict(rule, names=names)
        out.append(rule)
    out.append({
        "names": NS_CALLS,
        "action": "SCMP_ACT_ALLOW",
        "comment": "gosplan: bwrap and pasta create namespaces as an unprivileged user",
    })
    out.append({
        "names": ["keyctl"],
        "action": "SCMP_ACT_ALLOW",
        "args": [{"index": 0, "value": KEYCTL_JOIN_SESSION_KEYRING, "op": "SCMP_CMP_EQ"}],
        "comment": "gosplan: sandbox-exec joins an anonymous session keyring, then denies keyctl itself",
    })
    prof["syscalls"] = out
    json.dump(prof, sys.stdout, indent="\t")
    sys.stdout.write("\n")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: gen-seccomp.py DEFAULT_JSON")
    main(sys.argv[1])
