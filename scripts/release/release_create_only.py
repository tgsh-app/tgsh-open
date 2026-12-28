#!/usr/bin/env python3
"""Git pre-push hook for atomic creation of the approved public refs."""

import json
import os
import sys


def main():
    remaining = json.loads(os.environ["TGSH_RELEASE_NEW_REFS"])
    for row in sys.stdin:
        _, new_oid, ref, old_oid = row.split()
        if old_oid != "0" * len(new_oid) or remaining.pop(ref, None) != new_oid:
            return 1
    return int(bool(remaining))


if __name__ == "__main__":
    try:
        status = main()
    except (KeyError, ValueError):
        status = 1
    if status:
        print("Push refused: expected only creation of the approved refs.", file=sys.stderr)
    sys.exit(status)
