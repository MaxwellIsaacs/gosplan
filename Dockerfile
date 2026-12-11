# syntax=docker/dockerfile:1
#
# gosplan in a container. Linux hosts only: the worker sandbox (bubblewrap
# and pasta) runs on the host kernel's user namespaces. Without the run flags
# in docs/docker.md the sandbox cannot start, and gosplan refuses to run
# rather than run workers unsandboxed.
#
#   docker build -t gosplan .
#   docker run --rm --cap-drop ALL --device /dev/net/tun \
#     --security-opt seccomp=docker/seccomp-gosplan.json \
#     --security-opt systempaths=unconfined \
#     --security-opt apparmor=unconfined \
#     gosplan gosplan-demo
#
# apparmor=unconfined turns off Docker's AppArmor profile for the container
# (harmless on hosts without AppArmor); docker/apparmor-gosplan is a narrower,
# still untested replacement. With apparmor=unconfined, Ubuntu 23.10 and
# later also need a host sysctl changed. Both: docs/docker.md, "AppArmor".

ARG GO_IMAGE=golang:1.26
ARG NODE_IMAGE=node:22-slim
ARG RUNTIME_IMAGE=ubuntu:24.04

# --- gosplan, and the conformance fake claude the tamper demo uses ---------
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY conformance ./conformance
ARG VERSION=0.2.0-docker
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
        -o /out/gosplan ./cmd/gosplan \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
        -o /out/fakeclaude ./conformance/fakeclaude

# --- the claude worker: Claude Code's native binary, pinned ----------------
# The npm package's postinstall puts the platform's native binary in place;
# only that one file goes into the image (no Node at run time).
FROM ${NODE_IMAGE} AS claude
ARG CLAUDE_CODE_VERSION=2.1.332
RUN npm install -g --prefix /opt/claude-code "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && cp "$(readlink -f /opt/claude-code/bin/claude)" /claude \
 && /claude --version

# --- runtime ----------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
# bubblewrap: the worker sandbox. passt (pasta) and nftables: its default
# network mode. git: gosplan and the workers. sqlite3: the tamper demo only.
# tini: PID 1, reaps what the orchestrator does not.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
        bubblewrap ca-certificates git nftables passt sqlite3 tini \
 && rm -rf /var/lib/apt/lists/*

# One unprivileged user. bwrap is not setuid here: it uses user namespaces,
# which is what the run flags in docs/docker.md allow. uid 1000 replaces the
# base image's "ubuntu" user.
RUN (userdel -r ubuntu 2>/dev/null || true) \
 && useradd --create-home --uid 1000 --shell /bin/bash gosplan \
 && find / -xdev -type f -perm /6000 -exec chmod a-s {} +
# No setuid or setgid binaries (su, passwd, mount, ...): nothing in the image
# can regain privilege. That is the job --security-opt no-new-privileges would
# do, which this image cannot use: it stops bwrap from mapping its uid inside
# pasta's user namespace (docs/docker.md).

# Everything the sandbox must see lives under /usr: a system root, read-only
# inside every worker's view (docs/sandbox.md, "Filesystem view").
COPY --from=build /out/gosplan /usr/local/bin/gosplan
COPY --from=build /out/fakeclaude /usr/local/libexec/gosplan/fakeclaude
COPY --from=claude /claude /usr/local/bin/claude
COPY scripts/demo-tamper.sh /usr/local/share/gosplan/demo-tamper.sh
COPY --chmod=0755 docker/gosplan-demo /usr/local/bin/gosplan-demo

ENV GOSPLAN_DEMO_BIN=/usr/local/bin/gosplan \
    GOSPLAN_DEMO_FAKECLAUDE=/usr/local/libexec/gosplan/fakeclaude \
    DISABLE_AUTOUPDATER=1

USER gosplan
WORKDIR /home/gosplan
# State defaults to $XDG_STATE_HOME/gosplan/<project>-<hash>, so a volume
# here keeps run records across containers.
RUN mkdir -p /home/gosplan/.local/state/gosplan
ENTRYPOINT ["tini", "--"]
CMD ["gosplan", "version"]
