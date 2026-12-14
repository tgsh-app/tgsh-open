#!/usr/bin/env python3
"""Measure offline output from a prebuilt binary using only fictional fixtures."""

import argparse
import json
from pathlib import Path
import sqlite3
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path, help="already built tgsh-open binary")
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)

    with tempfile.TemporaryDirectory(prefix="tgsh-output-synthetic-") as temporary:
        root = Path(temporary)
        snapshot = root / "inventory.json"
        inventory_db = root / "inventory.sqlite"
        archive_db = root / "history.sqlite"
        export = root / "export.json"
        marker = "SYNTHETIC_CONTENT_"
        owner = "9007199254740993"
        text = marker + "TEXT Пример 世界 " + "Длинный учебный текст 世界 " * 100
        title = marker + "TITLE Пример 世界 " + "Название 世界 " * 40
        payload = b"\x00\xff\x0a\x80 synthetic attachment bytes"
        (root / "SYNTHETIC_CONTENT_FILE.pdf").write_bytes(payload)
        snapshot.write_text(json.dumps({
            "format": "inventory", "version": 1, "source": "gotd",
            "owner_user_id": owner, "started_at": "2026-01-01T00:00:00Z",
            "finished_at": "2026-01-01T00:00:01Z",
            "folders": {
                "main": {"status": "complete", "count": 200, "dialogs": [
                    {"peer_type": "channel", "peer_id": str(int(owner) + i),
                     "kind": "broadcast", "title": title, "username": marker + "USERNAME"}
                    for i in range(200)
                ]},
                "archive": {"status": "complete", "count": 0, "dialogs": []},
            },
        }, ensure_ascii=False), encoding="utf-8")
        export.write_text(json.dumps({
            "name": marker + "CHANNEL", "type": "public_channel", "id": 725,
            "messages": [
                {"id": i + 1, "type": "message", "date_unixtime": "1767225600",
                 "text": text, "file": "SYNTHETIC_CONTENT_FILE.pdf"}
                for i in range(200)
            ],
        }, ensure_ascii=False), encoding="utf-8")

        def call(arguments):
            completed = subprocess.run([str(binary), *map(str, arguments)],
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                       check=False)
            if completed.returncode != 0 or completed.stderr:
                raise RuntimeError(f"offline fixture command failed: {completed.returncode}; "
                                   f"stderr={completed.stderr!r}")
            return completed.stdout

        call(["db", "import", "--db", inventory_db, "--profile", "demo",
              "--bind-owner", owner, snapshot])
        call(["archive", "import", "--db", archive_db, "--source", "desktop", export])
        # A synthetic cache avoids both Poppler and a real PDF. This fixture
        # intentionally exercises search over cached text, not PDF indexing.
        with sqlite3.connect(archive_db) as connection:
            connection.execute("CREATE TABLE pdf_text_cache (sha256 TEXT PRIMARY KEY, "
                               "status TEXT NOT NULL, text TEXT NOT NULL)")
            connection.execute("INSERT INTO pdf_text_cache SELECT sha256, 'indexed', ? FROM blobs",
                               (marker + "PDF Пример 世界 " + text,))

        commands = [
            ("list", ["list"], [snapshot]),
            ("search", ["search", "--title", "Пример"], [snapshot]),
            ("db show", ["db", "show", "--db", inventory_db, "--profile", "demo"], []),
            ("archive search", ["archive", "search", "--db", archive_db, "--query", "Пример"], []),
            ("archive search-pdf", ["archive", "search-pdf", "--db", archive_db, "--query", "Пример"], []),
        ]
        print("command\tmode\tstdout_bytes\tpercent_of_default\ttotal\treturned")
        for label, prefix, suffix in commands:
            baseline = call(prefix + suffix)
            print(f"{label}\tdefault\t{len(baseline)}\t100.00\t-\t-")
            for mode in ("count", "keys", "compact"):
                options = ["--output", mode]
                if mode != "count":
                    options += ["--limit", "5"]
                if mode == "compact":
                    options += ["--snippet-chars", "40"]
                data = call(prefix + options + suffix)
                result = json.loads(data)
                assert result["format"] == "tgsh-open.output" and result["version"] == 1
                assert result["total"] == 200 and result["returned"] == (0 if mode == "count" else 5)
                assert result["has_more"] == (mode != "count")
                if mode != "compact":
                    assert marker.encode() not in data, f"content leaked by {label}/{mode}"
                if mode == "compact":
                    def check_fragments(value):
                        if isinstance(value, dict):
                            if "text" in value:
                                assert len(value["text"]) <= 40
                                assert isinstance(value["truncated"], bool)
                            for child in value.values():
                                check_fragments(child)
                        elif isinstance(value, list):
                            for child in value:
                                check_fragments(child)
                    check_fragments(result["items"])
                print(f"{label}\t{mode}\t{len(data)}\t{100 * len(data) / len(baseline):.2f}"
                      f"\t{result['total']}\t{result['returned']}")
        assert call(["archive", "extract", "--db", archive_db, "--channel", "725",
                     "--message", "1"]) == payload, "raw extraction changed"


if __name__ == "__main__":
    main()
