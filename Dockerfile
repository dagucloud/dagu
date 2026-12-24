# syntax=docker/dockerfile:1.4
# Stage 1: UI Builder
FROM --platform=$BUILDPLATFORM node:26-alpine AS ui-builder
ENV PNPM_HOME="/pnpm"
ENV PATH="$PNPM_HOME:$PATH"
RUN rm -f /usr/local/bin/yarn /usr/local/bin/yarnpkg && \
    npm install -g corepack@latest && corepack enable

WORKDIR /app
COPY ui/package.json ui/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY ui/ ./
RUN pnpm build
# The third-party notices of dagu take their web UI part from the UI's
# dependencies.
COPY scripts/notices/ /notices/
RUN apk add --no-cache jq && sh /notices/generate.sh ui . /notices/web-ui.txt

# Stage 2: Go Builder
FROM --platform=$TARGETPLATFORM golang:1.27.5 AS go-builder
ARG LDFLAGS
ARG TARGETOS
ARG TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui-builder /app/dist/ ./internal/service/frontend/assets/
# On the CPU architectures that sandboxes run on, the programs of sandboxes
# go beside dagu, whose build pins their digests (Spec 117, "Hosts").
RUN set -eu; \
    pins=; \
    mkdir -p ./out ./bin; \
    case "$TARGETARCH" in \
    amd64|arm64) \
      sh scripts/packaging/sandbox-programs.sh /tmp/sandbox "linux_$TARGETARCH"; \
      pins=$(cat "/tmp/sandbox/linux_$TARGETARCH/ldflags"); \
      mv "/tmp/sandbox/linux_$TARGETARCH/dagu-sandbox" ./out/ ;; \
    esac; \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -ldflags="${LDFLAGS} ${pins}" -o ./out/dagu ./cmd
COPY --from=ui-builder /notices/web-ui.txt /tmp/web-ui-notices.txt
RUN sh scripts/notices/generate.sh dagu ./out/dagu /tmp/web-ui-notices.txt ./bin/THIRD-PARTY-NOTICES.txt

# Stage 3: Dagu
FROM --platform=$TARGETPLATFORM ubuntu:26.04 AS dagu

ARG USER="dagu"
ARG USER_UID=1000
ARG USER_GID=$USER_UID
ARG DAGU_HOME="/var/lib/dagu"

# WORKAROUND — Ubuntu 24.04 switched repo signatures to Ed25519.
# Older base images ship an outdated ubuntu-keyring that cannot verify
# these signatures, causing “invalid signature” errors on apt update.
# Temporarily disable signature checking just long enough to install the
# new keyring, then re-enable normal verification for everything else.
# Package downloads run without retries until apt is upgraded below:
# unpatched apt can install a tampered package when it retries a download
# (CVE-2026-109518).
RUN set -eux; \
    for attempt in 1 2 3 4 5; do \
      rm -rf /var/lib/apt/lists/*; \
      apt-get update -o Acquire::Retries=5 \
                     -o Acquire::AllowInsecureRepositories=true \
                     -o Acquire::AllowDowngradeToInsecureRepositories=true && \
      apt-cache show ubuntu-keyring >/dev/null && \
      apt-cache show ca-certificates >/dev/null && \
      DEBIAN_FRONTEND=noninteractive \
        apt-get -o Acquire::Retries=0 install -y --no-install-recommends \
        ubuntu-keyring ca-certificates && break; \
      if [ "$attempt" = 5 ]; then exit 1; fi; \
      apt-get clean; \
      sleep $((attempt * 10)); \
    done; \
    apt-get clean && rm -rf /var/lib/apt/lists/*

# Install common tools. The upgrade picks up security fixes released after
# the base image was published, including apt, so later installs can retry.
ENV DEBIAN_FRONTEND=noninteractive
RUN set -eux; \
    for attempt in 1 2 3 4 5; do \
      rm -rf /var/lib/apt/lists/*; \
      apt-get update -o Acquire::Retries=5 \
                     -o APT::Update::Error-Mode=any && \
      apt-get -o Acquire::Retries=0 upgrade -y && \
      apt-get -o Acquire::Retries=5 install -y \
      sudo \
      tini \
      tzdata \
      curl \
      git \
      jq \
      openssh-client \
      unzip \
      && break; \
      if [ "$attempt" = 5 ]; then exit 1; fi; \
      apt-get clean; \
      sleep $((attempt * 10)); \
    done; \
    apt-get clean && rm -rf /var/lib/apt/lists/*; \
    ln -sf /usr/bin/tini /usr/local/bin/tini

COPY --from=go-builder /app/out/ /usr/local/bin/
COPY --from=go-builder /app/bin/THIRD-PARTY-NOTICES.txt /usr/share/doc/dagu/
COPY ./entrypoint.sh /entrypoint.sh

RUN set -eux; \
    # Try to create group with specified GID, fallback if GID in use
    (groupadd -g "${USER_GID}" "${USER}" || groupadd "${USER}") && \
    # Try to create user with specified UID, fallback if UID in use
    (useradd -m -d /home/${USER} \
              -u "${USER_UID}" \
              -g "$(getent group "${USER}" | cut -d: -f3)" \
              -s /bin/bash \
              "${USER}" \
    || useradd -m -d /home/${USER} \
               -g "$(getent group "${USER}" | cut -d: -f3)" \
               -s /bin/bash \
               "${USER}") && \
    chmod +x /entrypoint.sh

# Create user and set permissions. The original sudo replaces sudo-rs,
# which ignores the -E that entrypoint.sh relies on to keep DAGU_* settings.
RUN set -eux; \
    update-alternatives --set sudo /usr/bin/sudo.ws && \
    echo 'dagu ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/99-dagu && \
    chmod 0440 /etc/sudoers.d/99-dagu && \
    visudo -cf /etc/sudoers.d/99-dagu

# Delete the default ubuntu user if it exists
RUN userdel -f ubuntu || true

# The base image ships Canonical's pebble service manager, which Dagu does
# not use. No package owns it, so apt upgrades never patch its Go runtime.
RUN rm -rf /usr/bin/pebble /var/lib/pebble

# Create the DAGU_HOME directory and set permissions
RUN mkdir -p "${DAGU_HOME}" && \
    chown "${USER_UID}:${USER_GID}" "${DAGU_HOME}" && \
    chmod 755 "${DAGU_HOME}"

WORKDIR /home/${USER}
ENV DAGU_HOST=0.0.0.0
ENV DAGU_PORT=8080
ENV DAGU_HOME=${DAGU_HOME}
ENV DAGU_TZ="Etc/UTC"
ENV PUID=${USER_UID}
ENV PGID=${USER_GID}
ENV DOCKER_GID=-1
ENV DEBIAN_FRONTEND=noninteractive
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/tini", "-g", "--", "/entrypoint.sh"]
CMD ["dagu", "start-all"]

# Stage 4: Dagu on a virtual display, for computer steps. Built with
# --target desktop.
FROM dagu AS desktop
RUN set -eux; \
    for attempt in 1 2 3 4 5; do \
      rm -rf /var/lib/apt/lists/*; \
      apt-get update -o Acquire::Retries=5 \
                     -o APT::Update::Error-Mode=any && \
      apt-get -o Acquire::Retries=5 install -y --no-install-recommends \
      at-spi2-core \
      dbus-daemon \
      dbus-session-bus-common \
      fonts-dejavu-core \
      fonts-noto-cjk \
      openbox \
      xvfb && break; \
      if [ "$attempt" = 5 ]; then exit 1; fi; \
      apt-get clean; \
      sleep $((attempt * 10)); \
    done; \
    apt-get clean && rm -rf /var/lib/apt/lists/*; \
    install -d -m 1777 /tmp/.X11-unix
COPY deploy/docker/desktop/dagu-desktop.sh /usr/local/bin/dagu-desktop
# A display takes one computer step at a time, so a worker takes one run.
ENV DAGU_WORKER_LABELS=desktop=true
ENV DAGU_WORKER_MAX_ACTIVE_RUNS=1
ENV DAGU_WORKER_SHARE_SCREEN=true
ENTRYPOINT ["/usr/local/bin/tini", "-g", "--", "/entrypoint.sh", "dagu-desktop"]
CMD ["dagu", "worker"]

# The last stage is what a build without --target makes.
FROM dagu
