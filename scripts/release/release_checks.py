"""Shared release gates for live checks and offline replay."""

import hashlib
import json
import re
import stat
import zipfile
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from urllib.parse import quote

WORKFLOW = ".github/workflows/release-candidates.yml"
TARGETS = {
    "linux-amd64": ("ubuntu-24.04", "tar.gz"),
    "windows-amd64": ("windows-2025", "zip"),
    "darwin-arm64": ("macos-15", "tar.gz"),
    "darwin-amd64": ("macos-15-intel", "tar.gz"),
}
BUILD = "Test source and build candidates"
GUARD = "Require the reviewed source and release tag"
BLOCK = 1024 * 1024
MAX_ASSET_SIZE = 2 * 1024**3


class GateError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise GateError(message)


def valid_sha(value):
    return isinstance(value, str) and re.fullmatch(r"[a-f0-9]{40}(?:[a-f0-9]{24})?", value)


def valid_tag(value):
    # Keep the accepted syntax in sync with dispatch, Windows and stage-tag.sh.
    number = r"(?:0|[1-9][0-9]*)"
    identifiers = r"[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*"
    pattern = rf"v{number}\.{number}\.{number}(?:-{identifiers})?(?:\+{identifiers})?"
    return (isinstance(value, str) and len(value) <= 128 and
            re.fullmatch(pattern, value) and not value.endswith(".lock"))


def positive(value):
    return type(value) is int and value > 0


def fields(obj, context, **expected):
    require(isinstance(obj, dict), f"{context}: expected an object")
    for key, value in expected.items():
        actual = obj.get(key)
        require(key in obj and type(actual) is type(value) and actual == value,
                f"{context}: unexpected {key}")


def unique(items, key, context):
    require(isinstance(items, list), f"{context}: expected a list")
    result = {}
    for item in items:
        require(isinstance(item, dict) and isinstance(item.get(key), str),
                f"{context}: missing or invalid {key}")
        name = item[key]
        require(name not in result, f"{context}: duplicate {key}")
        result[name] = item
    return result


def decode_json(data):
    def pairs(items):
        result = dict(items)
        require(len(result) == len(items), "JSON contains a duplicate key")
        return result

    return json.loads(data, object_pairs_hook=pairs)


def read_json(path):
    return decode_json(path.read_bytes())


@dataclass(frozen=True)
class Release:
    repo: str
    tag: str
    sha: str

    def __post_init__(self):
        require(bool(re.fullmatch(r"[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/tgsh-open", self.repo)),
                "Use --repo OWNER/tgsh-open")
        require(valid_tag(self.tag) and self.tag != f"v0.0.0-ci-{self.sha}",
                "Use a version tag distinct from the Windows baseline")
        require(valid_sha(self.sha), "Use the full lowercase reviewed commit SHA")

    @property
    def branch(self):
        return f"ci/check-{self.tag}"

    @property
    def title(self):
        return f"tgsh-open {self.tag}"

    @property
    def url(self):
        return f"https://github.com/{self.repo}/releases/tag/{quote(self.tag, safe='')}"

    def asset_url(self, name):
        return (f"https://github.com/{self.repo}/releases/download/"
                f"{quote(self.tag, safe='')}/{quote(name, safe='')}")

    def archives(self):
        return {target: f"tgsh-open-{self.tag}-{target}.{ext}"
                for target, (_, ext) in TARGETS.items()}


def approval(path, scope, release, release_id=None):
    require(path is not None, f"Supply the owner's {scope} approval with --approval")
    expected = dict(scope=scope, repo=release.repo, tag=release.tag, sha=release.sha)
    if release_id is not None:
        expected["release_id"] = release_id
    data = read_json(path)
    fields(data, "Owner approval", **expected)
    require(set(data) == set(expected), "Owner approval: unexpected keys")


def file_digest(stream, size):
    digest = hashlib.sha256()
    remaining = size
    while remaining:
        block = stream.read(min(BLOCK, remaining))
        require(block, "File ended before its expected size")
        digest.update(block)
        remaining -= len(block)
    require(not stream.read(1), "File exceeds its expected size")
    return digest.hexdigest()


def checksum_line(name, digest):
    return f"{digest}  {name}\n".encode("ascii")


@dataclass(frozen=True)
class Asset:
    path: Path
    size: int
    digest: str

    def compare(self, stream, save=None):
        name = self.path.name
        digest = hashlib.sha256()
        with self.path.open("rb") as reviewed:
            remaining = self.size
            while remaining:
                limit = min(BLOCK, remaining)
                expected = reviewed.read(limit)
                chunk = stream.read(limit)
                require(len(expected) == limit and chunk == expected,
                        f"Bytes differ from reviewed asset: {name}")
                if save is not None:
                    save.write(chunk)
                digest.update(expected)
                remaining -= limit
            require(not stream.read(1) and not reviewed.read(1), f"Size differs: {name}")
        require(digest.hexdigest() == self.digest, f"Reviewed asset changed: {name}")


def inventory(directory, names):
    files = {path.name: path for path in directory.iterdir()}
    require(set(files) == set(names), "Asset directory must contain exactly the eight stock files")
    require(all(p.is_file() and not p.is_symlink() for p in files.values()),
            "Assets must be regular files")
    return files


def reviewed_assets(release, directory):
    archives = release.archives().values()
    files = inventory(directory, [n + suffix for n in archives for suffix in ("", ".sha256")])
    result = {}
    for name in archives:
        path = files[name]
        size = path.stat().st_size
        require(0 < size < MAX_ASSET_SIZE, f"Invalid release asset size: {name}")
        with path.open("rb") as stream:
            digest = file_digest(stream, size)
        result[name] = Asset(path, size, digest)
        checksum = checksum_line(name, digest)
        sidecar = files[name + ".sha256"]
        with sidecar.open("rb") as stream:
            require(stream.read(len(checksum) + 1) == checksum, f"Invalid checksum: {sidecar.name}")
        result[sidecar.name] = Asset(sidecar, len(checksum), hashlib.sha256(checksum).hexdigest())
    return result


def compare_directory(directory, assets):
    for name, path in inventory(directory, assets).items():
        require(path.resolve() != assets[name].path.resolve(), "Use a separate downloaded directory")
        with path.open("rb") as stream:
            assets[name].compare(stream)


def notes_body(path):
    # Decode file bytes directly to preserve line endings and the final newline.
    return path.read_bytes().decode("utf-8")


def release_metadata(data, release, release_id, body, assets, *, draft=True, complete=True):
    context = "Draft" if draft else "Published release"
    fields(data, context, id=release_id, tag_name=release.tag, target_commitish=release.sha,
           url=f"https://api.github.com/repos/{release.repo}/releases/{release_id}",
           name=release.title, body=body, draft=draft, prerelease=True)
    if draft:
        fields(data, context, published_at=None)
    else:
        require(isinstance(data.get("published_at"), str) and data["published_at"],
                "Published release: missing published_at")
        require(data.get("html_url") in (release.url, release.url.replace("%2B", "+")),
                "Published release: unexpected html_url")
    uploaded = unique(data.get("assets"), "name", context)
    require(set(uploaded) <= set(assets) and (not complete or set(uploaded) == set(assets)),
            f"{context}: unexpected asset inventory")
    asset_ids = {}
    for name, row in uploaded.items():
        expected = assets[name]
        fields(row, name, size=expected.size, state="uploaded", digest=f"sha256:{expected.digest}")
        require(positive(row.get("id")) and row["id"] not in asset_ids.values(), "Invalid release asset ID")
        asset_ids[name] = row["id"]
        if not draft:
            url = release.asset_url(name)
            require(row.get("browser_download_url") in (url, url.replace("%2B", "+")),
                    f"{name}: unexpected browser_download_url")
    return asset_ids


def run_metadata(run, release, run_id, attempt):
    fields(run, "Workflow run", id=run_id, run_attempt=attempt, head_sha=release.sha,
           head_branch=release.branch, path=WORKFLOW, event="workflow_dispatch",
           status="completed", conclusion="success")
    repos = [run.get(key) for key in ("repository", "head_repository")]
    for repo in repos:
        fields(repo, "Workflow repository", full_name=release.repo)
        require(positive(repo.get("id")), "Workflow repository: invalid ID")
    require(repos[0]["id"] == repos[1]["id"], "Workflow source repository differs")
    return repos[0]["id"]


def instant(row, key):
    value = row.get(key)
    require(isinstance(value, str) and value.endswith("Z"), f"Missing UTC timestamp: {key}")
    try:
        return datetime.fromisoformat(value[:-1] + "+00:00")
    except ValueError as exc:
        raise GateError(f"Invalid UTC timestamp: {key}") from exc


def ci_metadata(run, jobs, artifacts, release, run_id, attempt):
    repo_id = run_metadata(run, release, run_id, attempt)
    expected = {
        BUILD: ("ubuntu-24.04", {"Validate release dispatch", "Run Python release tests",
                                "Check injected FloodWait and repair scenarios", "Run Go tests", "Build all four candidates offline",
                                "Build Windows installer baseline offline",
                                "Check packaged CLI scenarios", "Transfer candidates within this run"})
    }
    for target, (runner, _) in TARGETS.items():
        steps = {"Check packaged candidate"}
        if target == "windows-amd64":
            steps.add("Require Windows ACL and installer tests")
        expected[f"Native smoke / {runner} / {target}"] = (runner, steps)

    fields(jobs, "Attempt jobs", total_count=len(expected))
    by_name = unique(jobs.get("jobs"), "name", "Attempt jobs")
    require(set(by_name) == set(expected), "Attempt jobs: expected the build and four native jobs")
    attempt_start = instant(run, "run_started_at")
    job_ids = set()
    for name, (runner, required) in expected.items():
        job = by_name[name]
        fields(job, name, run_id=run_id, run_attempt=attempt, head_sha=release.sha,
               status="completed", conclusion="success", runner_group_name="GitHub Actions")
        require(positive(job.get("id")) and job["id"] not in job_ids, "Invalid workflow job ID")
        # A partial rerun may give inherited successes fresh IDs, created_at and
        # run_attempt, but retain their old start and finish times.
        require(attempt_start <= instant(job, "started_at") <= instant(job, "completed_at"),
                f"{name}: execution outside the selected attempt")
        job_ids.add(job["id"])
        labels = job.get("labels")
        require(isinstance(labels, list) and runner in labels, f"{name}: wrong runner label")
        steps = unique(job.get("steps"), "name", name)
        for step in sorted(required | {GUARD}):
            fields(steps.get(step), f"{name} / {step}", status="completed", conclusion="success")

    require(isinstance(artifacts, dict), "Run artifacts: expected an object")
    by_name = unique(artifacts.get("artifacts"), "name", "Run artifacts")
    fields(artifacts, "Run artifacts", total_count=len(by_name))
    artifact_ids = set()
    for name, row in by_name.items():
        match = re.fullmatch(r"candidates-([1-9][0-9]{0,9})", name)
        require(match and int(match[1]) <= attempt, "Run artifacts: unexpected artifact name")
        require(positive(row.get("id")) and row["id"] not in artifact_ids, "Invalid artifact ID")
        artifact_ids.add(row["id"])
        fields(row.get("workflow_run"), name, id=run_id, head_sha=release.sha,
               head_branch=release.branch, repository_id=repo_id, head_repository_id=repo_id)
    name = f"candidates-{attempt}"
    artifact = by_name.get(name)
    fields(artifact, name, expired=False)
    require(positive(artifact.get("size_in_bytes")), "Invalid CI artifact size")
    require(re.fullmatch(r"sha256:[a-f0-9]{64}", str(artifact.get("digest"))),
            "Missing or invalid CI artifact digest")
    return artifact


def ci_zip(path, artifact, release, assets):
    candidates = {f"{target}/{name}{suffix}": name + suffix
                  for target, name in release.archives().items() for suffix in ("", ".sha256")}
    baseline_name = f"tgsh-open-v0.0.0-ci-{release.sha}-windows-amd64.zip"
    baseline = f"windows-amd64-baseline/{baseline_name}"
    with path.open("rb") as stream:
        require(f"sha256:{file_digest(stream, artifact['size_in_bytes'])}" == artifact["digest"],
                "CI artifact ZIP digest differs")
        stream.seek(0)
        with zipfile.ZipFile(stream) as archive:
            members = archive.infolist()
            expected = set(candidates) | {baseline, baseline + ".sha256"}
            require(len(members) == len(expected) and {m.filename for m in members} == expected,
                    "CI ZIP inventory differs from the four targets and Windows baseline")
            for member in members:
                kind = stat.S_IFMT(member.external_attr >> 16)
                require(member.orig_filename == member.filename and kind in (0, stat.S_IFREG)
                        and not member.external_attr & 0x10 and not member.flag_bits & 1
                        and member.compress_type in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED),
                        "CI ZIP contains an unsupported member")
            for entry, name in candidates.items():
                require(archive.getinfo(entry).file_size == assets[name].size,
                        f"CI ZIP member size differs: {name}")
                with archive.open(entry) as member:
                    assets[name].compare(member)
            size = archive.getinfo(baseline).file_size
            require(0 < size < MAX_ASSET_SIZE, "Invalid Windows baseline size")
            with archive.open(baseline) as member:
                checksum = checksum_line(baseline_name, file_digest(member, size))
            with archive.open(baseline + ".sha256") as member:
                require(member.read(len(checksum) + 1) == checksum, "Invalid Windows baseline checksum")
