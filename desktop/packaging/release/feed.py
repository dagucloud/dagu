#!/usr/bin/env python3
# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

"""Builds the updater manifest of a release and orders versions on the feed
(RFC 033 §Updates).

  feed.py manifest VERSION CHANNELS PLATFORMS_DIR
      Prints the manifest of VERSION: CHANNELS is a comma-separated list,
      and each JSON file in PLATFORMS_DIR maps updater targets to a payload's
      url, signature and sha256.

  feed.py newer VERSION [MANIFEST]
      Exits 0 when VERSION is newer than the version of MANIFEST, or when
      MANIFEST is not given or does not exist, and 1 otherwise.
"""

import json
import re
import sys
from datetime import datetime, timezone
from pathlib import Path

SEMVER = re.compile(r"^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$")


def precedence(version):
    """Returns a key that orders versions by SemVer precedence."""
    match = SEMVER.match(version)
    if not match:
        sys.exit(f"not a semantic version: {version}")
    core = tuple(int(part) for part in match.group(1, 2, 3))
    pre = match.group(4)
    if pre is None:
        # A release ranks above each of its prereleases.
        return core, (1,)
    identifiers = tuple(
        (0, int(part), "") if part.isdigit() else (1, 0, part) for part in pre.split(".")
    )
    return core, (0, identifiers)


def manifest(version, channels, platforms_dir):
    platforms = {}
    for path in sorted(Path(platforms_dir).glob("*.json")):
        for target, entry in json.loads(path.read_text()).items():
            if target in platforms:
                sys.exit(f"two payloads for {target}")
            platforms[target] = entry
    if not platforms:
        sys.exit(f"no payloads in {platforms_dir}")
    return {
        "version": version,
        "pub_date": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "channels": [channel for channel in channels.split(",") if channel],
        "platforms": platforms,
    }


def newer(version, manifest_path=None):
    if manifest_path is None or not Path(manifest_path).is_file():
        return True
    current = json.loads(Path(manifest_path).read_text())["version"]
    return precedence(version) > precedence(current)


def main(args):
    if args[:1] == ["manifest"] and len(args) == 4:
        print(json.dumps(manifest(*args[1:]), indent=2))
        return 0
    if args[:1] == ["newer"] and len(args) in (2, 3):
        return 0 if newer(*args[1:]) else 1
    sys.exit(__doc__)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
