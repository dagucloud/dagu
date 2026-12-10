#!/usr/bin/env bash
# Installs a pinned Trivy and adds it to the PATH of later workflow steps.
#
# Release assets can be replaced, so the bytes are pinned, and the download
# retries because one failed attempt would otherwise fail the job. Bump
# TRIVY_VERSION and TRIVY_SHA256 together.
set -euo pipefail

TRIVY_VERSION=0.69.3
TRIVY_SHA256=1816b632dfe529869c740c0913e36bd1629cb7688bd5634f4a858c1d57c88b75

dir="${RUNNER_TEMP}/trivy"
archive="${dir}/trivy.tar.gz"
mkdir -p "$dir"
curl --fail --silent --show-error --location \
  --retry 5 --retry-all-errors \
  --connect-timeout 30 --max-time 120 \
  --output "$archive" \
  "https://github.com/aquasecurity/trivy/releases/download/v${TRIVY_VERSION}/trivy_${TRIVY_VERSION}_Linux-64bit.tar.gz"
echo "${TRIVY_SHA256}  ${archive}" | sha256sum --check -
tar -xzf "$archive" -C "$dir" trivy
echo "$dir" >> "$GITHUB_PATH"
