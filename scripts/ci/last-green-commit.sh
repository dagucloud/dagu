#!/usr/bin/env bash
# Copyright The Dagu Authors
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Prints the commit of the newest successful run of this workflow for a push to
# this branch, or nothing when none is found.
#
# A push run compares its commit with this one to find the changes to test.
# The commit before the push is not enough: a newer push replaces a run that
# still waits, whose changes no run would then test.
#
# Needs GH_TOKEN with the actions: read permission.
set -euo pipefail

workflow="${GITHUB_WORKFLOW_REF%%@*}"
gh api --method GET "repos/${GITHUB_REPOSITORY}/actions/workflows/${workflow##*/}/runs" \
  -f branch="${GITHUB_REF_NAME}" -f event=push -f status=success -F per_page=1 \
  --jq '.workflow_runs[0].head_sha // empty'
