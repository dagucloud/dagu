# Copyright (C) 2026 Yota Hamada
# SPDX-License-Identifier: GPL-3.0-or-later

"""Prints, as JSON, the launch requirement (LWCR) that Background Task
Management keeps for the launchd agent with the label given, read from its
database on standard input. launchd starts only code that meets it: for a
Developer ID build it names the signing identifier and the team, for an ad
hoc build the code hashes.

    launch-requirement.py <label> < BackgroundItems-v<n>.btm
"""

import json
import plistlib
import sys

# The type of a launchd agent among the items of Background Task Management.
AGENT = 8
# DER tags of the requirement: a dictionary of key and value pairs, a
# string, and an integer; constructed values nest, and others print as
# hexadecimal.
DICTIONARY = 0xB0
STRING = 0x0C
INTEGER = 0x02
CONSTRUCTED = 0x20


def decode(data):
    """Returns the values that the DER in data encodes, in order."""
    values = []
    while data:
        tag, size, start = data[0], data[1], 2
        if size & 0x80:
            start += size & 0x7F
            size = int.from_bytes(data[2:start], "big")
        body, data = data[start : start + size], data[start + size :]
        if tag == DICTIONARY:
            values.append(dict(decode(body)))
        elif tag & CONSTRUCTED:
            values.append(decode(body))
        elif tag == STRING:
            values.append(body.decode())
        elif tag == INTEGER:
            values.append(int.from_bytes(body, "big", signed=True))
        else:
            values.append(body.hex())
    return values


def main():
    label = sys.argv[1]
    # A pipe cannot seek, as plistlib.load does.
    objects = plistlib.loads(sys.stdin.buffer.read())["$objects"]

    def resolve(value):
        return objects[value.data] if isinstance(value, plistlib.UID) else value

    for item in objects:
        if not isinstance(item, dict) or item.get("type") != AGENT:
            continue
        if resolve(item.get("identifier")) != f"{AGENT}.{label}":
            continue
        # The requirement is a version and a dictionary whose reqs entry
        # holds the constraints.
        version_and_body = decode(resolve(item["lightweightRequirement"]))[0]
        body = next(value for value in version_and_body if isinstance(value, dict))
        print(json.dumps(body["reqs"], sort_keys=True))


main()
