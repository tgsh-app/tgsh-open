#!/usr/bin/env python3
"""Offline Linux acceptance for a stock tgsh-open candidate.

Pass a trusted executable or Linux release archive. The optional fixture is
archive.sqlite (or its directory) from TestArchiveRecoverManualFixture in the
candidate source. Fixture generation uses the installed Go and cached modules.
"""
import argparse
from contextlib import closing, contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import stat
import subprocess
import sys
import tarfile
import tempfile


DAY = "2026-01-01"
START, END = 1767225600, 1767312000
WINDOW = {"start": DAY + "T00:00:00Z", "end": "2026-01-02T00:00:00Z"}
INTERVAL = {"start_utc": START, "end_utc": END}
AS_OF = "2026-02-01T00:00:00Z"
SCOPE = {"account": "example", "owner": "101", "peer_id": "725",
         "peer_type": "channel", "feed": "main"}
VERSION_PATTERN = r"(?:commit-(?:[0-9a-f]{40}|[0-9a-f]{64})|v[0-9][A-Za-z0-9._+\-]*)"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def fixture_path(root, supplied):
    if supplied is not None:
        return supplied / "archive.sqlite" if supplied.is_dir() else supplied
    repo = Path(__file__).resolve().parents[2]
    fixture = root / "generated"
    fixture.mkdir()
    go_paths = ("PATH", "HOME", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "XDG_CACHE_HOME")
    env = {key: os.environ[key] for key in go_paths if key in os.environ}
    env.update(GOENV="off", GOWORK="off", GOVCS="*:off", GOAUTH="off",
               GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off", CGO_ENABLED="0",
               GOFLAGS="", TMPDIR=str(root / "tmp"),
               TGSH_RECOVERY_FIXTURE_DIR=str(fixture))
    subprocess.run(["go", "test", "-mod=readonly", "-count=1", "-run",
                    "^TestArchiveRecoverManualFixture$", "./cmd/tgsh-open"],
                   cwd=repo, env=env, check=True, timeout=900)
    db = fixture / "archive.sqlite"
    require(db.is_file(), "Go test did not generate the recovery fixture")
    return db


def stage_binary(archive, version, root):
    package = f"tgsh-open-{version}-linux-amd64"
    require(archive.name == package + ".tar.gz", "unexpected Linux archive name")
    name = f"{package}/tgsh-open"
    binary = root / "tgsh-open"
    with tarfile.open(archive, "r:gz") as tar:
        members = [member for member in tar if member.name == name]
        require(len(members) == 1, "archive must contain exactly one packaged executable")
        member = members[0]
        require(member.isreg() and member.size > 0 and member.mode & 0o111,
                "packaged executable must be a nonempty executable regular file")
        with tar.extractfile(member) as source, binary.open("xb") as target:
            shutil.copyfileobj(source, target)
    binary.chmod(0o700)
    return binary


def fixture_copy(source, db):
    # The stock reader binds channel manifests to dev/inode. Verify the saved
    # checksum before rebinding it to this disposable copy of the Go fixture.
    require(source.is_file(), "expected an archive.sqlite fixture")
    for suffix in ("-wal", "-shm", "-journal"):
        require(not source.with_name(source.name + suffix).exists(), "unexpected fixture sidecar")
    db.parent.mkdir()
    shutil.copyfile(source, db)
    db.chmod(0o600)
    with closing(sqlite3.connect(db)) as sql, sql:
        require(sql.execute("PRAGMA journal_mode").fetchone() == ("delete",),
                "expected a rollback-journal fixture")
        rows = sql.execute("SELECT pass_id, source_name, binding, checksum FROM channel_manifests").fetchall()
        require(len(rows) == 1, "expected one synthetic manifest")
        pass_id, name, old_binding, checksum = rows[0]
        scope = sql.execute("""
            SELECT channel_id, source, account, owner_id, origin, range_origin, date_from,
                   date_to, timezone, start_utc, end_utc, outcome, started_at, finished_at
            FROM coverage_observations WHERE id=?
        """, (pass_id,)).fetchone()
        require(name == "sample" and scope == (725, "gotd", "example", 101, "live",
                "request", DAY, DAY, "UTC", START, END, "complete", END, END + 1),
                "fixture scope differs from TestArchiveRecoverManualFixture")
        rows = sql.execute("""
            SELECT message_id, sent_at, edit_date, kind, media_id, rendition,
                   expected_size, revision, digest, feed_token
            FROM channel_items WHERE pass_id=? ORDER BY message_id DESC
        """, (pass_id,)).fetchall()
        require([row[:7] for row in rows] == [(12, START, 0, "document", "112", "", 8),
                                             (11, START, 0, "document", "111", "", 8)],
                "unexpected synthetic manifest items")
        blobs = {digest(f"bytes-{i}".encode()): f"bytes-{i}".encode() for i in (11, 12)}
        require(dict(sql.execute("SELECT sha256, data FROM blobs")) == blobs,
                "unexpected synthetic blobs")
        keys = ("Message", "Date", "EditDate", "Kind", "MediaID", "Rendition",
                "Size", "Revision", "Digest", "Token")
        items = [dict(zip(keys, row)) for row in rows]
        observation = dict(id=pass_id, channel_id=725, source="gotd", account="example",
                           owner_id=101, origin="live", range_origin="request")
        observation.update({"from": DAY, "to": DAY, "timezone": "UTC", "interval": INTERVAL,
                            "outcome": "complete", "started_at": END, "finished_at": END + 1})

        def manifest_hash(binding):
            records = [[observation, name, binding], *items]
            return digest("".join(json.dumps(record, separators=(",", ":")) + "\n"
                                  for record in records).encode())

        require(manifest_hash(old_binding) == checksum, "fixture manifest checksum mismatch")
        identity, = sql.execute("SELECT identity FROM observation_feed_identity WHERE singleton=1").fetchone()
        info = db.stat()
        binding = digest(f"{identity}/{info.st_dev}/{info.st_ino}".encode())
        sql.execute("UPDATE channel_manifests SET binding=?, checksum=? WHERE pass_id=?",
                    (binding, manifest_hash(binding), pass_id))


def snapshot(root):
    return {p.relative_to(root): (p.lstat().st_mode, p.read_bytes() if p.is_file() else None)
            for p in root.rglob("*")}


@contextmanager
def unchanged(*roots):
    initial = [snapshot(root) for root in roots]
    yield
    for root, before in zip(roots, initial):
        require(snapshot(root) == before, f"{root.name} changed or gained side files")


class Candidate:
    def __init__(self, binary, root):
        self.binary, self.root = binary, root
        self.config = root / "offline-missing.yaml"
        home, xdg, tmp = (root / name for name in ("home", "config", "tmp"))
        for path in (home, xdg, tmp):
            path.mkdir(mode=0o700)
        self.env = {"HOME": str(home), "XDG_CONFIG_HOME": str(xdg), "TMPDIR": str(tmp),
                    "LANG": "C", "TZ": "UTC"}
        profile_dir = xdg / "tgsh-open"
        profile_dir.mkdir(mode=0o700)
        profiles = profile_dir / "profiles.yaml"
        # JSON is a YAML subset. profile add requires a locally ready session.
        profiles.write_text(json.dumps({
            "version": 1, "current": "decoy", "profiles": {
                "fixture": {"account": "example", "expected_owner": "101", "config": str(self.config)},
                "decoy": {"account": "other", "expected_owner": "102", "config": str(self.config)},
            }
        }), encoding="utf-8")
        profiles.chmod(0o600)

    def call(self, code, *args, error=None, private=False):
        require(not self.config.exists(), "offline config path must remain absent")
        result = subprocess.run([self.binary, *map(str, args)], cwd=self.root, env=self.env,
                                stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                encoding="utf-8", timeout=15)
        label = " ".join(args[:2])
        require(result.returncode == code, f"{label}: expected exit {code}, got {result.returncode}")
        if error is None:
            require(result.stderr == "", f"{label}: unexpected stderr")
        else:
            require(error in result.stderr, f"{label}: expected diagnostic containing {error!r}")
        if private:
            for value in (str(self.root), "bytes-11", "bytes-12", "example.bin"):
                require(value not in result.stdout + result.stderr, f"{label}: private fixture data in output")
        return result.stdout

    def report(self, code, *args, error=None, private=True):
        raw = self.call(code, *args, error=error, private=private)
        try:
            return json.loads(raw)
        except ValueError as exc:
            raise ValueError(f"{' '.join(args[:2])}: invalid JSON") from exc


def test_help(cli):
    for topic, flags in (
        (("archive", "plan"), ("--as-of", "--execution-forbidden")),
        (("archive", "execute"), ("--online", "--session-profile")),
        (("archive", "recover"), ("--message", "--expect-owner")),
        (("assignment",), ("create|inspect|continue|cancel", "--expect-owner")),
    ):
        help_text = cli.call(0, *topic, "--help")
        require(all(flag in help_text for flag in flags), f"unexpected help for {' '.join(topic)}")


def window_flags(day=DAY):
    return ["--from", day, "--to", day, "--timezone", "UTC"]


def archive_flags(db, day=DAY):
    return ["--db", db, "--account", "example", "--owner", "101", "--peer-type", "channel",
            "--peer-id", "725", "--types", "document", *window_flags(day)]


def plan_flags(db, day=DAY):
    return [*archive_flags(db, day), "--as-of", AS_OF]


def test_observations(cli, db):
    with unchanged(db.parent):
        flags = ["--db", db, "--channel", "725", *window_flags()]
        raw = cli.call(0, "archive", "export", *flags)
        require(raw == cli.call(0, "archive", "export", *flags), "observation export changed on replay")
        export = json.loads(raw)
        require(export["format"] == "tgsh-open.archive-export" and export["version"] == 1
                and export["channel_id"] == "725", "unexpected archive export identity")
        require([row["message_id"] for row in export["observations"]] == ["11", "12"],
                "unexpected observation order or identity")
        for row in export["observations"]:
            message = row["message_id"]
            key = row["key"]
            require(row["source"] == "gotd" and row["channel_id"] == "725"
                    and row["date"] == START and re.fullmatch(r"[a-f0-9]{64}", row["digest"])
                    and key == f"channel:725:{message}:gotd:{row['digest']}",
                    "unexpected exact observation key")
            exact = ["--db", db, "--observation", key]
            context = cli.report(0, "archive", "context", *exact, "--before", "0", "--after", "0",
                                 private=False)
            require(context["target"]["id"] == int(message) and not context["before"] and not context["after"]
                    and len(context["target"]["observations"]) == 1,
                    "unexpected exact observation context")
            require(cli.call(0, "archive", "extract", *exact) == f"bytes-{message}",
                    "extracted attachment differs from the Go fixture")
            wrong_source = key.replace(":gotd:", ":desktop:")
            require(cli.call(1, "archive", "extract", "--db", db, "--observation", wrong_source,
                             error="no stored attachment for archive observation") == "",
                    "wrong-source extraction emitted bytes")
            require(cli.call(1, "archive", "extract", *exact, "--message", message,
                             error="cannot be combined") == "", "ambiguous extraction emitted bytes")


def evidence(plan):
    require(plan["version"] == "archive-plan/1" and plan["source"] == "open"
            and plan["decision"] == "satisfied" and plan["history"] == "complete"
            and plan["request"]["scope"] == SCOPE and plan["request"]["types"] == ["document"]
            and plan["covered"] == [WINDOW] and plan["gaps"] == [] and plan["actions"] == []
            and plan["reasons"] == [] and not plan["more"] and not plan["prior_equivalent"],
            f"unexpected satisfied plan: {plan}")
    require(plan["files"] == [{"type": "document", "expected_known": True, "verified": 2,
                               "missing": 0, "damaged": 0, "unavailable": 0, "unverified": 0}],
            f"unexpected attachment evidence: {plan['files']}")
    item, = plan["evidence"]
    require(item == dict(id=item["id"], method="history", at=WINDOW["end"], window=WINDOW,
                         quality="proven", imported=False)
            and len(bytes.fromhex(item["id"])) == 32, f"unexpected history evidence: {item}")
    request = dict(plan["request"])
    request.pop("as_of")
    require(request == {"scope": SCOPE, "first": DAY, "last": DAY, "timezone": "UTC",
                        "mode": "strict", "types": ["document"]}, f"unexpected request: {request}")
    return {**plan, "request": request}


def test_plan_execute(cli, db):
    plan = plan_flags(db)
    execute = [*archive_flags(db), "--online"]
    profile = ["--session-profile", "fixture"]
    with unchanged(db.parent, cli.root / "config"):
        raw = cli.call(0, "archive", "plan", *plan, private=True)
        planned = json.loads(raw)
        require(planned["request"]["as_of"] == AS_OF, "planner changed the requested cutoff")
        proof = evidence(planned)
        result = cli.report(0, "archive", "execute", *execute, *profile)
        require(result["steps"] == [] and "stop" not in result, f"unexpected execution: {result}")
        require(evidence(result["before"]) == proof == evidence(result["after"]),
                "execute changed plan evidence or request")
        require(cli.call(0, "archive", "plan", *plan) == raw, "fixed-cutoff replan changed")

        gap_day = "2026-01-03"
        gap = cli.report(0, "archive", "plan", *plan_flags(db, gap_day))
        gap_window = {"start": gap_day + "T00:00:00Z", "end": "2026-01-04T00:00:00Z"}
        require(gap["decision"] == "work" and gap["evidence"] == [] and gap["gaps"] == [gap_window]
                and gap["actions"] == [{"kind": "read", "windows": [gap_window], "files": []}],
                f"unexpected gap plan: {gap}")
        blocked = cli.report(0, "archive", "plan", *plan_flags(db, gap_day), "--execution-forbidden")
        result = cli.report(2, "archive", "execute", *archive_flags(db, gap_day),
                            *profile, "--online", "--execution-forbidden")
        require(result["stop"] == "blocked" and result["steps"] == [], f"unexpected block: {result}")
        for phase in ("before", "after"):
            expected = {**blocked, "request": {**blocked["request"], "as_of": result[phase]["request"]["as_of"]}}
            require(result[phase] == expected and expected["decision"] == "blocked"
                    and expected["actions"] == [] and "forbidden" in expected["reasons"],
                    f"blocked evidence differs for {phase}")
        for reason, extra in (
            ("wrong_owner", ["--expect-owner", "102"]),
            ("unresolved", ["--peer-id", "725"]),
            ("invalid_input", ["--online"]),
        ):
            require(cli.report(1, "archive", "plan", *plan, *extra)
                    == {"version": "archive-plan/1", "decision": "refused", "reason": reason},
                    f"wrong plan refusal for {extra}")
        missing = db.with_name("absent.sqlite")
        require(cli.report(1, "archive", "plan", *plan_flags(missing)) ==
                {"version": "archive-plan/1", "decision": "refused", "reason": "unavailable_store"},
                "missing archive must be refused")
        policy = [*archive_flags(db), "--execution-forbidden"]
        for flags, error in (
            ([*policy, *profile], "explicit request"),
            (execute, "explicit request"),
            ([*execute, "--session-profile", "decoy"], "must match"),
            ([*execute, *profile, "--owner", "101"], "explicit request"),
            ([*execute, *profile, "--execution-forbidden", "--execution-forbidden=false"],
             "explicit request"),
            ([*execute, *profile, "--plan", "external.json"], "explicit request"),
            ([*execute, *profile, "--as-of", AS_OF], "explicit request"),
        ):
            require(cli.call(1, "archive", "execute", *flags, error=error) == "",
                    f"unexpected execution refusal report for {flags}")


def recovery_flags(cli, db, owner="101"):
    return ["--db", db, "--account", "example", "--expect-owner", owner, "--channel", "@sample",
            "--channel-id", "725", "--config", cli.config, "--timeout", "5s"]


def recovery_file(message, state, reason, action="none"):
    return {"message_id": message, "before": state, "after": state, "action": action, "reason": reason}


def state_for(message, state="verified", data=None):
    if data is None:
        data = f"bytes-{message}".encode()
    return {"state": state, "size": len(data), "sha256": digest(data)}


def test_recover(cli, db, source):
    messages = ["--message", "11", "--message", "12", "--message", "11"]
    verified = [recovery_file(i, state_for(i), "already_restored") for i in (11, 12)]
    with unchanged(db.parent):
        for _ in range(2):
            require(cli.report(0, "archive", "recover", *recovery_flags(cli, db), *messages)
                    == {"results": verified}, "verified recover report changed on replay")
        report = cli.report(1, "archive", "recover", *recovery_flags(cli, db, "102"), *messages,
                            error="archive recovery incomplete")
        require(report == {"results": [recovery_file(i, {"state": "unknown"}, "rolled_back")
                                       for i in (11, 12)]}, "wrong scope accepted")
        report = cli.report(1, "archive", "recover", *recovery_flags(cli, db.with_name("absent.sqlite")),
                            "--message", "12", error="archive recovery incomplete")
        require(report == {"results": [recovery_file(12, {"state": "unknown"}, "rolled_back")]},
                "missing archive must be refused")
        require(cli.call(1, "archive", "recover", *recovery_flags(cli, db), "--message", "0",
                         error="--message") == "", "invalid recovery message accepted")
    for state in ("damaged", "missing"):
        altered = db.parent.parent / state / db.name
        fixture_copy(source, altered)
        bad_bytes = b"damaged!"
        key = state_for(12)["sha256"]
        with closing(sqlite3.connect(altered)) as sql, sql:
            sql.execute("PRAGMA foreign_keys=OFF")
            if state == "damaged":
                change = sql.execute("UPDATE blobs SET data=? WHERE sha256=?", (bad_bytes, key))
            else:
                change = sql.execute("DELETE FROM blobs WHERE sha256=?", (key,))
            require(change.rowcount == 1, f"could not arrange {state} blob")
        observed = state_for(12, state, bad_bytes) if state == "damaged" else {"state": state}
        with unchanged(altered.parent):
            for _ in range(2):
                report = cli.report(1, "archive", "recover", *recovery_flags(cli, altered), *messages,
                                    error="archive recovery incomplete")
                require(report == {"results": [verified[0], recovery_file(
                    12, observed, "source_unavailable", "restore")]}, f"wrong {state} report: {report}")
            plan = cli.report(0, "archive", "plan", *plan_flags(altered))
            require(plan["history"] == "complete" and plan["decision"] == "blocked"
                    and plan["actions"] == [] and plan["files"][0][state] == 1,
                    f"planner lost the {state} evidence: {plan}")


def test_assignment(cli, db):
    tasks = cli.root / "tasks"
    tasks.mkdir()
    task = tasks / "complete"
    active = tasks / "cancel"
    live = ["--channel", "@sample", "--config", cli.config]
    common = ["--db", db, "--account", "example", "--channel-id", "725", "--type", "document",
              "--timeout", "5s"]

    def flags(directory, day=DAY, owner="101"):
        return ["--dir", directory, *common, "--expect-owner", owner, *window_flags(day)]

    def call(action, code, request, *extra, error=None):
        report = cli.report(code, "assignment", action, *request, *extra, error=error, private=False)
        require(report["action"] == action and "update" not in report, f"unexpected {action}: {report}")
        return report

    def status(report, phase, want, reason=None):
        result = report[phase]
        require(result["status"] == want and result.get("reason") == reason,
                f"expected {phase} {want}/{reason}: {report}")
        return result

    complete = flags(task)
    pending = flags(active, "2026-01-03")
    with unchanged(db.parent, cli.root / "config"):
        created = call("create", 0, complete)
        result = status(created, "after", "unavailable", "archive_ahead_of_progress")
        evidence(result["archive"])
        require(result["record"]["state"] == "active" and result["record"]["remaining"] == [INTERVAL],
                f"unexpected initial record: {result}")
        record = task / "assignment.json"
        require(stat.S_IMODE(task.stat().st_mode) == 0o700 and stat.S_IMODE(record.stat().st_mode) == 0o600,
                "assignment directory or record is not private")
        with unchanged(tasks):
            call("create", 1, complete, error="exist")
            status(call("inspect", 1, complete, error="archive_ahead_of_progress"),
                   "before", "unavailable", "archive_ahead_of_progress")
            call("continue", 1, complete, error="requires --channel")
            for wrong in (flags(task, owner="102"), flags(task, "2026-01-03")):
                status(call("continue", 1, wrong, *live, error="mismatch"),
                       "after", "unavailable", "session_mismatch")
            # The assignment lock is held on the directory inode.
            fd = os.open(task, os.O_RDONLY | os.O_DIRECTORY)
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                for action in ("continue", "cancel"):
                    call(action, 1, complete, *live, error="blocked by competitor")
            finally:
                os.close(fd)

        saved = record.read_bytes()
        tampered = json.loads(saved)
        tampered["goal"]["to"] = "2026-01-03"
        record.write_text(json.dumps(tampered), encoding="utf-8")
        with unchanged(tasks):
            status(call("continue", 1, complete, *live, error="mismatch"),
                   "after", "unavailable", "invalid_assignment")
        record.write_bytes(saved)

        completed = status(call("continue", 0, complete, *live), "after", "completed")
        require(completed["record"]["state"] == "completed" and completed["record"]["remaining"] == []
                and completed["record"]["completed"] == [INTERVAL], "progress was not reconciled")
        evidence(completed["archive"])
        with unchanged(tasks):
            status(call("inspect", 0, complete), "before", "completed")
            status(call("continue", 0, complete, *live), "after", "completed")
            call("cancel", 1, complete, error="already completed")

        status(call("create", 0, pending), "after", "resumable")
        with unchanged(tasks):
            status(call("inspect", 0, pending), "before", "resumable")
            for _ in range(2):
                status(call("continue", 1, pending, *live, error="read gotd/cli config"), "after", "resumable")
        status(call("cancel", 0, pending), "after", "cancelled")
        with unchanged(tasks):
            status(call("inspect", 1, pending, error="cancelled"), "before", "cancelled")
            status(call("cancel", 0, pending), "after", "cancelled")
            status(call("continue", 1, pending, *live, error="cancelled"), "after", "cancelled")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--expected-version", required=True, help="exact embedded candidate version")
    parser.add_argument("--archive", action="store_true", help="read the executable from a Linux candidate tar.gz")
    parser.add_argument("candidate", type=Path, help="path to the stock executable or trusted archive")
    parser.add_argument("fixture", type=Path, nargs="?", help="generated archive.sqlite or its directory")
    args = parser.parse_args()
    if sys.platform != "linux":
        parser.error("Linux is required")
    if not re.fullmatch(VERSION_PATTERN, args.expected_version):
        parser.error("expected a full commit version or release tag")
    candidate = args.candidate.resolve()
    if not candidate.is_file() or (not args.archive and not os.access(candidate, os.X_OK)):
        parser.error("candidate must be a regular archive or executable file")
    try:
        with tempfile.TemporaryDirectory(prefix="tgsh-accept-") as work:
            root = Path(work).resolve()
            binary = stage_binary(candidate, args.expected_version, root) if args.archive else candidate
            cli = Candidate(binary, root)
            require(cli.report(0, "--version") == {"version": args.expected_version},
                    "candidate does not report the expected version")
            test_help(cli)
            source = fixture_path(root, args.fixture)
            db = root / "verified" / "archive.sqlite"
            fixture_copy(source, db)
            test_observations(cli, db)
            print("PASS archive observation export, context and exact attachment extraction")
            test_plan_execute(cli, db)
            print("PASS archive plan, execute and replan")
            test_recover(cli, db, source)
            print("PASS verified replay and offline recovery refusal")
            test_assignment(cli, db)
            print("PASS assignment inspect, continue, contention, cancellation and replay")
    except (ValueError, KeyError, TypeError, OSError, sqlite3.Error, subprocess.SubprocessError, tarfile.TarError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    print("Packaged CLI checks used a synthetic local archive and an absent Telegram configuration.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
