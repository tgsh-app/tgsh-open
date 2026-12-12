#!/usr/bin/env python3
"""Copy an archive scope to a local SQLite knowledge base and resume on rerun."""

import argparse
from contextlib import closing
import hashlib
import json
from pathlib import Path
import sqlite3
import subprocess


def consume(args):
    def archive(command, *options):
        return subprocess.check_output(
            [args.binary, "archive", command, "--db", str(args.archive), *options]
        )

    def reopen(row, scope):
        key = row["key"]
        result = json.loads(
            archive("context", "--observation", key, "--before", "0", "--after", "0")
        )
        identity = "dialog_id" if args.dialog else "channel_id"
        target = result["target"]
        (original,) = target["observations"]
        if (
            str(result[identity]) != scope[identity]
            or str(target["id"]) != row["message_id"]
            or any(row[field] != value for field, value in original.items())
        ):
            raise ValueError(f"Exact context differs for {key}")

        attachment = row.get("attachment", {})
        if attachment.get("status") != "stored":
            return None
        payload = archive("extract", "--observation", key)
        checksum = hashlib.sha256(payload).hexdigest()
        if checksum != attachment["sha256"]:
            raise ValueError(f"Attachment SHA-256 differs for {key}")
        return checksum, payload

    if args.dialog:
        scope_flags = ["--dialog", args.dialog]
    else:
        scope_flags = ["--channel", args.channel]
        scope_flags += ["--owner", args.owner] if args.owner else ["--unattributed"]
    if not args.archive.is_file():
        raise ValueError("The archive must exist")
    if args.state.exists() and args.state.samefile(args.archive):
        raise ValueError("Use a separate SQLite file for consumer state")

    added = 0
    with closing(sqlite3.connect(args.state)) as state:
        state.executescript("""
            CREATE TABLE IF NOT EXISTS checkpoint (
                id INTEGER PRIMARY KEY CHECK (id = 1), cursor TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS observations (
                key TEXT PRIMARY KEY NOT NULL, observation_json TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS files (
                sha256 TEXT PRIMARY KEY NOT NULL, payload BLOB NOT NULL
            );
        """)
        while True:
            with state:
                # Serialize readers of this checkpoint while applying one page.
                state.execute("BEGIN IMMEDIATE")
                saved = state.execute("SELECT cursor FROM checkpoint WHERE id = 1").fetchone()
                options = [*scope_flags, "--limit", str(args.limit)]
                if saved:
                    options += ["--cursor", saved[0]]
                elif args.bootstrap:
                    options += ["--bootstrap"]
                page = json.loads(archive("export-incremental", *options))
                if (page["format"], page["version"]) != ("tgsh-open.archive-incremental", 1):
                    raise ValueError("Unsupported incremental export version")

                for row in page["observations"]:
                    file = reopen(row, page["scope"])
                    if file is not None:
                        state.execute(
                            "INSERT INTO files VALUES (?, ?) ON CONFLICT(sha256) DO NOTHING",
                            file,
                        )
                    inserted = state.execute(
                        "INSERT INTO observations VALUES (?, ?) ON CONFLICT(key) DO NOTHING",
                        (row["key"], json.dumps(row, ensure_ascii=False)),
                    )
                    added += inserted.rowcount
                state.execute(
                    "INSERT INTO checkpoint VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET cursor = excluded.cursor",
                    (page["next_cursor"],),
                )
            if not page["has_more"]:
                return added


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", help="path to the tgsh-open binary")
    parser.add_argument("archive", type=Path, help="existing tgsh-open SQLite archive")
    parser.add_argument("state", type=Path, help="consumer SQLite file, one per scope")
    peer = parser.add_mutually_exclusive_group(required=True)
    peer.add_argument("--channel", help="signed archive channel or group ID")
    peer.add_argument("--dialog", help="private dialog ID user:OWNER:PEER")
    attribution = parser.add_mutually_exclusive_group()
    attribution.add_argument("--owner", help="verified owner ID for --channel")
    attribution.add_argument("--unattributed", action="store_true", help="channel scope without an owner")
    parser.add_argument("--limit", type=int, default=100, help="observations per page")
    parser.add_argument("--bootstrap", action="store_true", help="permit an offline archive upgrade on the first read")
    args = parser.parse_args()
    if args.channel and not (args.owner or args.unattributed):
        parser.error("--channel requires --owner or --unattributed")
    if args.dialog and (args.owner or args.unattributed):
        parser.error("--dialog already specifies the owner")
    print(json.dumps({"observations_added": consume(args)}))


if __name__ == "__main__":
    main()
