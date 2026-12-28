"""Local fixture tests for the release record commands."""

import hashlib
import importlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile


HERE = Path(__file__).resolve().parent
REPO = "example-owner/example-repo"
TAG = "v9.8.7-example.1"
SOURCE, TECH, TAG_OBJECT = "1" * 40, "2" * 40, "3" * 40
TECH_REF = "refs/heads/example-release-ci"
GITHUB = f"https://github.com/{REPO}"
PUBLISHED = "2030-01-01T00:02:00Z"


def at(seconds, minutes=0):
    return f"2030-01-01T00:{minutes:02}:{seconds:02}Z"


def job(job_id, name, created, start, end, **changes):
    result = dict(id=job_id, name=name, status="completed", conclusion="success",
                  created_at=at(created), started_at=at(start) if start is not None else None,
                  completed_at=at(end), steps=[{"name": "Fixture step"}], runner_name="fixture-runner")
    result.update(changes)
    return result


def run(run_id, attempt, created, start, head=SOURCE, **changes):
    result = dict(id=run_id, run_attempt=attempt, status="completed", conclusion="success",
                  head_sha=head, repository={"full_name": REPO},
                  html_url=f"{GITHUB}/actions/runs/{run_id}", created_at=at(created),
                  run_started_at=at(start), updated_at=at(59))
    result.update(changes)
    return result


def dump(path, data):
    path.write_text(json.dumps(data), encoding="utf-8")
    return path


class Fixture(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.out = self.root / "output"
        self.cache = self.root / "cache"
        self.cache.mkdir()

    def cache_attempt(self, attempt, jobs, **changes):
        prefix = f"{attempt['id']}-attempt{attempt['run_attempt']}"
        dump(self.cache / f"{prefix}-run.json", attempt)
        dump(self.cache / f"{prefix}-jobs.json", dict({"total_count": len(jobs), "jobs": jobs}, **changes))

    def cli(self, script, *args, error=None):
        result = subprocess.run([sys.executable, "-B", str(HERE / script), *map(str, args)],
                                capture_output=True, text=True, check=False)
        if error is not None:
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(error, result.stderr)
        else:
            self.assertEqual(result.returncode, 0, result.stderr)

    def timing(self, *args, error=None):
        self.cli("ci-timing.py", "--repo", REPO, "--out", self.out, "--offline", self.cache,
                 *args, error=error)
        if error is None:
            return self.read_output("ci-timing.json")

    def read_output(self, name):
        return json.loads((self.out / name).read_bytes())


class TimingTests(Fixture):
    def test_rerun_with_refreshed_inherited_identity_and_cancelled_runner(self):
        first = job(1, "Native Linux | smoke", 1, 3, 10)
        self.cache_attempt(run(101, 1, 0, 1, conclusion="cancelled"), [
            first, job(2, "Native Windows smoke", 2, 3, 12, conclusion="cancelled",
                       runner_name=None, runner_id=0, steps=[]),
        ])
        inherited = dict(first, id=3, created_at=at(22), run_id=101, run_attempt=2)
        self.cache_attempt(run(101, 2, 21, 20, completed_at=at(40)), [
            inherited, job(4, "Native Windows smoke", 22, 25, 35, run_attempt=2),
        ])
        self.cache_attempt(run(101, 3, 45, 46, completed_at=at(50)), [
            dict(inherited, created_at=at(47)),
        ])
        data = self.timing("--run", "101", "--published-at", PUBLISHED)
        first, retry, third = data["runs"]
        self.assertEqual(first["completed_at"], at(12))
        self.assertEqual(first["completed_at_source"], "last_job")
        cancelled = first["jobs"][1]
        self.assertEqual((cancelled["queue_wait_seconds"], cancelled["duration_seconds"],
                          cancelled["active_seconds_this_attempt"]), (10, 9, 0))
        self.assertEqual((retry["wall_seconds"], retry["created_to_completion_seconds"]), (20, 19))
        self.assertEqual(retry["executed_job_seconds"], 10)
        self.assertEqual(retry["completed_at_source"], "workflow_api")
        self.assertEqual(third["executed_job_seconds"], 0)
        for attempt in (retry, third):
            carried = attempt["jobs"][0]
            self.assertEqual(carried["execution"], "inherited")
            self.assertIsNone(carried["queue_wait_seconds"])
            self.assertEqual((carried["original_job_id"], carried["duration_seconds"]), (1, 7))
        self.assertEqual(data["run_spans"], [{"run_id": 101, "last_attempt": 3, "elapsed_seconds": 50}])
        self.assertEqual(data["publication"]["attempts"][1]["from_completed_seconds"], 80)
        markdown = (self.out / "ci-timing.md").read_text()
        self.assertIn("Native Linux &#124; smoke", markdown)
        self.assertNotIn("fixture-runner", (self.out / "ci-timing.json").read_text())

    def test_null_runner_start_and_multiple_runs(self):
        self.cache_attempt(run(101, 1, 0, 0, conclusion="cancelled"), [
            job(1, "Cancelled", 0, None, 9, conclusion="cancelled", runner_name=None, steps=None),
        ])
        self.cache_attempt(run(102, 1, 10, 10, head=TECH), [job(2, "Native macOS", 10, 11, 12)])
        data = self.timing("--run", "101:1", "--run", "102:1")
        cancelled = data["runs"][0]["jobs"][0]
        self.assertIsNone(cancelled["duration_seconds"])
        self.assertEqual(cancelled["queue_wait_seconds"], 9)
        self.assertEqual([attempt["head_sha"] for attempt in data["runs"]], [SOURCE, TECH])

    def test_rejects_mismatched_run_job_and_publication(self):
        self.cache_attempt(run(101, 1, 0, 0), [job(1, "Test", 0, 1, 2, run_id=102)])
        self.timing("--run", "101:1", error="job run mismatch")
        self.cache_attempt(run(101, 1, 0, 0), [job(1, "Test", 0, 1, 2)], total_count=2)
        self.timing("--run", "101", error="job count mismatch")
        self.cache_attempt(run(101, 1, 0, 0), [job(1, "Test", 0, 1, 2)])
        self.cache_attempt(run(101, 2, 10, 10), [job(2, "Test", 11, 1, 3)])
        self.timing("--run", "101", error="job completed before its attempt")
        self.timing("--run", "101:1", "--published-at", at(1), error="timestamp order")
        self.assertFalse(self.out.exists())

    def test_read_only_api_uses_all_job_pages(self):
        timing = importlib.import_module("ci-timing")
        payloads = [run(101, 1, 0, 0), run(101, 1, 0, 0), [
            {"total_count": 2, "jobs": [job(1, "First page", 0, 1, 2)]},
            {"total_count": 2, "jobs": [job(2, "Second page", 0, 1, 3)]},
        ]]
        replies = [subprocess.CompletedProcess([], 0, json.dumps(payload).encode()) for payload in payloads]
        with patch.object(timing.subprocess, "run", side_effect=replies) as invoke:
            data = timing.timing_record(REPO, ["101"], None, None)
        commands = [call.args[0] for call in invoke.call_args_list]
        base = ["gh", "api", "--hostname", "github.com", "--method", "GET"]
        endpoint = f"repos/{REPO}/actions/runs/101"
        self.assertEqual(commands, [
            [*base, endpoint], [*base, f"{endpoint}/attempts/1"],
            [*base, f"{endpoint}/attempts/1/jobs?per_page=100", "--paginate", "--slurp"],
        ])
        self.assertEqual(len(data["runs"][0]["jobs"]), 2)


class EvidenceTests(Fixture):
    def setUp(self):
        super().setUp()
        self.assets = self.root / "assets"
        self.assets.mkdir()
        self.dirs = {}
        self.release = dict(id=9001, draft=False, prerelease=True, tag_name=TAG,
                            target_commitish="main", published_at=PUBLISHED,
                            html_url=f"{GITHUB}/releases/tag/{TAG}", body="Fixture notes\r\n",
                            assets=[], author={"login": "omitted-fixture-login"})
        for platform, extension in [("linux-amd64", "tar.gz"), ("windows-amd64", "zip"),
                                    ("darwin-amd64", "tar.gz"), ("darwin-arm64", "tar.gz")]:
            archive = f"tgsh-open-{TAG}-{platform}.{extension}"
            data = platform.encode()
            sidecar = f"{hashlib.sha256(data).hexdigest()}  {archive}\n".encode()
            for name, contents in [(archive, data), (archive + ".sha256", sidecar)]:
                self.dirs[name] = platform
                (self.assets / name).write_bytes(contents)
                self.release["assets"].append(dict(
                    name=name, state="uploaded", size=len(contents),
                    digest="sha256:" + hashlib.sha256(contents).hexdigest(),
                    browser_download_url=f"{GITHUB}/releases/download/{TAG}/{name}",
                ))
        self.notes = self.root / "notes.md"
        self.notes.write_text("Fixture notes\n")
        self.refs = self.root / "refs"
        self.refs.write_text(f"{SOURCE}\trefs/heads/main\n{TECH}\t{TECH_REF}\n"
                             f"{TAG_OBJECT}\trefs/tags/{TAG}\n{SOURCE}\trefs/tags/{TAG}^{{}}\n")

    def evidence(self, *args, error=None):
        payload = dump(self.root / "release.json", self.release)
        self.cli("evidence.py", "--repo", REPO, "--tag", TAG, "--sha", SOURCE, "--out", self.out,
                 "--assets", self.assets, "--notes", self.notes, "--release", payload, *args, error=error)
        if error is None:
            return self.read_output("RELEASE-EVIDENCE.json")

    def test_report_rejects_double_counted_execution(self):
        self.cache_attempt(run(101, 1, 0, 0), [job(1, "Build", 0, 1, 2)])
        record = self.timing("--run", "101")
        record["runs"][0]["executed_job_seconds"] *= 2
        timing = dump(self.out / "bad-timing.json", record)
        self.evidence("--refs", self.refs, "--timing", timing, error="inconsistent executed job seconds")

    def test_shared_sha_does_not_count_one_workflow_as_two(self):
        self.refs.write_text(self.refs.read_text().replace(TECH, SOURCE))
        for rid, branch in ((101, "main"), (102, TECH_REF.removeprefix("refs/heads/")), (103, None)):
            self.cache_attempt(run(rid, 1, 0, 0, head_branch=branch), [job(rid, "Build", 0, 1, 2)])
        self.timing("--run", "101", "--run", "102", "--run", "103", "--published-at", PUBLISHED)
        evidence = self.evidence("--refs", self.refs, "--technical-ref", TECH_REF,
                                 "--timing", self.out / "ci-timing.json")
        self.assertEqual([row["roles"] for row in evidence["timing"]["runs"]],
                         [["source"], ["technical"], []])
        self.assertEqual(evidence["checks"]["rest_notes"], "normalized")

    def test_historical_branch_target_and_distinct_technical_sha(self):
        self.cache_attempt(run(101, 1, 0, 0), [job(1, "Source", 0, 1, 2)])
        self.cache_attempt(run(102, 1, 3, 3, head=TECH), [job(2, "Versioned", 3, 4, 5)])
        self.timing("--run", "101", "--run", "102", "--published-at", PUBLISHED)
        downloaded = shutil.copytree(self.assets, self.root / "downloaded")
        checks = dump(self.root / "checks.json", dict(
            tag=TAG, source_sha=SOURCE, hosts={"host-a": {"repro": "pass"}, "host-b": {"repro": "fail"}},
        ))
        ci_zip = self.root / "ci.zip"
        with ZipFile(ci_zip, "w") as archive:
            for name, platform in self.dirs.items():
                archive.write(self.assets / name, f"{platform}/{name}")
            archive.writestr("windows-amd64-baseline/tgsh-open-v9.0.0-example-windows-amd64.zip", "baseline")
        evidence = self.evidence("--refs", self.refs, "--technical-ref", TECH_REF,
                                 "--timing", self.out / "ci-timing.json", "--downloads", downloaded,
                                 "--checks", checks, "--ci-zip", ci_zip)
        self.assertEqual(evidence["schema_version"], 1)
        self.assertEqual(evidence["source_sha"], SOURCE)
        self.assertEqual(evidence["annotated_tag_object"], TAG_OBJECT)
        self.assertEqual(evidence["technical_ref"], {"ref": TECH_REF, "sha": TECH})
        self.assertEqual(evidence["release"]["state"], "published")
        self.assertEqual(evidence["release"]["target_verified_by"], "branch_ref")
        self.assertEqual([run["roles"] for run in evidence["timing"]["runs"]], [["source"], ["technical"]])
        self.assertEqual(set(evidence["assets"]), set(self.dirs))
        self.assertEqual(evidence["checks"]["downloaded_assets"], "verified")
        self.assertEqual(evidence["checks"]["local_hosts"]["host-b"]["repro"], "fail")
        encoded = (self.out / "RELEASE-EVIDENCE.json").read_bytes()
        self.assertNotIn(b"omitted-fixture-login", encoded)
        self.assertNotIn(b"Fixture notes", encoded)
        self.assertEqual((self.out / "RELEASE-EVIDENCE.sha256").read_text(),
                         hashlib.sha256(encoded).hexdigest() + "  RELEASE-EVIDENCE.json\n")

    def test_draft_with_partial_evidence(self):
        self.release.update(draft=True, published_at=None, target_commitish=SOURCE,
                            html_url=f"{GITHUB}/releases/tag/untagged-abc")
        evidence = self.evidence()
        self.assertEqual(evidence["release"]["state"], "draft")
        self.assertIsNone(evidence["release"]["published_at"])
        self.assertIsNone(evidence["annotated_tag_object"])
        self.assertIsNone(evidence["timing"])
        self.assertEqual(evidence["checks"]["downloaded_assets"], "unavailable")

    def test_rejects_mismatched_refs_and_timing(self):
        self.evidence(error="release target SHA mismatch")
        correct_refs = self.refs.read_text()
        self.refs.write_text(correct_refs.replace(f"{SOURCE}\trefs/tags/", f"{TECH}\trefs/tags/"))
        self.evidence("--refs", self.refs, error="annotated tag refs do not match")
        self.refs.write_text(correct_refs)
        self.cache_attempt(run(101, 1, 0, 0, head=TECH), [job(1, "Technical", 0, 1, 2)])
        self.timing("--run", "101", "--published-at", PUBLISHED)
        timing = self.out / "ci-timing.json"
        self.evidence("--refs", self.refs, "--timing", timing, error="timing attempt or head SHA mismatch")
        self.release["published_at"] = at(1, minutes=2)
        self.evidence("--refs", self.refs, "--technical-ref", TECH_REF, "--timing", timing,
                      error="timing publication timestamp does not match")

    def test_rejects_asset_notes_and_download_mismatches(self):
        downloads = shutil.copytree(self.assets, self.root / "downloaded")
        (downloads / self.release["assets"][0]["name"]).write_bytes(b"bad")
        self.evidence("--refs", self.refs, "--downloads", downloads, error="downloaded assets do not match")
        self.release["body"] = "Wrong notes"
        self.evidence("--refs", self.refs, error="release notes do not match")
        self.release["body"] = "Fixture notes"
        self.release["assets"][0]["size"] += 1
        self.evidence("--refs", self.refs, error="REST asset metadata mismatch")
        self.release["assets"][0]["size"] -= 1
        sidecar = self.assets / self.release["assets"][1]["name"]
        sidecar.write_text(sidecar.read_text().replace(TAG, "v9.0.0-example"))
        self.evidence("--refs", self.refs, error="checksum sidecar mismatch")
        (self.assets / "windows-installer-baseline.zip").touch()
        self.evidence("--refs", self.refs, error="exactly the eight expected files")


if __name__ == "__main__":
    unittest.main()
