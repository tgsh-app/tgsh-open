"""Offline release operator tests using isolated synthetic evidence."""

import contextlib
import copy
import hashlib
import io
import itertools
import json
import os
import shutil
import stat
import tempfile
import unittest
import warnings
import zipfile
from pathlib import Path
from unittest.mock import patch

import release
import release_create_only
from release_checks import (BUILD, GUARD, TARGETS, WORKFLOW, GateError, Release, approval,
                            checksum_line, ci_metadata, ci_zip, compare_directory, release_metadata,
                            reviewed_assets)
from release_remote import GitHub, refs


def write_json(path, data):
    path.write_text(json.dumps(data), encoding="utf-8")
    return path


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.work = Path(temporary.name)
        self.review = Release("example-owner/tgsh-open", "v42.7.3-rc.test", hashlib.sha1(b"review").hexdigest())
        ids = itertools.count(1)
        self.release_id, self.run_id, repo_id, artifact_id = (next(ids) for _ in range(4))
        self.attempt = 2
        self.asset_dir = self.work / "assets"
        self.asset_dir.mkdir()
        self.downloads = self.work / "downloaded"
        self.notes = self.work / "notes.md"
        self.body = "Reviewed ☃\r\n\r\n"
        self.notes.write_bytes(self.body.encode())
        self.entries = {}
        for target, name in self.review.archives().items():
            data = f"synthetic release bytes for {target}".encode()
            sidecar = checksum_line(name, hashlib.sha256(data).hexdigest())
            for basename, bytes_ in ((name, data), (name + ".sha256", sidecar)):
                (self.asset_dir / basename).write_bytes(bytes_)
                self.entries[f"{target}/{basename}"] = bytes_
        shutil.copytree(self.asset_dir, self.downloads)
        baseline = f"tgsh-open-v0.0.0-ci-{self.review.sha}-windows-amd64.zip"
        data = b"synthetic Windows baseline"
        self.entries[f"windows-amd64-baseline/{baseline}"] = data
        self.entries[f"windows-amd64-baseline/{baseline}.sha256"] = checksum_line(
            baseline, hashlib.sha256(data).hexdigest())
        self.assets = reviewed_assets(self.review, self.asset_dir)
        self.draft = {
            "url": f"https://api.github.com/repos/{self.review.repo}/releases/{self.release_id}",
            "id": self.release_id, "tag_name": self.review.tag, "target_commitish": self.review.sha,
            "name": self.review.title, "body": self.body, "draft": True, "prerelease": True,
            "published_at": None, "assets": [
                {"id": next(ids), "name": n, "size": a.size, "state": "uploaded",
                 "digest": f"sha256:{a.digest}", "browser_download_url": self.review.asset_url(n)}
                for n, a in self.assets.items()
            ],
        }
        repository = {"id": repo_id, "full_name": self.review.repo}
        self.run = {
            "id": self.run_id, "run_attempt": self.attempt, "head_sha": self.review.sha,
            "head_branch": self.review.branch, "path": WORKFLOW, "event": "workflow_dispatch",
            "status": "completed", "conclusion": "success", "repository": repository,
            "head_repository": dict(repository), "run_started_at": "2025-01-02T03:04:05Z",
        }

        def job(name, runner, *steps):
            return {"name": name, "id": next(ids), "run_id": self.run_id, "run_attempt": self.attempt,
                    "head_sha": self.review.sha, "status": "completed", "conclusion": "success",
                    "started_at": "2025-01-02T03:04:06Z", "completed_at": "2025-01-02T03:05:12Z",
                    "labels": [runner], "runner_group_name": "GitHub Actions", "steps": [
                        {"name": step, "status": "completed", "conclusion": "success"}
                        for step in (GUARD, *steps)
                    ]}

        jobs = [job(BUILD, "ubuntu-24.04", "Validate release dispatch", "Run Python release tests",
                    "Check injected FloodWait and repair scenarios", "Run Go tests", "Build all four candidates offline",
                    "Build Windows installer baseline offline", "Check packaged CLI scenarios",
                    "Transfer candidates within this run")]
        for target, (runner, _) in TARGETS.items():
            steps = ["Check packaged candidate"]
            if target == "windows-amd64":
                steps += ["Require Windows ACL and installer tests"]
            jobs.append(job(f"Native smoke / {runner} / {target}", runner, *steps))
        self.jobs = {"total_count": len(jobs), "jobs": jobs}
        self.artifact = {
            "name": f"candidates-{self.attempt}", "id": artifact_id, "expired": False,
            "workflow_run": {"id": self.run_id, "head_sha": self.review.sha,
                             "head_branch": self.review.branch, "repository_id": repo_id,
                             "head_repository_id": repo_id},
        }
        self.artifacts = {"total_count": 1, "artifacts": [self.artifact]}
        self.zip = self.work / "candidates.zip"
        self.make_zip(self.entries.items())

    def make_zip(self, entries):
        with zipfile.ZipFile(self.zip, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            for name, data in entries:
                archive.writestr(name, data)
        data = self.zip.read_bytes()
        self.artifact.update(size_in_bytes=len(data), digest=f"sha256:{hashlib.sha256(data).hexdigest()}")

    def cli(self, name, *extra):
        args = [name, "--repo", self.review.repo, "--tag", self.review.tag, "--sha", self.review.sha,
                *map(str, extra)]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            return release.main(args)

    def inputs(self):
        return ["--release-id", self.release_id, "--notes", self.notes, "--assets", self.asset_dir]

    def ci_inputs(self):
        return ["--run-id", self.run_id, "--attempt", self.attempt]

    def owner(self, scope):
        data = dict(scope=scope, repo=self.review.repo, tag=self.review.tag, sha=self.review.sha)
        if scope == "publish":
            data["release_id"] = self.release_id
        return write_json(self.work / "owner.json", data)

    def gate(self):
        return ci_metadata(self.run, self.jobs, self.artifacts, self.review, self.run_id, self.attempt)

    def test_exact_release_metadata_and_downloads(self):
        def check(data):
            return release_metadata(data, self.review, self.release_id, self.body, self.assets)

        self.assertEqual(len(check(self.draft)), 8)
        compare_directory(self.downloads, self.assets)
        for key, value in {
            "url": "https://api.github.com/repos/other/tgsh-open/releases/1",
            "body": self.body.replace("\r\n", "\n"), "id": str(self.release_id),
            "draft": False, "prerelease": 1, "published_at": "", "target_commitish": "main",
        }.items():
            with self.subTest(key=key), self.assertRaises(GateError):
                check(dict(self.draft, **{key: value}))
        for key, value in {"digest": "sha256:garbage", "state": "starter",
                           "name": "../wrong.zip", "size": True}.items():
            altered = copy.deepcopy(self.draft)
            altered["assets"][0][key] = value
            with self.subTest(asset_key=key), self.assertRaises(GateError):
                check(altered)
        name = next(iter(self.assets))
        (self.downloads / name).write_bytes(b"tampered")
        with self.assertRaises(GateError):
            compare_directory(self.downloads, self.assets)

    def test_tampered_reviewed_files_and_sidecar(self):
        name = next(iter(self.review.archives().values()))
        path = self.asset_dir / name
        original = path.read_bytes()
        path.write_bytes(b"tampered")
        with self.assertRaises(GateError):
            reviewed_assets(self.review, self.asset_dir)
        path.write_bytes(original)
        (self.asset_dir / (name + ".sha256")).write_bytes(b"tampered")
        with self.assertRaises(GateError):
            reviewed_assets(self.review, self.asset_dir)

    def test_published_metadata_checks_browser_urls(self):
        data = dict(self.draft, draft=False, html_url=self.review.url, published_at="2024-01-01T00:00:00Z")
        release_metadata(data, self.review, self.release_id, self.body, self.assets, draft=False)
        data["assets"][0]["browser_download_url"] = "https://example.invalid/asset"
        with self.assertRaises(GateError):
            release_metadata(data, self.review, self.release_id, self.body, self.assets, draft=False)

    def test_ci_full_attempt_and_zip(self):
        previous = dict(self.artifact, id=self.artifact["id"] + 1, name="candidates-1", expired=True)
        self.artifacts["artifacts"].append(previous)
        self.artifacts["total_count"] += 1
        ci_zip(self.zip, self.gate(), self.review, self.assets)

    def test_ci_wrong_run_metadata(self):
        for key, value in {
            "head_sha": hashlib.sha1(b"different commit").hexdigest(), "head_branch": "main",
            "event": "push", "path": ".github/workflows/other.yml", "id": self.run_id + 1,
            "run_attempt": self.attempt - 1, "conclusion": "failure",
            "head_repository": {"id": self.run["repository"]["id"] + 1, "full_name": self.review.repo},
            "repository": {"id": self.run["repository"]["id"], "full_name": "other-owner/tgsh-open"},
        }.items():
            run = dict(self.run, **{key: value})
            with self.subTest(key=key), self.assertRaises(GateError):
                ci_metadata(run, self.jobs, self.artifacts, self.review, self.run_id, self.attempt)

    def test_partial_rerun_wrong_runner_and_failed_steps(self):
        for updates in ({"started_at": "2025-01-01T22:00:00Z", "completed_at": "2025-01-01T22:04:00Z"},
                        {"started_at": None}, {"run_attempt": self.attempt - 1}, {"labels": ["self-hosted"]},
                        {"runner_group_name": "Default"}, {"conclusion": "failure"}, {"head_sha": "other"}):
            jobs = copy.deepcopy(self.jobs)
            jobs["jobs"][-1].update(updates)
            with self.subTest(updates=updates), self.assertRaises(GateError):
                ci_metadata(self.run, jobs, self.artifacts, self.review, self.run_id, self.attempt)
        for step in (GUARD, "Run Python release tests", "Check injected FloodWait and repair scenarios",
                     "Check packaged CLI scenarios", "Require Windows ACL and installer tests"):
            jobs = copy.deepcopy(self.jobs)
            for job in jobs["jobs"]:
                for row in job["steps"]:
                    if row["name"] == step:
                        row["conclusion"] = "skipped"
            with self.subTest(step=step), self.assertRaises(GateError):
                ci_metadata(self.run, jobs, self.artifacts, self.review, self.run_id, self.attempt)

    def test_ci_invalid_artifact_metadata(self):
        for key, value in {"expired": True, "name": "candidates-1", "digest": "sha256:xyz",
                           "workflow_run": dict(self.artifact["workflow_run"], head_branch="main")}.items():
            artifact = dict(self.artifact, **{key: value})
            with self.subTest(key=key), self.assertRaises(GateError):
                ci_metadata(self.run, self.jobs, {"artifacts": [artifact], "total_count": 1},
                            self.review, self.run_id, self.attempt)

    def test_untrusted_zip_members_and_digest(self):
        with self.assertRaises(GateError):
            ci_zip(self.zip, dict(self.gate(), digest="sha256:" + "0" * 64), self.review, self.assets)
        entries = list(self.entries.items())
        name, data = entries[0]
        link = zipfile.ZipInfo(name)
        link.create_system = 3
        link.external_attr = (stat.S_IFLNK | 0o777) << 16
        variants = [[("../wrong", data), *entries[1:]], [(link, data), *entries[1:]],
                    [entries[1], *entries[1:]], [(name, b"x" * len(data)), *entries[1:]]]
        for files in variants:
            with self.subTest(first=files[0][0]), warnings.catch_warnings():
                warnings.simplefilter("ignore", UserWarning)
                self.make_zip(files)
                with self.assertRaises(GateError):
                    ci_zip(self.zip, self.gate(), self.review, self.assets)

    def test_replay_never_accesses_git_or_network(self):
        metadata = write_json(self.work / "release.json", self.draft)
        for name in ("run", "jobs", "artifacts"):
            write_json(self.work / f"{name}.json", getattr(self, name))
        with patch("release.clean_source", side_effect=AssertionError), patch("release.GitHub", side_effect=AssertionError):
            inputs = ["--response", metadata, "--downloaded", self.downloads,
                      "--ci-dir", self.work, *self.ci_inputs(), *self.inputs()]
            self.assertEqual(self.cli("replay", *inputs), 0)
            (self.downloads / next(iter(self.assets))).write_bytes(b"tampered")
            self.assertEqual(self.cli("replay", *inputs), 1)

    def test_invalid_ref_inputs(self):
        for tag in ("v9", "v09.2.3", f"v0.0.0-ci-{self.review.sha}", "-bad", "v1..2", "v1.lock", "v1/other", "v1."):
            with self.subTest(tag=tag), self.assertRaises(GateError):
                Release(self.review.repo, tag, self.review.sha)
        for sha in ("main", self.review.sha[:8], self.review.sha.upper(), "g" * 40):
            with self.subTest(sha=sha), self.assertRaises(GateError):
                Release(self.review.repo, self.review.tag, sha)

    def test_wrong_owner_scope_and_coordinates(self):
        path = self.owner("public-refs")
        approval(path, "public-refs", self.review)
        with self.assertRaises(GateError):
            approval(path, "publish", self.review, self.release_id)
        path = self.owner("publish")
        approval(path, "publish", self.review, self.release_id)
        with self.assertRaises(GateError):
            approval(path, "publish", self.review, self.release_id + 1)
        for key in ("repo", "sha", "tag"):
            data = json.loads(path.read_text())
            data[key] = "wrong"
            with self.subTest(key=key), self.assertRaises(GateError):
                approval(write_json(self.work / f"{key}.json", data),
                         "publish", self.review, self.release_id)

    def test_preview_and_wrong_approval_never_connect(self):
        with patch("release.clean_source"), patch("release.GitHub", side_effect=AssertionError), \
                patch("release.prepare_refs", side_effect=AssertionError), \
                patch("release.build_assets", side_effect=AssertionError):
            for name, inputs in {
                "create-draft": ["--notes", self.notes], "prepare-refs": [],
                "build": ["--output", self.work / "new"], "push-refs": [],
                "dispatch": [], "upload": self.inputs(), "publish": [*self.inputs(), *self.ci_inputs()],
            }.items():
                with self.subTest(name=name):
                    self.assertEqual(self.cli(name, *inputs), 0)
            self.assertEqual(self.cli("push-refs", "--apply", "--approval", self.owner("publish")), 1)
            self.assertEqual(self.cli("publish", *self.inputs(), *self.ci_inputs(), "--apply"), 1)

    def test_publish_refuses_red_ci_and_authorizes_only_exact_patch(self):
        args = [*self.inputs(), *self.ci_inputs(), "--apply", "--approval", self.owner("publish")]
        with patch("release.clean_source"), patch("release.GitHub") as factory, \
                patch("release.verify_public") as verify:
            client = factory.return_value
            client.verify_refs.return_value = {"synthetic": self.review.sha}
            client.draft.return_value = client.check_draft.return_value
            client.json.return_value = dict(self.run, conclusion="failure")
            self.assertEqual(self.cli("publish", *args), 1)
            client.publish.assert_not_called()
            verify.assert_not_called()
            client.json.return_value = self.run
            with patch("release.live_ci"):
                self.assertEqual(self.cli("publish", *args), 0)
            client.publish.assert_called_once_with(self.release_id, self.body, self.assets)
            verify.assert_called_once()

        client = GitHub(self.review)
        data = dict(self.draft, draft=False, html_url=self.review.url, published_at="2024-01-01T00:00:00Z")
        with patch.object(client, "json", return_value=data) as api:
            client.publish(self.release_id, self.body, self.assets)
        api.assert_called_once_with(f"releases/{self.release_id}", method="PATCH",
                                    data={"draft": False, "prerelease": True, "make_latest": "false"})

    def test_create_draft_on_reviewed_commit_without_tag(self):
        client = GitHub(self.review)
        with patch.object(client, "remote_refs", return_value={"refs/heads/main": self.review.sha}), \
                patch.object(client, "json", side_effect=[[[]], dict(self.draft, assets=[])]) as api:
            self.assertEqual(client.create_draft(self.body), self.release_id)
        listing, creation = api.call_args_list
        self.assertEqual(listing.args, ("releases?per_page=100",))
        self.assertEqual(creation.kwargs["data"]["target_commitish"], self.review.sha)
        self.assertIs(creation.kwargs["data"]["draft"], True)
        self.assertEqual(creation.kwargs["data"]["body"], self.body)
        with patch.object(client, "remote_refs", return_value={}), \
                patch.object(client, "json", return_value=[[self.draft]]) as api:
            with self.assertRaises(GateError):
                client.create_draft(self.body)
            self.assertEqual(api.call_count, 1)

    def test_upload_resumes_one_missing_file_without_overwrite(self):
        client = GitHub(self.review)
        *prior, missing = self.draft["assets"]
        subset = dict(self.draft, assets=prior)
        writes = []

        def fake_api(endpoint, **kwargs):
            if kwargs.get("method") == "POST":
                writes.append(endpoint)
                self.assertEqual(kwargs["raw_input"].read_bytes(),
                                 self.assets[missing["name"]].path.read_bytes())
                return json.dumps(missing).encode()
            asset_id = int(endpoint.rsplit("/", 1)[1])
            row = next(item for item in self.draft["assets"] if item["id"] == asset_id)
            kwargs["output"].write(self.assets[row["name"]].path.read_bytes())

        with patch.object(client, "api", side_effect=fake_api), \
                patch.object(client, "json", side_effect=[subset, subset, self.draft, self.draft]):
            client.upload(self.release_id, self.body, self.assets)
        self.assertEqual(len(writes), 1)
        self.assertTrue(writes[0].endswith(f"?name={missing['name']}"))

    def test_dispatch_uses_reviewed_branch_and_workflow_inputs(self):
        client = GitHub(self.review)
        with patch.object(client, "verify_refs") as verify, patch.object(client, "api") as api:
            client.dispatch()
        verify.assert_called_once()
        api.assert_called_once_with(f"{client.base}/actions/workflows/release-candidates.yml/dispatches",
                                    method="POST", data={"ref": self.review.branch, "inputs": {
                                        "release_tag": self.review.tag, "expected_sha": self.review.sha}})

    def test_anonymous_downloads_can_be_replayed_and_are_never_overwritten(self):
        from release_remote import verify_public

        saved = self.work / "public"
        result = dict(self.draft, draft=False, html_url=self.review.url, published_at="2025-01-03T00:00:00Z")
        responses = {self.review.asset_url(n): a.path.read_bytes() for n, a in self.assets.items()}

        def read(url, *, asset=False):
            if asset:
                data = responses[url]
            elif url == self.review.url:
                data = b"public page"
            else:
                self.assertEqual(url, f"https://api.github.com/repos/{self.review.repo}/releases/tags/{self.review.tag}")
                data = json.dumps(result).encode()
            stream = io.BytesIO(data)
            stream.status = 200
            return stream

        with patch("release_remote.public_get", side_effect=read):
            args = (self.review, self.release_id, self.body, self.assets)
            verify_public(*args, saved)
            with self.assertRaises(FileExistsError):
                verify_public(*args, saved)
            self.assertEqual(self.cli("replay", *self.inputs(), "--published", "--response",
                                      saved / "release.json", "--downloaded", saved / "downloaded"), 0)
            responses[next(iter(responses))] = b"truncated"
            with self.assertRaises(GateError):
                verify_public(*args, self.work / "broken")
            self.assertFalse((self.work / "broken/release.json").exists())

    def test_ref_peel_and_create_only_hook(self):
        client = GitHub(self.review)
        tag, branch = refs(self.review)
        tag_sha = hashlib.sha1(b"annotated-tag").hexdigest()
        advertised = {tag: tag_sha, f"{tag}^{{}}": self.review.sha, branch: self.review.sha}
        obj = {"tag": self.review.tag, "sha": tag_sha, "object": {"type": "commit", "sha": self.review.sha}}
        with patch.object(client, "remote_refs", return_value=advertised), \
                patch.object(client, "json", return_value=obj):
            self.assertEqual(client.verify_refs(), advertised)
            del advertised[f"{tag}^{{}}"]
            with self.assertRaises(GateError):
                client.verify_refs()
        with patch.dict(os.environ, {"TGSH_RELEASE_NEW_REFS": json.dumps({branch: self.review.sha})}):
            for old, expected in (("0" * len(self.review.sha), 0), (tag_sha, 1)):
                with patch("sys.stdin", io.StringIO(f"local {self.review.sha} {branch} {old}\n")):
                    self.assertEqual(release_create_only.main(), expected)


if __name__ == "__main__":
    unittest.main()
