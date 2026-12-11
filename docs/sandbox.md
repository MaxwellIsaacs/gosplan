# The worker sandbox

`gosplan run` runs everything that executes code a worker chose inside
bubblewrap: the `claude` worker itself, the extraction of its commits, the
commands `gosplan verify` runs on its code, and mutation runs on it. Each
launch gets an allowlist view of the filesystem, a repository of its own, a
keep-list environment, an isolated network and a PID namespace that dies with
the launch. The sandbox is **on by default and fails closed**: if it cannot
start, `gosplan run` refuses to start. It never runs a worker unsandboxed by
accident.

To opt out, pass `--sandbox off` or set `GOSPLAN_SANDBOX=off` (the flag wins
when both are present; any other value of the variable is an error, exit 2).
A run with the sandbox off prints one line on stderr at start:

```
gosplan run: unsandboxed: workers run as you, with your files (see docs/sandbox.md)
```

and records `{"schema":"gosplan.sandbox/v1","mode":"off"}` in
`<state>/runs/<run>/sandbox.json` and `sandbox: off` in the report. What an
unsandboxed run leaves open is in [trust-until-d7.md](trust-until-d7.md).
Any `--sandbox-*` flag other than `--sandbox` itself, given together with
`--sandbox off`, is an error (exit 2).

## The boundary

With `--sandbox on`, code chosen by a worker (the model, the commands it
runs, the code it commits, the test commands that code makes `gosplan verify`
run, and mutation runs on it) can read and write only:

- its own workspace (a repository of its own) and its own empty home;
- for verify and mutation: the clean export and the fresh home of that one
  command;
- read-only: the system roots, an `/etc` subset, the project's object store
  (worker and extract only), and what you add with `--sandbox-ro` and
  `--sandbox-rw` (the latter read-write).

It reaches the network only through pasta's NAT with host loopback, host
addresses and private ranges dropped, or not at all. It holds exactly one
inference credential and nothing else of yours. When its attempt or command
ends, every process it started is dead. And `gosplan run` never runs git, or
anything else, with its own privileges in a directory a worker has written.

The limits of this are under [Still open](#still-open).

## Profiles and launch order

One builder produces every sandboxed argv. There are four profiles:

| profile | workdir | home | object store | network | credential | extra `--sandbox-ro/-rw` | out dir |
|---|---|---|---|---|---|---|---|
| worker | workspace, RW | `<run dir>/home/<task>/<attempt>/` at `/home/worker` | RO | `--sandbox-net` | yes | yes | none |
| extract | workspace, **RO** | a new empty dir at `/home/worker` | RO | none | no | no | `<run dir>/extract/<task>/<n>/`, RW |
| verify | the command's own fresh export, RW, with locked and protected paths re-bound RO | the command's own fresh home, at its host path | no | `--sandbox-verify-net` | no | yes | none |
| mutation | the mutation tree, RW | a new empty dir at `/home/worker` | no | `--sandbox-verify-net` | no | yes | gremlins' config RO and output dir RW, at their host paths |

The argv `gosplan run` executes for a worker is, outermost first:

```
[systemd-run --user --scope --collect --quiet --unit <unit> -p MemoryMax=… -p TasksMax=… --]   only with limits
[pasta --config-net --no-map-gw -t none -u none -T none -U none --quiet --]                     net pasta
[sh -c 'nft -f "$0" && exec "$@"' RULES]                                                         net pasta
bwrap <view> -- <gosplan> sandbox-exec -- <inner argv, argv[0] an absolute path>
```

The driver is unchanged: it starts that argv in its own process group, reads
stdout, waits, and kills the group as before.

### Kill guarantee

bwrap runs with `--unshare-user --unshare-pid --unshare-ipc --unshare-uts
--unshare-cgroup --die-with-parent --new-session`, and `--uid`/`--gid` set to
your uid and gid. Everything inside lives in a PID namespace whose init dies
with the bwrap process; the kernel then kills every process in the namespace,
whatever session or process group it moved to (`setsid()` does not help).
Killing the driver's process group is enough, and a normal exit leaves nothing
behind. The same holds for every verify command and mutation run. The guarantee
never depends on the systemd scope. `--new-session` blocks `TIOCSTI` into
your terminal.

## Filesystem view

The root is an empty tmpfs. Nothing is visible unless a row puts it there.

| inside | source | mode |
|---|---|---|
| each of `/nix/store /usr /bin /sbin /lib /lib64 /opt /run/current-system` that exists on the host (never `/nix` as a whole) | same path; a host symlink such as Arch's `/bin -> usr/bin` is recreated as the same symlink | read-only |
| each of `/etc/{resolv.conf,hosts,passwd,group,nsswitch.conf,localtime,ssl,ca-certificates,pki,nix,static}` that exists | same path; a symlinked entry is recreated as the same symlink when its resolved target is inside the view (or it dangles on the host), and bound from its resolved target otherwise (see below) | read-only |
| `/proc`, `/dev` | new | |
| `/tmp` | tmpfs | read-write |
| home | per profile, created empty by `gosplan run` (0700) | read-write |
| workdir | per profile, at its host path | per profile; a scoped worker's is read-only except `.git` and its scope's directories (see [The workspace](#the-workspace)) |
| result dir (worker only) | `<run dir>/results/<task>.<attempt>/`, at its host path | read-write |
| the project's object store | `<project>/.git/objects`, at its host path | read-only |
| out dir (extract only) | `<run dir>/extract/<task>/<attempt>/`, at its host path | read-write |
| each `--sandbox-ro PATH` | same path | read-only |
| each `--sandbox-rw PATH` | same path | read-write |
| each `--sandbox-verify-socket PATH` (verify and mutation only) | same path | read-write |

The candidate lists are fixed in code; which entries exist is detected at run
start. Not in the view: the state directory (apart from the worker's own
result directory), the spec directory, the project's
working tree, refs and config, your `HOME` (and in it `~/.claude` and
`~/.ssh`), the attest key, other tasks' workspaces and homes.

Binding a path at its host path makes bwrap create its parents as empty mount
points. A worker can see that `<state>/worktrees/<run>/<task>` exists, and
nothing beside it.

### Symlinked `/etc` entries

A host `/etc` entry is often a symlink. NixOS `/etc/passwd -> /etc/static/passwd`
resolves into `/nix/store` and Arch `/etc/localtime` into `/usr`: both
targets are in the view, so the link is recreated as is. Ubuntu
`/etc/resolv.conf -> /run/systemd/resolve/stub-resolv.conf` is not: `/run` is
never in the view, and a recreated link would dangle (DNS inside falls back to
localhost). For such an entry, `gosplan run` resolves the link fully at run
start and checks the target against the mounts of every other candidate. If
it is outside them, a regular file, or a directory with no unix socket
anywhere below it, is bound read-only from its resolved path at the link's
path. Anything else (a socket, fifo or device, a directory holding a socket
or one that cannot be fully walked) is left out of the view. A link that
dangles on the host is recreated unchanged.

- **Security.** Only the resolved file (or socket-free directory) is bound,
  never its parent: `/run/systemd/resolve/` holds systemd-resolved's varlink
  socket (`io.systemd.Resolve`) and stays out, so no host unix socket enters
  the view. The bind is read-only. The target is chosen by root's `/etc`, not
  by the worker and not by `--sandbox-ro`, and it is a file the host already
  lets every user read. Residual risk: if root points one of these
  candidates into your home or the state directory, that file becomes
  readable inside; the operator-path refusals of `--sandbox-ro` do not apply
  to system mounts.
- **`Inside` and the probe.** The inside-the-view test (`Inside`, used by the
  `PATH` rule and the probe) is unchanged. After this rule, the system part of
  a view holds a recreated link whose target is missing from the view only
  when the link dangles on the host too; nothing under such a target exists
  on the host, so no host path the probe or the `PATH` filter asks about can
  be wrongly reported inside. The probe needs no change.
- **Timing.** The resolved path is fixed at run start and bound by path at
  each launch. A file target: a resolver that renames a new file into place
  is picked up by the next launch; a file target that disappears mid-run
  makes later launches fail to start (bwrap cannot bind a missing source). A
  directory target is checked again at each launch with the same rule: the
  run-start list (`SystemMountsMarked`) marks it `Recheck`, and `sandbox.Argv`
  walks it before every launch (`bindableEtcTarget`). A directory that now
  holds a unix socket anywhere below it, can no longer be fully walked, is
  gone or has been replaced by a symlink is left out of that launch's view, as if it had been so at run start;
  a directory without a socket stays in the view. This covers every profile
  (worker, extract, verify, mutation and the probe), `gosplan verify`'s
  included: the mark is stored in `verify-profile.json` (`"Recheck": true`)
  and the verify commands and the merge and tip gate commands launch from
  that file. Only resolved `/etc` directory targets are walked; the system
  roots (`/nix/store`, `/usr`, ...), plain `/etc` entries, file targets,
  recreated links and `--sandbox-ro/-rw` paths never are. The walk runs
  before bwrap starts, so a socket created between the walk and the bind is
  in that one launch's view.

### `--sandbox-ro` and `--sandbox-rw`

Both take absolute paths that exist, and both are repeatable. These are
refused at start (`sandbox unavailable: ...`):

- a path that is, contains or is inside: the state directory, the spec
  directory, the project directory, your Claude directory (`$CLAUDE_CONFIG_DIR`,
  else `~/.claude`), the attest key or its directory;
- `/`, or your `HOME` itself;
- `/tmp`, `/run`, `/run/user/<uid>`, `$XDG_RUNTIME_DIR` and anything inside them;
- a directory that contains a unix socket anywhere below it (walked without
  following symlinks). A path that *is* a socket is allowed: naming it exactly
  is an explicit choice;
- for `--sandbox-rw` only: a path that is, contains or is inside an entry of
  your `PATH` (after symlinks are resolved) or the directory of a tool
  `gosplan run` itself runs (git, claude, bwrap, pasta, nft, systemd-run,
  gremlins, the gosplan binary). Otherwise `--sandbox-rw ~/go` would let a
  worker plant `~/go/bin/git`, which `gosplan run` then runs as you.

### Exposing a toolchain

A toolchain under your home is not in the view. Give it with `--sandbox-ro`:

```
gosplan run --spec ~/specs/op --project ~/proj --sandbox-ro ~/.rustup --sandbox-ro ~/.cargo
```

Use `--sandbox-rw` only for what the worker must write (a shared build cache,
say), and know that anything read-write there is writable by every worker and
every verify command, and persists. `--sandbox-rw` of a directory on your `PATH` is
refused; `--sandbox-ro` of it is fine.

`~/.nix-profile` works without any flag because of the `PATH` rule: each
absolute `PATH` entry is resolved through symlinks, and the resolved directory
is kept, in order and without duplicates, only if it is inside the view (under
a system root or a `--sandbox-ro/-rw` path). `~/.nix-profile/bin` is not in
the view, but its target `/nix/store/...-user-environment/bin` is, so that is
what the worker's `PATH` holds. Entries that resolve outside the view are
dropped. The claude binary is resolved the same way and must be inside the
view.

### Why `/nix/var` is never bound

`/nix/var` holds the Nix daemon socket. Read-only does not stop `connect(2)`:
a worker that can reach `/nix/var/nix/daemon-socket/socket` can ask the daemon
to build a fixed-output derivation whose builder runs in the **host** network
namespace, and store writes through the daemon are root-equivalent for a
`trusted-users` operator. So `/nix` is never bound whole, `/run` is never
bound, and no host unix socket is in any view. The same reasoning is why a
`--sandbox-ro` or `--sandbox-rw` directory with a socket below it is refused.

## The workspace

With the sandbox on there are no `git worktree`s in your project. Each attempt
gets a repository of its own at `<state>/worktrees/<run>/<task>` (the same path
on every attempt), created with `git init`, with `objects/info/alternates`
pointing at `<project>/.git/objects` so every project object resolves, and the
branch `gosplan/<run>/<task>` checked out at the task's base. In the project,
`refs/heads/gosplan/<run>/<task>` is pointed at the base.

The worker commits in its own repository. Whatever it puts in that
repository's `.git/config`, hooks, attributes or filters stays there.

**Write scope by the mount.** A task with a `scope` gets its workspace
read-only, with `.git` (so commits work) and, per scope glob, the directory
that holds what the glob names bound read-write: the glob's longest literal
directory prefix (`src/**` gives `src/`), or the nearest existing ancestor
of it. A write anywhere else fails at once with `Read-only file system`,
instead of an attempt spent and refused later by the `scope` gate. The
preamble tells the worker so, and that the answer to needing a file outside
its scope is `GOSPLAN_BLOCKED`, not a workaround. A scope that resolves to
the workspace root (a glob such as `**`) leaves the whole workspace
writable. The `scope` gate at verify still decides: the mount only makes a
mistake fail early.

**The result directory.** Every worker gets `GOSPLAN_RESULT_FILE`, the
absolute path `<run dir>/results/<task>.<attempt>/result.json`. gosplan
makes the directory, empty and 0700, before the launch; sandboxed, it is
bound read-write at its host path and is the one writable path of the state
dir in the worker's view. What the worker writes there is read after it
exits ([night-shift.md](night-shift.md#the-workers-result-file)); nothing
else under `results/` is created, moved or deleted by gosplan.

When the worker exits, its commits are **extracted** inside the extract
profile (workspace read-only, no network, no credential, a fixed minimal
environment): the claimed tip is read and, if it is not the base, bundled as
`<run dir>/extract/<task>/<n>/result.bundle`. The tip must be 40 lowercase hex
characters and the bundle a regular file directly in that directory, else the
attempt has no usable head. Extraction is bounded by
`--sandbox-extract-timeout` (default: the `--stall-timeout` value). Then, in
your project, the bundle is fetched with `fetch.fsckObjects` and
`transfer.fsckObjects` on, into `refs/gosplan/incoming/<run>/<task>`. The head
is read from that ingested ref, never from what the worker printed, and
`refs/heads/gosplan/<run>/<task>` is moved to it.

A retry is a new repository at the base; the old one is deleted, never reset.
Removal is robust against trees a worker left `0555` (it adds `u+w` to every
directory first, without following symlinks).

**Looking at a failed attempt.** The repository is still there after the
attempt: `git -C <state>/worktrees/<run>/<task> log`, until the next attempt
replaces it or the task is removed. Read it as you would any untrusted
repository: its config and hooks are the worker's. Use
`git -c core.hooksPath=/dev/null -c core.fsmonitor=false ...` or copy it
first. The extract output of each attempt is in `<run dir>/extract/<task>/<n>/`.

## Credential

`--sandbox-credential token|none` (default `token`). With `token`, no file or
directory of your Claude configuration is mounted. Exactly one variable is set
inside, chosen at each launch from the first of these that has a value:

1. `CLAUDE_CODE_OAUTH_TOKEN` in `gosplan run`'s environment (the long-lived
   token of `claude setup-token`; recommended);
2. `ANTHROPIC_API_KEY` in `gosplan run`'s environment;
3. `claudeAiOauth.accessToken` of `<claude dir>/.credentials.json`
   (`$CLAUDE_CONFIG_DIR`, else `~/.claude`), passed inside as
   `CLAUDE_CODE_OAUTH_TOKEN`. Only that field is read; the refresh token and
   every other field (MCP OAuth tokens) never leave the file.

`none` sets no credential variable. It is for fake workers and tests.

```
+--------------------------- do this once ----------------------------+
|  claude setup-token                    # prints a long-lived token   |
|  umask 077; printf 'export CLAUDE_CODE_OAUTH_TOKEN=%s\n' '<token>' \ |
|      > ~/.config/gosplan-token         # a file only you can read     |
|  # in your shell profile:                                            |
|  [ -r ~/.config/gosplan-token ] && . ~/.config/gosplan-token         |
+----------------------------------------------------------------------+
```

The token is inference-only. Do not put it in a file others can read, in a
repository, or on a command line. (`export CLAUDE_CODE_OAUTH_TOKEN=...` typed
into your shell is the same thing; the file just survives the next login.)

**Min-life rule (source 3 only).** `claudeAiOauth.expiresAt` must be at least
`--sandbox-token-min-life` (default `30m`) after now, because a worker whose
token expires mid-attempt fails that attempt. If it is not, `gosplan run` runs
`claude -p /usage ...` once as you (it refreshes the file itself; refreshes
are one at a time across launches, and a launch that waited re-reads the file
before refreshing again) and reads the file again. If it is still short, the
launch fails with:

```
sandbox credential: access token expires at <time>; run "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN
```

The file is read at every launch, never cached and never written by
`gosplan run`.

**Mid-run: the credential park.** Before every dispatch of a sandboxed run
with `--sandbox-credential token`, the credential source is re-read. If
there is no credential, or the `.credentials.json` token has less than
`--sandbox-token-min-life` left, the run parks instead of letting launches
fail and spend the task's attempts: the task stays `pending` with no
attempt row and nothing charged, every other pending task meets the same
check (so the run waits while its running tasks finish), and the source is
re-read every `--sandbox-credential-recheck` (default `1m`, policy). While
parked, `gosplan run` also runs the `claude -p /usage` refresh in the
background, at most once per recheck interval. It says so once per run on
stderr:

```
gosplan run: sandbox credential: the access token expires at <time>, less than --sandbox-token-min-life 30m0s away: new attempts wait (none is spent) and the source is re-read every 1m0s; to end this for good run "claude setup-token" once and export CLAUDE_CODE_OAUTH_TOKEN in the shell that launches gosplan
```

and `sandbox credential: a token valid until <time> appeared; resuming` when
a usable credential is back. A launch that passed this check and still fails
in the launcher (the token crossed the threshold in between) fails to start
as before. The one-time fix is the box above: `claude setup-token`, then
`export CLAUDE_CODE_OAUTH_TOKEN` in the shell that launches gosplan (an
environment token has no expiry gosplan can read, so it never parks).

**Why `~/.claude` is never mounted.** A bound `~/.claude` lets a worker write
`~/.claude/settings.json` hooks, skills and `CLAUDE.md`, which then run
**unsandboxed in your next interactive session**. It also exposes every
session transcript and the MCP OAuth tokens stored in `.credentials.json`.

**What a worker can do with the credential it holds.** It must be in the
environment of `claude`, and the commands the model runs are claude's children,
so the model's own commands can read it. With a token from `.credentials.json`
that is an access token of at most a few hours. With
`CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token` it is a long-lived
inference-only token: a worker can spend your plan's usage with it, from
inside the sandbox or (by sending it out over the allowed internet) from
anywhere, until you revoke it. It cannot read your other credentials; none
are in the view. The credential value is never in an argv, a log line, an error
message, `sandbox.json` or the report; only its source
(`env:CLAUDE_CODE_OAUTH_TOKEN`, `env:ANTHROPIC_API_KEY`, `file:<path>`) is.

### Environment

The worker's environment inside is exactly: `HOME=/home/worker`, `PATH` (above),
`LANG`, `LC_ALL`, `LC_CTYPE`, `TERM` and `TZ` when set in yours;
`GOSPLAN_RUN`, `GOSPLAN_TASK`, `GOSPLAN_ATTEMPT`, `GOSPLAN_ATTEMPT_NONCE`,
`GOSPLAN_RESULT_FILE` (see [The workspace](#the-workspace)); each
name given with `--sandbox-env NAME` (repeatable, when set); and the one
credential variable. Not `TMPDIR`, `XDG_*`, `SSH_AUTH_SOCK`, `DISPLAY`,
`WAYLAND_DISPLAY`, `DBUS_SESSION_BUS_ADDRESS`, `CLAUDE_CONFIG_DIR`,
`GOSPLAN_SANDBOX`, any `GOSPLAN_ATTEST*`, `INVOCATION_ID`.

The environment travels as the process environment, not as flags, so no
value (credential or `--sandbox-env`) appears in any argv, in
`/proc/<pid>/cmdline`, or in `<task>.<n>.argv.json`. Verify commands keep the
environment `gosplan verify` builds today, with `PATH` filtered by the same rule.

## Network

`--sandbox-net` (worker) and `--sandbox-verify-net` (verify commands):

| mode | effect |
|---|---|
| `pasta` | pasta with `--config-net --no-map-gw -t none -u none -T none -U none --quiet`, then an nftables ruleset loaded inside pasta's namespace, then bwrap. Host loopback, the gateway mapping, the host's own addresses and the deny list are unreachable; outbound internet and DNS work. |
| `none` | bwrap `--unshare-net`. |
| `host` | the host's network namespace. Only when given by name; prints `gosplan run: sandbox network host: the worker reaches every localhost service and abstract socket of this machine` on stderr and records it in the report notes. |
| `auto` | (worker default) `pasta` if the probe finds it usable, else **refuse**: `sandbox unavailable: net auto: <why pasta failed>; pass --sandbox-net none or host explicitly`. |
| `same` | (verify default) the worker's resolved mode. |

The extract profile always uses `none`. Mutation uses `--sandbox-verify-net`
(see the profile table), so `go test` there can fetch modules.

**Why `auto` never falls back to `host`.** In the host network namespace a
worker reaches every abstract unix socket (X11's `@/tmp/.X11-unix/X0` lets it
inject keystrokes into your desktop) and every localhost service: Firefox
remote debugging, editor MCP servers, homelab apps on `127.0.0.1`. So `host` is
only ever what you asked for by name.

**Inbound.** `-t none -u none` matter: pasta's inbound forwarding defaults to
`auto`, and a listener inside the worker was reachable from the host at
`127.0.0.1:<port>`, letting a worker squat ports your clients dial. With the
flags, nothing is forwarded in either direction.

**The ruleset** is written to `<run dir>/sandbox.nft` (0600):

```
table inet gosplan {
  chain out {
    type filter hook output priority 0; policy accept;
    oifname "lo" accept
    ip  daddr { <IPv4 resolvers> } meta l4proto { tcp, udp } th dport 53 accept   # omitted if none
    ip6 daddr { <IPv6 resolvers> } meta l4proto { tcp, udp } th dport 53 accept   # omitted if none
    ip  daddr { <IPv4 deny> } drop
    ip6 daddr { <IPv6 deny> } drop
  }
}
```

Resolvers are every `nameserver` line of your `/etc/resolv.conf`, both
families (a zone suffix `%eth0` is stripped). The built-in deny list is fixed:
IPv4 `0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16
172.16.0.0/12 192.0.0.0/24 192.168.0.0/16 198.18.0.0/15 224.0.0.0/4
240.0.0.0/4`; IPv6 `::1/128 fc00::/7 fe80::/10 ff00::/8`; NAT64
`64:ff9b::/96 64:ff9b:1::/48` (RFC 6052, 8215: they reach LAN IPv4 on NAT64
networks). Added to it: every address of your host's own interfaces **with its
own prefix length** (the on-link networks, both families; a LAN on a global
IPv6 /64 is otherwise reachable), read at run start, and each
`--sandbox-net-deny CIDR` (repeatable, IPv4 or IPv6). pasta NATs to your LAN
and your tailnet; this is what keeps a router admin page or a NAS from being one
`curl` away. The worker cannot change the rules: it has no capability over that
network namespace from inside bwrap's nested user namespace.

**A loopback resolver breaks `pasta` mode.** If any `nameserver` is a loopback
address (`127.0.0.0/8`, `::1`; systemd-resolved's `127.0.0.53`, dnsmasq), the
namespace's loopback is its own and DNS cannot work. The probe fails with
`host resolver <addr> is loopback`. Point `/etc/resolv.conf` at a real
resolver, or pass `--sandbox-net none` (workers then have no network, and
`claude` cannot reach the API: only for fake workers) or `host` by name.

**Verify's network.** `--sandbox-verify-net` defaults to `same`. Set it to
`none` to run gates with no network at all (a gate that fetches modules then
fails), or `pasta` while the worker uses `none`. Mutation uses the same mode.

## Limits

`--sandbox-memory-max SIZE` (systemd syntax, e.g. `3G`) and
`--sandbox-tasks-max N` have no default. When either is given, every sandboxed
launch of all four profiles is wrapped in `systemd-run --user --scope
--collect --quiet --unit gosplan-<run>-<task>-<attempt>[-<suffix>]
-p MemoryMax=<SIZE> -p TasksMax=<N> --` (only the properties given). A fork
bomb in a worker then hits `TasksMax` instead of taking down the machine.

Requirements: a systemd **user manager** you can reach: `XDG_RUNTIME_DIR` set
in the environment of `gosplan run` (and `DBUS_SESSION_BUS_ADDRESS` when your
session has one), and, for runs that must outlive your login (tmux over ssh,
cron), lingering enabled: `loginctl enable-linger $USER`. The launcher passes
those two variables to `systemd-run` only; bwrap unsets `XDG_RUNTIME_DIR`,
`DBUS_SESSION_BUS_ADDRESS` and `INVOCATION_ID` so none reaches the inside. If either flag
is given and the probe cannot start a scope, the run refuses to start.

The exception, for verify and mutation commands only: a name given with
`--sandbox-verify-env` (see
[Verify-only sockets and environment](#verify-only-sockets-and-environment))
is left out of that `--unsetenv` list and reaches the inside with gosplan's
value. So `--sandbox-verify-env DBUS_SESSION_BUS_ADDRESS` works together with
`--sandbox-memory-max`. Workers and the extract step never get it.

A **suggestion** for a 7.5 GB, 4-core box running three tasks at once, not a
default: `--sandbox-memory-max 2G --sandbox-tasks-max 512`, so that three
concurrent launches leave room for the orchestrator and the OS. Tune it from
what your gates need (a Go test binary link can take well over 1 GB).

## Verify and mutation

`gosplan run` writes `<run dir>/verify-profile.json` (0600) and passes it to
`gosplan verify --sandbox-profile FILE`. Without the flag `gosplan verify`
behaves as it always did. With it, what changes for the project's gate
commands (`nightrunner.toml` `[verify]`):

- **Each command gets its own fresh export and fresh home**, so nothing one
  command writes is seen by the next. The home is at its host path, so the
  `HOME` value the verifier sets stays valid.
- Locked and protected paths (`nightrunner.toml`, `RED.md`, the gate script,
  the tests) are mounted read-only inside the export, so a command cannot
  rewrite what a later one reads.
- No project object store: there is no `.git` in an export anyway.
- The network is `--sandbox-verify-net`.
- The view is the system roots, the `/etc` subset, the export, the home and
  your `--sandbox-ro/-rw` paths. A gate command that needs a toolchain under
  your home needs a `--sandbox-ro` for it. `nix shell nixpkgs#go -c ...` works
  if `nix` and the store are in view, but the command talks to the Nix daemon:
  see below.
- Output, timeout, process-group kill and exit codes are unchanged. Every
  command's processes are killed when it ends.

If the profile file is unreadable or invalid, or the sandbox cannot start
(bwrap exits before the command runs), the verify returns an infrastructure
error: never a gate pass and never a gate fail. The reconciler's existing
`--max-verify-errors` rule applies. The inner command writes one byte to an
inherited pipe (fd 3) before it execs `bash -c`; no byte means the sandbox did
not start, which is told apart from the command's own exit code.

**The Nix daemon.** A command that builds with Nix (`nix build`, `nix shell
nixpkgs#...` of something not yet in the store) needs the daemon socket.
Give it `--sandbox-rw /nix/var/nix/daemon-socket`. (A directory that contains
a socket is refused by the rules above unless the path *is* the socket, so if
your `gosplan` refuses the directory, name the socket itself:
`--sandbox-rw /nix/var/nix/daemon-socket/socket`.) **What it costs:** every
worker and verify command can then connect to the daemon. A fixed-output
derivation builds in the host network namespace, so it reaches your loopback
and LAN again; and for a `trusted-users` operator, store writes are
root-equivalent. Do this only when the gates cannot work without it, and prefer
a flake dev shell already in the store. The verify-only alternative is
`--sandbox-verify-socket /nix/var/nix/daemon-socket/socket`: the verify
commands (and mutation) reach the daemon, no worker does. See
[Verify-only sockets and environment](#verify-only-sockets-and-environment)
for what that still costs.

**The verify cache partition.** The verify cache's partition hashes two
binaries: the one that runs `gosplan verify` (`--gosplan-bin`, or `[env]
gosplan`; `gosplan_sha256`) and the shim the gate commands run under
(`shim_sha256`): the profile's shim, which is the running `gosplan run`
(with the sandbox off and `--verify-cache on`, the running binary, in which
merge and tip gate runs execute). Runs that differ in either binary never
share entries; runs with the same two binaries, PATH and profile do. A
shim that cannot be read turns the cache off for the run (`verify cache off:
verify cache: shim binary: ...`); a profile shim path that does not exist,
under which no launch can start, is replaced by the running binary. The
partition document's schema is `gosplan.verify-cache/v3`.

### Verify-only sockets and environment

Two flags give the verify sandbox what a gate needs without giving it to the
workers. Both need `--sandbox on` (with `--sandbox off`: `gosplan run:
--sandbox-verify-socket needs --sandbox on`, likewise
`--sandbox-verify-env`, exit 2).

**`--sandbox-verify-socket PATH`** (repeatable) binds the unix socket at PATH
read-write, at its host path, after the `--sandbox-ro/-rw` mounts. It is in
the verify profile (`verify-profile.json`): every verify command, every merge
and tip gate run, and preflight's base gates; and in the mutation profile,
before gremlins' config and output mounts. It is never in the worker or
extract profile, nor in the probe: a worker sees neither the socket nor its
directory. Typical sockets are the user bus (`/run/user/<uid>/bus`, for a
gate that starts `systemd-run --user` scopes) and the Nix daemon socket.

The decision refuses the run (`gosplan run: sandbox unavailable: <reason>`,
exit 2, nothing written) when PATH:

- is not absolute: `--sandbox-verify-socket <PATH>: not an absolute path`;
- is not, by `lstat`, a unix socket: a directory, a regular file, a missing
  path and a symlink (also one to a socket) all give
  `--sandbox-verify-socket <PATH>: not a unix socket`;
- is, contains or is inside the state directory, the spec directory, the
  project directory, the operator's Claude directory, the attest key or its
  directory: `--sandbox-verify-socket <PATH>: is, contains or is inside <what>`.

Nothing else refuses it: a socket under `/run`, `/run/user/<uid>`,
`$XDG_RUNTIME_DIR` or `/tmp` is accepted, which is the point of the flag.
`--sandbox-ro` and `--sandbox-rw` keep every refusal they have, for the same
path too: `--sandbox-ro /run/user/<uid>/bus` still fails with `is or is
inside /run`.

The socket is not checked again at each launch. If it vanishes after the run
started (the user manager restarted, the daemon stopped), bwrap cannot bind
it, the command does not start, and the verify is could-not-verify (an
infrastructure error, exit 2 of `gosplan verify`): never a pass, never a gate
failure, and never a command run without the socket.

**`--sandbox-verify-env NAME`** (repeatable) passes the variable NAME of
gosplan's environment to the verify and mutation commands. A name
`--sandbox-env` refuses is refused the same way: `--sandbox-verify-env "<NAME>"
is not a variable name` (empty, or containing `=` or a NUL). The profile
holds the name (`pass_env` in `verify-profile.json`), never the value: the
value is read from the environment of the process that runs the command
(`gosplan verify`, which inherits the orchestrator's environment, or the
orchestrator itself for gate runs and mutation) and travels in the command's
environment, never in a file or an argv. Unset or empty in gosplan's
environment, nothing is passed. With limits, a passed name is not unset
inside (see [Limits](#limits)). Workers and the extract step never get it.
The verify cache partition and the base-gate cache key hash the names, not
the values.

**The accepted risk.** A verify command that holds the user bus can start
units outside the sandbox (`systemd-run --user` runs as the operator, outside
every namespace), and one that holds the Nix daemon socket can ask the daemon
to build. Verify runs code a worker wrote, its tests included, so this is a
self-verify mode and not a boundary against an adversarial worker: workers
stay confined, but a test they write can reach the host when verify runs it.
It is narrower than `--sandbox off` only in that a worker's own session never
holds either socket.

### Base gates in the verify sandbox

With `--sandbox on`, preflight's base gates (the project's gates run once at
the base before any task) run inside the same verify profile the run's
verifies will use: the same extra mounts, verify sockets, verify env names,
verify net and limits, each command in its own export and home. A
`--dry-run --project` decides the sandbox for this and runs them the same
way, writing nothing under the state directory. The cached pass
(`<state>/preflight/base-gates-<key>.json`) is keyed on the sandbox mode and
the verify profile (scope unit and shim left out, the nft rules by their
content), so a pass recorded unsandboxed is never reused sandboxed, nor the
other way round, nor across two profiles. Every base-gate problem of a
sandboxed preflight ends with ` (in the verify sandbox)`, for example
`base gate test: exit 3 at base <sha> before any task ran (log: ...): ... in
nightrunner.toml (in the verify sandbox)`, followed by the
`--skip-base-gates` hint.

Mutation (gremlins, which runs the task's `go test`) is sandboxed in the
mutation profile: the tree read-write at its host path, gremlins' config
read-only and output directory read-write, an empty home at `/home/worker`
with `GOCACHE` and `GOPATH` under it, and the verify net mode. The gremlins
binary must be inside the view; otherwise mutation reports status `error`
(`gremlins <path> is not inside the sandbox view`). Mutation is advisory and
never affects a verdict.

## Flags

New `gosplan run` flags:

| flag | default | |
|---|---|---|
| `--sandbox on\|off` | `on` | when absent, `GOSPLAN_SANDBOX=on\|off` sets the default; any other value of it is an error (exit 2) |
| `--sandbox-bwrap PATH` | `bwrap` | |
| `--sandbox-ro PATH`, `--sandbox-rw PATH` | none | repeatable, see [the view](#sandbox-ro-and-sandbox-rw) |
| `--sandbox-env NAME` | none | repeatable; names an environment variable passed in when set |
| `--sandbox-verify-socket PATH` | none | repeatable; a unix socket bound read-write for verify and mutation commands only, see [Verify-only sockets and environment](#verify-only-sockets-and-environment) |
| `--sandbox-verify-env NAME` | none | repeatable; a variable passed to verify and mutation commands only, when set, see [Verify-only sockets and environment](#verify-only-sockets-and-environment) |
| `--sandbox-credential token\|none` | `token` | see [Credential](#credential) |
| `--sandbox-token-min-life DUR` | `30m` | policy; see [Credential](#credential) |
| `--sandbox-credential-recheck DUR` | `1m` | policy; how often a run parked on a short-lived credential re-reads the source |
| `--sandbox-net auto\|pasta\|none\|host` | `auto` | see [Network](#network) |
| `--sandbox-verify-net same\|pasta\|none\|host` | `same` | |
| `--sandbox-net-deny CIDR` | none | repeatable, IPv4 or IPv6 |
| `--sandbox-pasta PATH`, `--sandbox-nft PATH`, `--sandbox-systemd-run PATH` | `pasta`, `nft`, `systemd-run` | |
| `--sandbox-memory-max SIZE`, `--sandbox-tasks-max N` | unset | see [Limits](#limits) |
| `--sandbox-extract-timeout DUR` | the `--stall-timeout` value | |

`gosplan verify --sandbox-profile FILE` is set by `gosplan run`; you do not
normally pass it.

## The probe

With `--sandbox on`, before the state directory is created or opened and before
any worker starts, `gosplan run` checks in order:

1. bwrap resolves and runs `true` inside the view (user namespaces work);
2. the claude binary, resolved to an absolute path with symlinks evaluated, is
   inside the view (the worker argv uses that path);
3. `git` resolves inside the view;
4. the credential: for `token`, one of the three sources has a value (for the
   file source, it parses and `expiresAt` is in the future; an expired file
   token gets one refresher run before the probe refuses);
5. the network, for `pasta` (explicit, via `auto`, or for verify): pasta and
   nft resolve, no resolver is loopback, and
   `pasta ... -- sh -c 'nft -f RULES && exec bwrap ... true'` succeeds;
6. limits: if `--sandbox-memory-max` or `--sandbox-tasks-max` is given,
   `systemd-run --user --scope ... true` succeeds.

Any failure writes nothing (no `gosplan.db`, no run directory), launches
nothing, prints one line starting `gosplan run: sandbox unavailable: `
followed by the reason on stderr, and exits 2. There is no downgrade.

`gosplan run --spec S --project P --dry-run` with the sandbox on runs the
probe (next to the existing preflight; `--skip-preflight` skips both) and
prints the resolved profile: mounts, environment names, credential source, net
mode, deny list, limits. It touches nothing. `--dry-run` without `--project`
only validates the spec.

## Records

At run start `gosplan run` writes `<state>/runs/<run>/sandbox.json` (0600):

```json
{"schema":"gosplan.sandbox/v1","mode":"on","net":"pasta","verify_net":"pasta",
 "credential":"token","credential_source":"env:CLAUDE_CODE_OAUTH_TOKEN",
 "bwrap":"/abs/path","ro":["..."],"rw":["..."],"env":["NAME"],
 "net_deny":["..."],"memory_max":"","tasks_max":"",
 "verify_sockets":["/run/user/1000/bus"],"verify_env":["NAME"]}
```

`verify_sockets` are the `--sandbox-verify-socket` paths and `verify_env` the
`--sandbox-verify-env` names (never a value), `[]` when none.

`credential_source` is the source of the first launch and is rewritten when a
later launch uses another source. It holds names, never values.

- **Report.** `report.json` and `gosplan status --json` carry a `sandbox`
  object with `mode`, `net`, `verify_net`, `credential` and
  `credential_source`. The human `gosplan status` shows one line:
  `sandbox: on (net pasta, verify net pasta, credential env:CLAUDE_CODE_OAUTH_TOKEN)`
  or `sandbox: off`.
- **Resume** (`--run ID`) reads the file. Resuming with a different mode than
  the run started with is refused (exit 2, the message names both modes). The
  other fields come from the resuming invocation's flags and the file is
  rewritten. A run directory without the file (a run from before the sandbox)
  resumes as `off`. `--continue` and `--on-run` start a new run and follow the
  new run's flags.

## Kernel surface: `sandbox-exec`

Kernel keyrings are not namespaced by bwrap: your session keyring and
`_uid.<uid>` user keyring are visible, and were writable, inside. So the
innermost process bwrap starts is always `gosplan sandbox-exec -- <inner argv>`
(the running `gosplan` binary, bound read-only at its host path). It joins a
new anonymous session keyring, sets `PR_SET_NO_NEW_PRIVS`, installs a seccomp
filter that returns `EPERM` for `keyctl`, `add_key` and `request_key` (and
kills the process on any other architecture than the build's), then `execve`s
the inner argv with its environment unchanged. Any failure exits 125 with one
line on stderr before the exec. The filter and `no_new_privs` are inherited by
every descendant. There is no other seccomp filtering.

## Troubleshooting

Every probe failure is one `gosplan run: sandbox unavailable: <reason>` line.

- **User namespaces off** (bwrap fails inside the view: `Operation not
  permitted`, `No permissions to create new namespace`). Enable unprivileged
  user namespaces: check `sysctl user.max_user_namespaces` is above 0, and
  on kernels that have it `kernel.unprivileged_userns_clone` is 1 (Debian
  family and some others) and no LSM policy (for example AppArmor's
  `kernel.apparmor_restrict_unprivileged_userns`) blocks bwrap.
- **claude outside the view.** The resolved path of `claude` must be under a
  system root or a `--sandbox-ro/-rw` path. Arch's `/usr/bin/claude` is a
  script that execs `/opt/claude-code/bin/claude`; `/opt` is in the view, so
  it works. A `claude` in `~/.local/bin` or `~/.npm-global` is not: pass
  `--sandbox-ro` for its install directory (its whole tree, not only `bin`),
  or install it system-wide, or on NixOS use the flake's pinned one.
- **git outside the view.** Same rule: `git` must resolve under the view.
- **pasta or nft missing** (`pasta` or `nft` not found). On NixOS run
  gosplan inside `nix shell nixpkgs#bubblewrap nixpkgs#passt nixpkgs#nftables`
  or use the flake's wrapper, which puts them on `PATH`. On Arch,
  `pacman -S passt nftables bubblewrap`. Or give paths with `--sandbox-bwrap`,
  `--sandbox-pasta`, `--sandbox-nft`. If you cannot have them, name the
  trade-off: `--sandbox-net none` (no network for the worker) or `host`.
- **Loopback resolver:** `host resolver <addr> is loopback`: see Network above.
- **No systemd user scope** (with `--sandbox-memory-max` or
  `--sandbox-tasks-max`): `XDG_RUNTIME_DIR` unset (you are in `su`, `sudo`, a
  container, or a cron job), no user manager running, or no delegation.
  Log in properly, `loginctl enable-linger $USER`, or drop the flags.
- **Expired token:** `sandbox credential: access token expires at <time>; run
  "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN`. Do the one-time
  setup above; it removes this class of failure.
- **A symlinked `/etc` entry is missing inside** (for example
  `/etc/resolv.conf` does not exist in the worker's view): its host target is
  outside the view and is a socket, fifo or device, or a directory with a
  unix socket below it (or one gosplan cannot fully read), so it is left out
  on purpose. `readlink -f /etc/<entry>` on the host shows the target. Point
  the entry at a regular file, or give what the worker needs with
  `--sandbox-ro`.
- **A `--sandbox-ro/-rw` path is refused**: the message names the rule
  (state dir, socket below it, on `PATH`, ...). Narrow the path.

## Still open

The sandbox does not protect against, on purpose:

- **A kernel or user-namespace escape.** Rootless bwrap is as strong as the
  kernel's unprivileged user namespaces. The `Backend` seam leaves room for a
  separate-uid backend.
- **The credential.** It is readable by the model's own commands inside the
  sandbox (see [Credential](#credential)). Claude's own nested sandbox as a
  second fence is a later operation.
- **Exfiltration over the allowed internet.** There is no domain allowlist
  proxy.
- **Disk exhaustion through the workspace.** There is no quota; under
  `--disk-soft-floor` the run starts nothing new and waits (a `disk` park),
  and under `--min-free-disk` it halts.
- **Reading every object of the project's object store.** It is bound
  read-only so the alternate resolves; pack indexes make every object
  enumerable, including other tasks' commits, stashes and unreachable
  objects. A per-run store of base-reachable objects is a later operation.
- **A `--sandbox-ro`/`--sandbox-rw` path you chose to expose.** Read-only does
  **not** stop connecting to a unix socket under it. A directory that contains
  a socket is refused, and a path that *is* a socket (the Nix daemon socket,
  say) is exposed only when named exactly, with the consequences under
  [Verify and mutation](#verify-and-mutation).
- **The kernel, beyond the keyring calls.** No other seccomp filtering; a
  kernel bug reachable from an unprivileged user namespace is out of scope.
- **`--sandbox off` and `--sandbox-net host` runs.** Everything in
  [trust-until-d7.md](trust-until-d7.md); for `host`, also every localhost
  service and abstract socket.
- **What the verifier is for.** A worker that passes the gates dishonestly
  inside its own scope.
