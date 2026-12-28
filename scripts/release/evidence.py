#!/usr/bin/env python3
"""Verify local release records and write a versioned evidence bundle."""

import argparse
from datetime import datetime
import hashlib
import json
from pathlib import Path
import re
from urllib.parse import unquote, urlsplit
from zipfile import BadZipFile, ZipFile


PLATFORMS = {
    "linux-amd64": "tar.gz", "windows-amd64": "zip",
    "darwin-arm64": "tar.gz", "darwin-amd64": "tar.gz",
}
SHA = re.compile(r"(?:[a-f0-9]{40}|[a-f0-9]{64})")
LABEL = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
CONCLUSIONS = (
    "success", "failure", "cancelled", "skipped", "timed_out", "neutral",
    "action_required", "stale", "startup_failure",
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest_stream(stream):
    digest, size = hashlib.sha256(), 0
    for block in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(block)
        size += len(block)
    return dict(sha256=digest.hexdigest(), bytes=size)


def digest_file(path):
    with path.open("rb") as stream:
        return digest_stream(stream)


def timestamp(value):
    require(isinstance(value, str) and re.fullmatch(
        r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?(?:Z|[+-]\d\d:\d\d)", value
    ), "invalid timestamp")
    fraction = ".%f" if "." in value else ""
    return datetime.strptime(value, "%Y-%m-%dT%H:%M:%S" + fraction + "%z")


def read_files(directory, names):
    require({path.name for path in directory.iterdir()} == set(names),
            "release asset directory must contain exactly the eight expected files")
    files = {}
    for name in sorted(names):
        path = directory / name
        require(path.is_file() and not path.is_symlink(), f"expected a regular asset file: {name}")
        files[name] = digest_file(path)
        require(files[name]["bytes"] > 0, f"empty asset: {name}")
    return files


def local_assets(directory, tag):
    archives = {f"tgsh-open-{tag}-{platform}.{extension}": platform
                for platform, extension in PLATFORMS.items()}
    files = read_files(directory, list(archives) + [name + ".sha256" for name in archives])
    for name in archives:
        sidecar = directory / (name + ".sha256")
        # Accept the GNU text/binary marker and a single end-of-line.
        with sidecar.open("rb") as stream:
            text = stream.read(len(name) + 70).decode("ascii")
        expected = files[name]["sha256"]
        require(re.fullmatch(rf"{expected} [ *]{re.escape(name)}(?:\r?\n)?", text),
                f"checksum sidecar mismatch: {name}.sha256")
    return files, archives


def branch_ref(ref):
    return (re.fullmatch(r"refs/heads/[A-Za-z0-9_./+-]+", ref)
            and ".." not in ref and all(part and not part.startswith(".")
                                       and not part.endswith((".", ".lock")) for part in ref.split("/")))


def remote_refs(path, tag, sha, technical_ref, draft):
    refs = {}
    if path is not None:
        for line in path.read_text(encoding="utf-8").splitlines():
            fields = line.split()
            require(len(fields) == 2, "invalid ls-remote line")
            value, ref = fields
            require(SHA.fullmatch(value) and ref not in refs, "invalid or duplicate ls-remote ref")
            refs[ref] = value
    ref = f"refs/tags/{tag}"
    tag_object, peeled = refs.get(ref), refs.get(ref + "^{}")
    if tag_object is not None or peeled is not None or (path is not None and not draft):
        require(tag_object is not None and peeled == sha and tag_object != sha
                and len(tag_object) == len(sha), "annotated tag refs do not match the source SHA")
    technical = None
    if technical_ref is not None:
        require(branch_ref(technical_ref) and technical_ref in refs
                and len(refs[technical_ref]) == len(sha), "technical branch ref is missing or invalid")
        technical = dict(ref=technical_ref, sha=refs[technical_ref])
    return refs, tag_object, technical


def release_url_path(value, repo):
    parsed = urlsplit(value)
    require(parsed.scheme == "https" and parsed.netloc.lower() == "github.com"
            and not parsed.query and not parsed.fragment, "invalid release URL")
    prefix = f"/{repo}/releases/"
    path = unquote(parsed.path)
    require(path[:len(prefix)].lower() == prefix.lower(), "release URL repository mismatch")
    return path[len(prefix):]


def release_metadata(raw, repo, tag, sha, refs, files, notes):
    require(raw["tag_name"] == tag, "release tag mismatch")
    require(type(raw["draft"]) is bool and type(raw["prerelease"]) is bool
            and type(raw["id"]) is int and raw["id"] > 0, "invalid release metadata")
    draft, published_at = raw["draft"], raw["published_at"]
    require(draft == (published_at is None), "draft/publication timestamp mismatch")
    if published_at is not None:
        timestamp(published_at)
    target = raw["target_commitish"]
    ref = target if target.startswith("refs/heads/") else f"refs/heads/{target}"
    require(target == sha or (not SHA.fullmatch(target) and branch_ref(ref) and refs.get(ref) == sha),
            "release target SHA mismatch")
    path = release_url_path(raw["html_url"], repo)
    release_tag = path.removeprefix("tag/")
    require(path.startswith("tag/") and (release_tag == tag or
            (draft and re.fullmatch(r"untagged-[a-f0-9]+", release_tag))), "release URL tag mismatch")
    require(raw["body"].replace("\r\n", "\n").strip() == notes.decode("utf-8").replace("\r\n", "\n").strip(),
            "release notes do not match the REST body")
    assets = raw["assets"]
    require(isinstance(assets, list) and len(assets) == len(files), "release asset count mismatch")
    seen = set()
    for asset in assets:
        name = asset["name"]
        require(name in files and name not in seen, "unexpected or duplicate REST release asset")
        seen.add(name)
        require(asset["state"] == "uploaded" and type(asset["size"]) is int
                and asset["size"] == files[name]["bytes"]
                and asset["digest"] == "sha256:" + files[name]["sha256"],
                f"REST asset metadata mismatch: {name}")
        if "browser_download_url" in asset:
            path = release_url_path(asset["browser_download_url"], repo)
            require(path in {f"download/{tag}/{name}", f"download/{release_tag}/{name}"},
                    f"REST download URL mismatch: {name}")
    return dict(id=raw["id"], state="draft" if draft else "published", draft=draft,
                prerelease=raw["prerelease"], target_commitish=target,
                target_verified_by="sha" if target == sha else "branch_ref",
                published_at=published_at, url=f"https://github.com/{repo}/releases/tag/{release_tag}")


def ci_zip_record(path, files, archives):
    members = {f"{platform}/{name}{suffix}": name + suffix for name, platform in archives.items()
               for suffix in ("", ".sha256")}
    with path.open("rb") as stream:
        with ZipFile(stream) as archive:
            entries = [item.filename for item in archive.infolist() if not item.is_dir()]
            require(len(entries) == len(set(entries)), "duplicate member in CI ZIP")
            for entry in entries:
                # The Windows installer workflow can carry a separate baseline.
                allowed_baseline = re.fullmatch(
                    r"windows-amd64-baseline/tgsh-open-[A-Za-z0-9._+-]+-windows-amd64\.zip(?:\.sha256)?",
                    entry,
                )
                require(entry in members or allowed_baseline, "unexpected member in CI ZIP")
            require(members.keys() <= set(entries), "CI ZIP is missing release assets")
            for member, name in members.items():
                require(archive.getinfo(member).file_size == files[name]["bytes"],
                        f"CI ZIP asset size mismatch: {name}")
                with archive.open(member) as asset:
                    require(digest_stream(asset) == files[name], f"CI ZIP asset digest mismatch: {name}")
        stream.seek(0)
        return digest_stream(stream)


def timing_record(path, repo, sha, technical, release):
    data = path.read_bytes()
    timing = json.loads(data)
    require(type(timing["schema_version"]) is int and timing["schema_version"] == 1
            and timing["repository"].lower() == repo.lower(), "timing schema or repository mismatch")
    publication = timing.get("publication")
    published = None
    if publication is not None:
        published = timestamp(publication["published_at"])
        require(release["published_at"] is not None
                and published == timestamp(release["published_at"]),
                "timing publication timestamp does not match the release")
    tech_sha = technical["sha"] if technical else None
    history = {}
    runs = []
    require(isinstance(timing["runs"], list) and timing["runs"], "timing has no attempts")
    for run in timing["runs"]:
        run_id, attempt, head = run["run_id"], run["attempt"], run["head_sha"]
        require(type(run_id) is int and run_id > 0 and type(attempt) is int and attempt > 0,
                "invalid timing identity")
        prior_attempt, prior_head, prior_end = history.get(run_id, (0, head, None))
        require(attempt == prior_attempt + 1 and head == prior_head
                and head in (sha, tech_sha) and isinstance(head, str), "timing attempt or head SHA mismatch")
        require(run["status"] == "completed" and run["conclusion"] in CONCLUSIONS, "invalid timing conclusion")
        created, start, end = [timestamp(run[key]) for key in ("created_at", "run_started_at", "completed_at")]
        wall = (end - start).total_seconds()
        since_creation = (end - created).total_seconds()
        require(wall >= 0 and since_creation >= 0 and (created - start).total_seconds() <= 1
                and (prior_end is None or start >= prior_end)
                and type(run["wall_seconds"]) in (int, float) and wall == run["wall_seconds"]
                and type(run["created_to_completion_seconds"]) in (int, float)
                and since_creation == run["created_to_completion_seconds"], "inconsistent timing intervals")
        active = run["executed_job_seconds"]
        require(isinstance(run["jobs"], list), "invalid timing jobs array")
        activity = [job["active_seconds_this_attempt"] for job in run["jobs"]]
        require(all(type(value) in (int, float) and 0 <= value < float("inf") for value in activity)
                and type(active) in (int, float) and 0 <= active < float("inf") and active == sum(activity),
                "inconsistent executed job seconds")
        if published is not None:
            require(end <= published, "timing attempt completed after publication")
        history[run_id] = (attempt, head, end)
        roles = [role for role, expected in (("source", sha), ("technical", tech_sha)) if head == expected]
        # Today both builds point to the same commit. A SHA match alone
        # cannot establish that the technical branch ever ran.
        if tech_sha == sha:
            branch = run.get("head_branch")
            if branch == technical["ref"].removeprefix("refs/heads/"):
                roles = ["technical"]
            elif branch == "main":
                roles = ["source"]
            else:
                roles = []
        fields = ("run_id", "attempt", "head_sha", "status", "conclusion", "created_at", "run_started_at",
                  "completed_at", "wall_seconds", "created_to_completion_seconds", "executed_job_seconds")
        runs.append(dict({key: run[key] for key in fields}, roles=roles,
                         url=f"https://github.com/{repo}/actions/runs/{run_id}/attempts/{attempt}"))
    return dict(sha256=hashlib.sha256(data).hexdigest(), runs=runs)


def host_checks(path, tag, sha):
    checks = json.loads(path.read_bytes())
    require(checks["tag"] == tag and checks["source_sha"] == sha, "local checks tag or SHA mismatch")
    hosts = checks["hosts"]
    require(isinstance(hosts, dict) and hosts, "local checks have no hosts")
    for host, results in hosts.items():
        require(LABEL.fullmatch(host) and isinstance(results, dict) and results, "invalid local check host")
        for check, status in results.items():
            require(LABEL.fullmatch(check) and status in ("pass", "fail", "skipped"), "invalid local check result")
    return hosts


def collect(args):
    require(re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9_.-]+", args.repo)
            and args.repo.split("/")[1] not in (".", ".."), "expected --repo owner/name")
    require(re.fullmatch(r"v[0-9][A-Za-z0-9._+-]*", args.tag) and ".." not in args.tag
            and not args.tag.endswith((".", ".lock")), "invalid release tag")
    require(SHA.fullmatch(args.sha), "expected a full source SHA")
    files, archives = local_assets(args.assets, args.tag)
    notes = args.notes.read_bytes()
    raw = json.loads(args.release.read_bytes())
    refs, tag_object, technical = remote_refs(args.refs, args.tag, args.sha, args.technical_ref, raw["draft"])
    release = release_metadata(raw, args.repo, args.tag, args.sha, refs, files, notes)
    downloads = args.downloads is not None
    if downloads:
        require(args.assets.resolve() != args.downloads.resolve()
                and read_files(args.downloads, files) == files, "downloaded assets do not match")
    timing = timing_record(args.timing, args.repo, args.sha, technical, release) if args.timing else None
    hosts = host_checks(args.checks, args.tag, args.sha) if args.checks else {}
    bundle = ci_zip_record(args.ci_zip, files, archives) if args.ci_zip else None

    limitations = ["This record describes supplied files and metadata. Publication authorization and "
                   "hosted CI gate decisions belong to the release operators.",
                   "Archive contents, package provenance, and test execution were outside this record check."]
    if release["target_verified_by"] == "branch_ref":
        limitations.append("The release target was a branch. Its SHA was checked against the supplied ref capture.")
    if raw["body"].encode("utf-8") != notes:
        limitations.append("Release notes only match after whitespace normalization. Exact publication check required.")
    if tag_object is None:
        limitations.append("An annotated tag ref and peeled SHA were unavailable.")
    if technical is None:
        limitations.append("A technical branch ref was unavailable.")
    if not downloads:
        limitations.append("A separate downloaded asset set was unavailable.")
    else:
        limitations.append("The downloaded files were compared locally. Download access and origin were unverified.")
    if timing is None:
        limitations.append("CI timings were unavailable.")
    else:
        roles = {role for run in timing["runs"] for role in run["roles"]}
        for role in ("source", "technical"):
            if role not in roles and (role == "source" or technical is not None):
                limitations.append(f"CI timings for the {role} run were unavailable.")
    if bundle is not None:
        limitations.append("The supplied CI ZIP matched the asset bytes. Its association with a run was unverified.")
    if hosts:
        limitations.append("Local check outcomes were supplied by the operator.")
    if len(hosts) < 2:
        limitations.append("Separate local check results from two hosts were unavailable.")
    return dict(
        schema_version=1, repository=args.repo, tag=args.tag, source_sha=args.sha,
        tag_ref=f"refs/tags/{args.tag}", annotated_tag_object=tag_object, technical_ref=technical,
        release=release, notes_sha256=hashlib.sha256(notes).hexdigest(), assets=files, timing=timing,
        checks=dict(local_sidecars="verified", rest_assets="verified", rest_notes="verified" if raw["body"].encode("utf-8") == notes else "normalized",
                    downloaded_assets="verified" if downloads else "unavailable",
                    ci_zip=bundle, local_hosts=hosts),
        limitations=limitations,
    )


def report(record):
    release, checks = record["release"], record["checks"]
    lines = [f"# Release evidence for {record['tag']}", "",
             f"GitHub reports this release as **{release['state']}** "
             f"({'prerelease' if release['prerelease'] else 'regular release'}). "
             f"[Release {release['id']}]({release['url']})", "",
             f"- Source SHA `{record['source_sha']}`",
             f"- Release target `{release['target_commitish']}`",
             f"- Annotated tag object `{record['annotated_tag_object'] or 'unavailable'}`",
             f"- Release notes SHA-256 `{record['notes_sha256']}`"]
    if release["published_at"]:
        lines.append(f"- Published at {release['published_at']}")
    if record["technical_ref"]:
        technical = record["technical_ref"]
        lines.append(f"- Technical ref `{technical['ref']}` at `{technical['sha']}`")
    lines += ["", "## Assets", "", "| File | Bytes | SHA-256 |", "|---|---:|---|"]
    for name, asset in record["assets"].items():
        lines.append(f"| `{name}` | {asset['bytes']} | `{asset['sha256']}` |")
    if record["timing"]:
        lines.extend(["", "## CI attempts", ""])
        for run in record["timing"]["runs"]:
            lines.append(f"- [Run {run['run_id']} attempt {run['attempt']}]({run['url']}) "
                         f"on {' and '.join(run['roles']) or 'unattributed'} SHA, {run['conclusion']}, wall {run['wall_seconds']} s.")
    lines += ["", "## Checks", "", f"- Local sidecars and REST asset metadata verified. Release notes {checks['rest_notes']}.",
              f"- Separate asset download comparison {checks['downloaded_assets']}."]
    if checks["ci_zip"]:
        lines.append(f"- Release assets match the supplied CI ZIP `{checks['ci_zip']['sha256']}`.")
    for host, results in sorted(checks["local_hosts"].items()):
        lines.append(f"- `{host}` reported " + ", ".join(f"`{name}` {status}" for name, status in sorted(results.items())) + ".")
    lines += ["", "## Limitations", ""] + [f"- {line}" for line in record["limitations"]]
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("repo", "tag", "sha"):
        parser.add_argument(f"--{flag}", required=True)
    for flag in ("assets", "release", "notes", "out"):
        parser.add_argument(f"--{flag}", required=True, type=Path)
    parser.add_argument("--timing", type=Path, help="ci-timing.json")
    parser.add_argument("--downloads", type=Path, help="separate copy of the eight downloaded assets")
    parser.add_argument("--refs", type=Path, help="git ls-remote capture including peeled tag")
    parser.add_argument("--technical-ref", help="full refs/heads/... name in --refs")
    parser.add_argument("--checks", type=Path, help="local per-host checks JSON")
    parser.add_argument("--ci-zip", type=Path, help="optional Actions archive containing the eight release files")
    args = parser.parse_args()
    try:
        record = collect(args)
        data = (json.dumps(record, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
        args.out.mkdir(parents=True, exist_ok=True)
        (args.out / "RELEASE-EVIDENCE.json").write_bytes(data)
        (args.out / "RELEASE-EVIDENCE.sha256").write_text(
            hashlib.sha256(data).hexdigest() + "  RELEASE-EVIDENCE.json\n", encoding="ascii",
        )
        (args.out / "REPORT.md").write_text(report(record), encoding="utf-8")
    except (OSError, ValueError, KeyError, TypeError, AttributeError, BadZipFile, RuntimeError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
