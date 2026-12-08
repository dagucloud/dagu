#!/bin/sh
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

# Sets the version of Dagu Desktop in Cargo.toml and Cargo.lock, which the
# app and its bundles take their version from. Runs from desktop/.
#
#   set-version.sh <version>
set -eu

version=${1:?usage: set-version.sh <version>}
sed -i.bak "s/^version = \".*\"$/version = \"$version\"/" src-tauri/Cargo.toml
# The package's entry in the lockfile is the line after its name.
sed -i.bak "/^name = \"dagu-desktop\"$/{n;s/^version = \".*\"$/version = \"$version\"/;}" src-tauri/Cargo.lock
rm src-tauri/Cargo.toml.bak src-tauri/Cargo.lock.bak
grep -q "^version = \"$version\"$" src-tauri/Cargo.toml
