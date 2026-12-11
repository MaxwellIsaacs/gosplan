# gosplan in Docker

The image runs `gosplan` with the worker sandbox on, as it runs on a Linux
host: bubblewrap for the view, pasta and nftables for the network. Docker's
defaults block both, and gosplan refuses to start rather than run a worker
unsandboxed, so the image needs five run flags. None of them is
`--privileged`.

This is a convenience for Linux hosts. gosplan stays Linux-first: the sandbox
uses the host kernel's user namespaces, so Docker Desktop on macOS or Windows
(a Linux VM) is untested.

## Build

```
docker build -t gosplan .
```

| build arg | default | |
|---|---|---|
| `CLAUDE_CODE_VERSION` | `2.1.332` | the pinned `claude` worker (npm `@anthropic-ai/claude-code`; only its native binary goes into the image) |
| `VERSION` | `0.2.0-docker` | stamped into `gosplan version` |
| `GO_IMAGE`, `NODE_IMAGE`, `RUNTIME_IMAGE` | `golang:1.26`, `node:22-slim`, `ubuntu:24.04` | base images, e.g. a registry mirror or a base with your proxy's CA |

The image holds `gosplan`, `claude`, `git`, `bwrap`, `pasta`, `nft`, `sqlite3`
(for the demo), `tini` as PID 1, and a user `gosplan` (uid 1000). Every tool
is under `/usr`, so it is inside every worker's view. Setuid and setgid bits
are stripped from the whole image.

## Run flags

```
docker run --rm \
  --cap-drop ALL \
  --device /dev/net/tun \
  --security-opt seccomp=docker/seccomp-gosplan.json \
  --security-opt systempaths=unconfined \
  --security-opt apparmor=unconfined \
  gosplan gosplan-demo
```

These are the flags CI runs the image with. On an Ubuntu 23.10 or later host
they also need a host sysctl changed, or the narrower AppArmor profile in
place of `apparmor=unconfined`: see [AppArmor](#apparmor).

| flag | why | what it costs |
|---|---|---|
| `--security-opt seccomp=docker/seccomp-gosplan.json` | Docker's default profile allows `clone`/`unshare`/`setns`/`mount`/`umount2` only with `CAP_SYS_ADMIN`, and never `pivot_root` or `keyctl`. bwrap fails with `No permissions to create new namespace`, and `gosplan sandbox-exec` cannot join its anonymous session keyring. The profile is Docker's own with those namespace calls allowed and `keyctl` allowed only as `KEYCTL_JOIN_SESSION_KEYRING`; [docker/gen-seccomp.py](../docker/gen-seccomp.py) generates it and says exactly what changed. | Code in the container can create user namespaces, so it reaches the kernel surface an unprivileged user on the host already reaches. That is the sandbox's stated limit ([sandbox.md](sandbox.md), "Still open"). |
| `--security-opt systempaths=unconfined` | bwrap mounts a new `/proc` for each worker's PID namespace. Docker masks paths under `/proc` (`/proc/kcore`, `/proc/keys`, ...) with bind mounts, and the kernel refuses a fresh procfs while such a mount covers part of the old one: `Can't mount proc on /newroot/proc: Operation not permitted`. Needed with any seccomp setting, `unconfined` included. | Those `/proc` paths are visible in the container again. They stay root-only, and the container runs as uid 1000 with no capabilities and no setuid binaries. |
| `--device /dev/net/tun` | pasta's default network mode gives each worker a tap device. | The container can create tap devices in its own namespaces. The host's `/dev/net/tun` must be mode `0666` (the default on Debian, Ubuntu, Fedora and Arch); with `0600` pasta fails with `Failed to open() /dev/net/tun: Permission denied`. |
| `--security-opt apparmor=unconfined` | On hosts with AppArmor (Ubuntu, Debian, SUSE), Docker's `docker-default` profile denies `mount`, so bwrap fails. On hosts without AppArmor (Fedora, Arch) Docker ignores the flag. | **The container runs with no AppArmor profile at all**, not only without the mount rule: what docker-default also denies (writes to most of `/proc/sys` and `/sys`, `/proc/sysrq-trigger`, `/proc/kcore`, a few socket families) is left to the other limits: no capabilities, the seccomp profile, uid 1000, no setuid binaries. [docker/apparmor-gosplan](../docker/apparmor-gosplan) keeps docker-default and allows only what the sandbox needs, but is untested; see [AppArmor](#apparmor). |
| `--cap-drop ALL` | The container needs no capability: bwrap and pasta get theirs inside the user namespaces they create. | nothing |

Not needed: `--privileged`, any `--cap-add`, `seccomp=unconfined`.

Do **not** add `--security-opt no-new-privileges`. bwrap and the user
namespace without it work, but pasta runs the inner command as uid 0 of its
own namespace, and with `no_new_privs` that exec gains no capabilities, so
the nested bwrap cannot write its uid map (`bwrap: setting up uid map:
Operation not permitted`). The `--sandbox-net none` demo still passes with it,
which hides the problem until a real run. The image strips setuid binaries
instead, and gosplan sets `no_new_privs` itself inside each worker.

## AppArmor

### Ubuntu 23.10 and later: the user namespace restriction

Ubuntu 23.10 and later deny user namespaces to unconfined programs. Check on
the host:

```
sysctl kernel.apparmor_restrict_unprivileged_userns
```

`= 1` (Ubuntu's default) means a container run with `apparmor=unconfined`
cannot start the sandbox; `gosplan-demo` then prints this sysctl and what to
do. Docker cannot change it from inside the container: it is one setting for
the whole host. Either use the profile below instead of `apparmor=unconfined`
(a container confined by a profile is not subject to the restriction; not
yet tested), or turn the restriction off on the host:

```
# until the next reboot
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
# and across reboots
echo kernel.apparmor_restrict_unprivileged_userns=0 | sudo tee /etc/sysctl.d/60-gosplan.conf
```

That lowers a protection for every program on the host, not only Docker:
any local user, and any program they run, can create user namespaces again
and so reach kernel code (network and mount namespaces as a fake root) that
has had privilege-escalation bugs. That is the surface the sandbox itself
relies on ([sandbox.md](sandbox.md), "Still open"). To undo it, remove the
file and run `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=1`.
gosplan's own CI turns it off the same way (`.github/workflows/ci.yml`).

Not covered by CI either way: with `apparmor=unconfined`, an AppArmor profile
the host itself loads for `/usr/bin/passt` (Ubuntu's `passt` package ships
one) may attach to pasta inside the container too. CI unloads every host
profile (`aa-teardown`) before its `apparmor=unconfined` runs. If pasta fails
under `apparmor=unconfined` on such a host, look for `apparmor="DENIED"`
lines naming passt in `journalctl -k`.

### A narrower profile: docker/apparmor-gosplan

`apparmor=unconfined` drops Docker's whole AppArmor profile.
[docker/apparmor-gosplan](../docker/apparmor-gosplan) is Docker's
`docker-default` with only what bwrap and pasta need added: `mount` and
`pivot_root`, and writes under `/proc/sys/net` (pasta's `ping_group_range` in
its own network namespace). The file says why each is safe for a container
with no capabilities. Load it on the host, then pass it in place of
`apparmor=unconfined`:

```
sudo apparmor_parser -r -W docker/apparmor-gosplan
docker run --rm --cap-drop ALL --device /dev/net/tun \
  --security-opt seccomp=docker/seccomp-gosplan.json \
  --security-opt systempaths=unconfined \
  --security-opt apparmor=gosplan \
  gosplan gosplan-demo
```

To load it at every boot: `sudo cp docker/apparmor-gosplan /etc/apparmor.d/gosplan`.
It needs AppArmor 3.0 or later (Ubuntu 22.04, Debian 12). Docker fails the run
if the profile is not loaded.

**Untested.** The profile parses (`apparmor_parser -Q`, AppArmor 4.0.1), but
when it was written no AppArmor host was at hand to run the sandbox under it.
CI runs `gosplan-demo` and the pasta probe under it on the GitHub runner, as
an informational step (see [CI](#ci)); until that has passed, the documented
default stays `apparmor=unconfined`. If the profile does not work for you,
fall back to `apparmor=unconfined` and read its cost in the table above.

## Check the flags: the tamper demo

`gosplan-demo` runs [scripts/demo-tamper.sh](../scripts/demo-tamper.sh)
against the image's own binaries. Scenarios 2 and 3 run the real sandbox, so
a pass means your flags are enough. It first checks that bwrap can start and
says so if it cannot (the demo script itself stops silently after scenario 1
when gosplan refuses to start); on an AppArmor host it then also names what
is in the way, Docker's `docker-default` profile or the
`apparmor_restrict_unprivileged_userns` sysctl, and how to fix it.

Run it as a non-root user (the image default). As uid 0, scenario 2 reports a
false failure: root inside the worker's user namespace ignores the `0555`
mode gosplan gives the parent directories it creates in the worker's private
`/tmp`, so `sqlite3` creates an empty `gosplan.db` there (`no such table:
tasks`) instead of failing to open it. The state directory is still out of
the view and the forgery still fails; only the demo's check misreads it.

## Network

pasta mode refuses a loopback resolver. Docker's default bridge network gives
the container the host's resolvers, which works. A user-defined network
(`docker network create`, every Compose project) gives `127.0.0.11`, Docker's
embedded DNS, and the probe fails with `host resolver 127.0.0.11 is loopback`;
`--dns` does not change that. Mount a `resolv.conf` with real resolvers:

```
printf 'nameserver 1.1.1.1\nnameserver 9.9.9.9\n' > resolv.conf
docker run ... --network mynet -v "$PWD/resolv.conf:/etc/resolv.conf:ro" gosplan ...
```

The container's own on-link network (`172.17.0.0/16` on the default bridge)
joins the worker's deny list automatically, as every host interface does.

## A real run

```
mkdir -p ~/.local/state/gosplan-docker
docker run --rm -it \
  --cap-drop ALL --device /dev/net/tun \
  --security-opt seccomp=docker/seccomp-gosplan.json \
  --security-opt systempaths=unconfined \
  --security-opt apparmor=unconfined \
  --user "$(id -u):$(id -g)" -e HOME=/tmp \
  -e CLAUDE_CODE_OAUTH_TOKEN \
  -v ~/proj:"$HOME/proj" -v ~/specs/op:"$HOME/specs/op":ro \
  -v ~/.local/state/gosplan-docker:"$HOME/.local/state/gosplan-docker" \
  gosplan gosplan run --spec "$HOME/specs/op" --project "$HOME/proj" \
    --state-dir "$HOME/.local/state/gosplan-docker"
```

- **Credential.** `-e CLAUDE_CODE_OAUTH_TOKEN` with no value passes the
  variable from your shell, so the token never appears on a command line or
  in `docker inspect`'s argv. `~/.claude` is never mounted, for the reasons in
  [sandbox.md](sandbox.md#credential).
- **Same paths inside and out.** Mount the project at its host path, so the
  paths in run records, reports and `gosplan status` mean the same thing on
  the host.
- **Ownership.** `--user "$(id -u):$(id -g)"` keeps the project's and the
  state's files yours and keeps git's `safe.directory` check quiet. That uid
  has no home in the image, hence `HOME=/tmp` (the container's own; workers
  get homes of their own anyway). Tested with an arbitrary uid and no passwd
  entry.
- **State.** `--state-dir` on a bind mount keeps run records on the host, at
  the same path, so `gosplan status --state-dir ...` works there too.
- **Limits.** `--sandbox-memory-max` and `--sandbox-tasks-max` need a
  systemd user manager, which a container does not have. Use Docker's own
  `--memory` and `--pids-limit` for the whole container instead.
- **Toolchains.** The image has no Go, Node or Rust. A project's verify
  commands need theirs: build `FROM gosplan` and install them under `/usr`,
  or mount them and pass `--sandbox-ro` (see sandbox.md, "Exposing a
  toolchain").

## Tested

On Docker 29.10 (runc, cgroup v1, no AppArmor), kernel 6.18, x86_64, with
the flags above (`apparmor=unconfined` and `apparmor=gosplan` are both
accepted and ignored on a host without AppArmor):

- the tamper demo: all three scenarios, as uid 1000 and as an arbitrary uid;
- `gosplan run --dry-run` with `--sandbox-net pasta`: the probe passes
  (bwrap, pasta, nftables ruleset, `git` and `/usr/local/bin/claude` inside
  the view);
- inside pasta, nftables and bwrap: DNS resolves; an address on the deny list
  does not connect.

Not tested: a full `gosplan run` with the real `claude` (it needs a
credential), outbound HTTPS from a worker, arm64, rootless Docker, Podman,
SELinux hosts, AppArmor hosts other than CI's runner, and
`docker/apparmor-gosplan` anywhere until CI's step passes.

## CI

[.github/workflows/docker.yml](../.github/workflows/docker.yml) builds the
image on every push to `main` and every pull request. On the runner's stock
AppArmor policy (`kernel.apparmor_restrict_unprivileged_userns=1`) it first
loads [docker/apparmor-gosplan](../docker/apparmor-gosplan) and runs
`gosplan-demo` and the pasta probe under `apparmor=gosplan`, and checks that
`gosplan-demo` under `apparmor=unconfined` names the sysctl. That step may
fail without failing the job until the profile is known to work. Then, with
the restriction off and the host's AppArmor profiles unloaded (as in
`ci.yml`), it runs with the flags above:

- `gosplan-demo`: the sandbox with `--sandbox-net none`;
- [docker/ci-pasta-probe.sh](../docker/ci-pasta-probe.sh): a dry run with
  `--sandbox-net pasta`, which runs gosplan's own probe against the real
  `claude` in the image (the demo never starts pasta);
- `docker/gen-seccomp.py` against Docker's default profile, so the committed
  profile is exactly what the script generates.

So a change that breaks gosplan in a container fails there: a syscall the
profile denies, a tool missing from the image, a `go` line above
`GO_IMAGE`. Without a usable `/dev/net/tun`, gosplan's probe waits on pasta
instead of refusing, so CI runs it under `timeout 120`.

## Updating

- Claude Code: bump `CLAUDE_CODE_VERSION`.
- The seccomp profile: when Docker's default profile changes, regenerate it
  from `default.json` of `github.com/moby/profiles/seccomp`:
  `python3 docker/gen-seccomp.py default.json > docker/seccomp-gosplan.json`.
  Move the tag in `.github/workflows/docker.yml` with it, or its last step
  fails.
- The AppArmor profile: when Docker's `docker-default` changes
  (`apparmor/template.go` of `github.com/moby/profiles`), carry the
  change into `docker/apparmor-gosplan`, keeping the lines marked `gosplan:`.
- A new syscall or tool in the sandbox: CI's demo or probe step fails.
  Allow the call in `docker/gen-seccomp.py` (and say why there), or install
  the tool under `/usr` in the Dockerfile.
