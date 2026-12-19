#!/usr/bin/env /bin/sh
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later

# A non-root runtime user already has its final UID and groups.
runtime_uid=$(id -u) || exit 1
if [ "$runtime_uid" != "0" ]; then
  if [ "$#" -eq 0 ]; then
    echo "entrypoint: missing command" >&2
    exit 1
  fi
  exec "$@"
fi

# Check if both DOCKER_GID is not -1. This indicates the desire for a docker group
if [ "$DOCKER_GID" != "-1" ]; then
  if ! getent group docker >/dev/null; then
    echo "Creating docker group with GID ${DOCKER_GID}"
    groupadd -o -g "$DOCKER_GID" docker
    usermod -a -G docker dagu
  fi 

  echo "Changing docker group GID to ${DOCKER_GID}"
  groupmod -o -g "$DOCKER_GID" docker
fi

CURRENT_UID=$(id -u dagu 2>/dev/null || echo -1)
CURRENT_GID=$(getent group dagu | cut -d: -f3 2>/dev/null || echo -1)

if [ "$CURRENT_UID" != "$PUID" ] || [ "$CURRENT_GID" != "$PGID" ]; then
    groupmod -o -g "$PGID" dagu
    usermod -o -u "$PUID" dagu
fi

mkdir -p ${DAGU_HOME:-/var/lib/dagu}

# If DAGU_HOME is not set, try to guess if the legacy /home directory is being
# used. If so set the HOME to /home/dagu. Otherwise force the /var/lib/dagu directory
# as DAGU_HOME
if [ -z "$DAGU_HOME" ]; then
  # For ease of use set DAGU_HOME to /var/lib/dagu so all data is located in a
  # single directory following FHS conventions
  export DAGU_HOME=/var/lib/dagu
fi

# Docker creates a missing bind-mount source as an empty directory owned by
# root, which the dagu user cannot write to. Hand only such a directory over.
if [ "$(stat -c %u "$DAGU_HOME")" = "0" ] && [ -z "$(ls -A "$DAGU_HOME")" ]; then
  chown "${PUID}:${PGID}" "$DAGU_HOME"
fi

# Run all scripts in /etc/custom-init.d. It assumes that all scripts are
# executable
if [ -d /etc/custom-init.d ]; then
  for f in /etc/custom-init.d/*; do
    if [ -x "$f" ]; then
      echo "Running $f"
      $f
    fi
  done
fi

# If DOCKER_GID is not -1 set RUN_GID to DOCKER_GID otherwise set to PGID
if [ "$DOCKER_GID" != "-1" ]; then
  RUN_GID=$DOCKER_GID
else
  RUN_GID=$PGID
fi

# Run the command as the dagu user and optionally the docker group.
# -E preserves env vars (DAGU_HOME, etc.); -H overrides HOME to the target user's
# home directory so that ~ expands correctly (see #1698).
exec sudo -E -H -n -u "#${PUID}" -g "#${RUN_GID}" -- "$@"
