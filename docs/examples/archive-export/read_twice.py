"""Read an archive twice, reopen one stored observation, and print its key."""

import hashlib
import json
import subprocess
import sys


def main(binary, db, channel, first_day, last_day, timezone):
    def archive(command, *args):
        return subprocess.check_output([binary, "archive", command, "--db", db, *args])

    window = ("--channel", channel, "--from", first_day, "--to", last_day, "--timezone", timezone)
    first = archive("export", *window)
    if first != archive("export", *window):
        raise SystemExit("Repeated exports differ")
    report = json.loads(first)
    if (report["format"], report["version"]) != ("tgsh-open.archive-export", 1):
        raise SystemExit("Unsupported archive export format")

    stored = (row for row in report["observations"] if row.get("attachment", {}).get("status") == "stored")
    row = next(stored, None)
    if row is None:
        raise SystemExit("Select a window with a stored attachment")
    key = row["key"]
    context = json.loads(archive("context", "--observation", key, "--before", "0", "--after", "0"))
    target = context["target"]
    (original,) = target["observations"]
    if (
        str(context["channel_id"]) != row["channel_id"]
        or str(target["id"]) != row["message_id"]
        or any(row[field] != value for field, value in original.items())
    ):
        raise SystemExit("Reopened observation differs from the export")
    payload = archive("extract", "--observation", key)
    if hashlib.sha256(payload).hexdigest() != row["attachment"]["sha256"]:
        raise SystemExit("Attachment hash does not match")
    print(key)


if __name__ == "__main__":
    if len(sys.argv) != 7:
        raise SystemExit("Usage\n  read_twice.py TGSH_OPEN DB CHANNEL FROM TO TIMEZONE")
    main(*sys.argv[1:])
