"""Git and GitHub operations used by the release operator."""

import json
import os
import re
import shutil
import subprocess
import tempfile
from pathlib import Path
from urllib.parse import quote, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

from release_checks import (GateError, WORKFLOW, decode_json, fields, file_digest, positive,
                            release_metadata, require, valid_sha)


def command(args, *, data=None, output=subprocess.PIPE, missing=False, env=None):
    child_env = dict(os.environ, GH_PROMPT_DISABLED="1", GH_NO_UPDATE_NOTIFIER="1",
                     GIT_TERMINAL_PROMPT="0", GIT_NO_REPLACE_OBJECTS="1")
    if env:
        child_env.update(env)
    result = subprocess.run(args, input=b"" if data is None else data, stdout=output,
                            stderr=subprocess.PIPE, env=child_env, check=False)
    if missing and result.returncode == 1:
        return None
    if result.returncode:
        # Remote write failures can be ambiguous. Avoid echoing raw server responses.
        status = result.stderr.decode("utf-8", errors="replace")
        http = re.search(r"\bHTTP (\d{3})\b", status)
        detail = f", HTTP {http[1]}" if http else ""
        raise GateError(f"{args[0]} failed (exit {result.returncode}{detail})")
    return result.stdout


def git(*args, **kwargs):
    return command(["git", "--no-optional-locks", *args], **kwargs)


def clean_source(release):
    root = Path(os.fsdecode(git("rev-parse", "--show-toplevel").rstrip(b"\n")))
    require(root.resolve() == Path.cwd(), "Run this command from the checkout root")
    require(not git("status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none"),
            "The checkout must be clean, including untracked files")
    require(git("rev-parse", "--verify", "HEAD").decode().strip() == release.sha and
            git("cat-file", "-t", release.sha).strip() == b"commit",
            "The checkout must be at the exact reviewed commit")


def refs(release):
    return f"refs/tags/{release.tag}", f"refs/heads/{release.branch}"


def local_ref(ref):
    value = git("rev-parse", "--verify", "--quiet", ref, missing=True)
    return value.decode().strip() if value is not None else None


def local_refs(release):
    tag_ref, branch_ref = refs(release)
    tag = local_ref(tag_ref)
    branch = local_ref(branch_ref)
    if tag is not None:
        require(git("cat-file", "-t", tag).strip() == b"tag", "Local tag must be annotated")
        headers = git("cat-file", "-p", tag).splitlines()[:3]
        require(headers == [f"object {release.sha}".encode(), b"type commit",
                            f"tag {release.tag}".encode()],
                "Local tag must directly name the reviewed commit and requested tag")
    if branch is not None:
        require(branch == release.sha, "Local technical branch differs from reviewed source")
    return {tag_ref: tag, branch_ref: branch}


def prepare_refs(release):
    tag_ref, branch_ref = refs(release)
    prepared = local_refs(release)
    if prepared[tag_ref] is None:
        git("-c", "tag.gpgSign=false", "tag", "--annotate", "--message", release.title,
            "--", release.tag, release.sha)
    if prepared[branch_ref] is None:
        git("branch", "--no-track", "--", release.branch, release.sha)
    require(all(local_refs(release).values()), "Missing prepared local refs")


class GitHub:
    def __init__(self, release):
        self.release = release
        self.base = f"repos/{release.repo}"

    def api(self, endpoint, *, method="GET", data=None, output=subprocess.PIPE, octets=False,
            raw_input=None, paginate=False):
        args = ["gh", "api", "--hostname", "github.com", "--method", method,
                "-H", "X-GitHub-Api-Version: 2022-11-28",
                "-H", f"Accept: {'application/octet-stream' if octets else 'application/vnd.github+json'}"]
        payload = None
        if data is not None:
            args.extend(["--input", "-"])
            payload = json.dumps(data).encode("utf-8")
        if raw_input is not None:
            args.extend(["-H", "Content-Type: application/octet-stream", "--input", str(raw_input)])
        if paginate:
            args.extend(["--paginate", "--slurp"])
        return command([*args, endpoint], data=payload, output=output)

    def json(self, suffix, **kwargs):
        return decode_json(self.api(f"{self.base}/{suffix}", **kwargs))

    def remote_refs(self):
        repo = self.release.repo
        urls = {f"https://github.com/{repo}", f"https://github.com/{repo}.git",
                f"git@github.com:{repo}.git", f"ssh://git@github.com/{repo}.git"}
        for args in (["--all"], ["--push", "--all"]):
            result = git("remote", "get-url", *args, "origin").decode().splitlines()
            require(len(result) == 1 and result[0] in urls, "origin must match the selected GitHub repository")
        tag, branch = refs(self.release)
        patterns = {tag, f"{tag}^{{}}", branch, "refs/heads/main"}
        result = {}
        for line in git("ls-remote", "origin", *sorted(patterns)).decode().splitlines():
            sha, separator, ref = line.partition("\t")
            require(separator and valid_sha(sha) and ref in patterns and ref not in result,
                    "Unexpected remote ref advertisement")
            result[ref] = sha
        require(result.get("refs/heads/main") == self.release.sha,
                "Remote main differs from the reviewed commit")
        return result

    def verify_refs(self):
        refs_now = self.remote_refs()
        _, branch = refs(self.release)
        self.verify_tag(refs_now)
        require(refs_now.get(branch) == self.release.sha,
                "Remote technical branch must point to the reviewed SHA")
        return refs_now

    def verify_tag(self, refs_now):
        tag, _ = refs(self.release)
        tag_sha = refs_now.get(tag)
        require(tag_sha and refs_now.get(f"{tag}^{{}}") == self.release.sha,
                "Remote tag must be annotated and peel to the reviewed SHA")
        obj = self.json(f"git/tags/{tag_sha}")
        fields(obj, "Remote annotated tag", tag=self.release.tag, sha=tag_sha)
        fields(obj.get("object"), "Remote tag target", type="commit", sha=self.release.sha)

    def draft_refs(self):
        remote = self.remote_refs()
        tag, _ = refs(self.release)
        if tag in remote:
            self.verify_tag(remote)

    def push_refs(self):
        local = local_refs(self.release)
        require(all(local.values()), "Prepare the local annotated tag and technical branch first")
        remote = self.remote_refs()
        for ref, sha in local.items():
            require(remote.get(ref, sha) == sha, f"Remote ref already exists with a different value: {ref}")
        new = {ref: sha for ref, sha in local.items() if ref not in remote}
        if new:
            # Git checks the advertised old value again on the server. Refuse an
            # advertised existing ref even if the update would be a fast-forward.
            with tempfile.TemporaryDirectory() as work:
                source = Path(__file__).with_name("release_create_only.py")
                hook = Path(work) / "pre-push"
                shutil.copyfile(source, hook)
                hook.chmod(0o700)
                git("-c", f"core.hooksPath={work}", "-c", "push.recurseSubmodules=no",
                    "push", "--atomic", "--no-follow-tags", "origin",
                    *(f"{sha}:{ref}" for ref, sha in new.items()),
                    env={"TGSH_RELEASE_NEW_REFS": json.dumps(new)})
        verified = self.verify_refs()
        require(all(verified.get(ref) == sha for ref, sha in local.items()),
                "Remote refs differ from the prepared local refs")

    def dispatch(self):
        self.verify_refs()
        self.api(f"{self.base}/actions/workflows/{WORKFLOW.rsplit('/', 1)[1]}/dispatches",
                 method="POST", data={"ref": self.release.branch, "inputs": {
                     "release_tag": self.release.tag, "expected_sha": self.release.sha}})

    def create_draft(self, body):
        self.draft_refs()
        pages = self.json("releases?per_page=100", paginate=True)
        require(isinstance(pages, list) and pages, "Invalid release listing")
        for page in pages:
            require(isinstance(page, list), "Invalid release listing page")
            for row in page:
                require(isinstance(row, dict) and isinstance(row.get("tag_name"), str)
                        and positive(row.get("id")), "Invalid entry in release listing")
                require(row["tag_name"] != self.release.tag,
                        f"A release with this tag already exists (ID {row['id']})")
        draft = self.json("releases", method="POST", data={
            "tag_name": self.release.tag, "target_commitish": self.release.sha,
            "name": self.release.title, "body": body, "draft": True, "prerelease": True,
            "generate_release_notes": False, "make_latest": "false"})
        require(isinstance(draft, dict) and positive(draft.get("id")), "Invalid new draft ID")
        release_metadata(draft, self.release, draft["id"], body, {}, complete=False)
        return draft["id"]

    def draft(self, release_id, body, assets, *, complete=True):
        response = self.json(f"releases/{release_id}")
        return release_metadata(response, self.release, release_id, body, assets, complete=complete)

    def download_draft(self, uploaded, assets):
        for name, asset_id in uploaded.items():
            with tempfile.TemporaryFile() as output:
                self.api(f"{self.base}/releases/assets/{asset_id}", octets=True, output=output)
                output.seek(0)
                assets[name].compare(output)

    def upload(self, release_id, body, assets):
        uploaded = self.draft(release_id, body, assets, complete=False)
        self.download_draft(uploaded, assets)
        with tempfile.TemporaryDirectory() as work:
            for name in sorted(assets.keys() - uploaded.keys()):
                asset = assets[name]
                staged = Path(work) / name
                shutil.copyfile(asset.path, staged)
                with staged.open("rb") as stream:
                    require(file_digest(stream, asset.size) == asset.digest, f"Reviewed asset changed: {name}")
                require(self.draft(release_id, body, assets, complete=False) == uploaded,
                        "Draft asset metadata changed during upload")
                row = decode_json(self.api(
                    f"https://uploads.github.com/{self.base}/releases/{release_id}/assets"
                    f"?name={quote(name, safe='')}", method="POST", raw_input=staged))
                fields(row, name, name=name, state="uploaded", size=asset.size)
                require(positive(row.get("id")), "Invalid uploaded asset ID")
                uploaded[name] = row["id"]
                staged.unlink()
        self.check_draft(release_id, body, assets)

    def check_draft(self, release_id, body, assets):
        uploaded = self.draft(release_id, body, assets)
        self.download_draft(uploaded, assets)
        require(self.draft(release_id, body, assets) == uploaded, "Draft asset metadata changed")
        return uploaded

    def publish(self, release_id, body, assets):
        data = self.json(f"releases/{release_id}", method="PATCH",
                         data={"draft": False, "prerelease": True, "make_latest": "false"})
        release_metadata(data, self.release, release_id, body, assets, draft=False)


class AssetRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        url = urlsplit(newurl)
        require(url.scheme == "https" and url.netloc in {
            "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com",
            "github-releases.githubusercontent.com"}, "Unexpected public download redirect")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise GateError("Unexpected redirect for the public release page or metadata")


def public_get(url, *, asset=False):
    opener = build_opener(ProxyHandler({}), AssetRedirect() if asset else NoRedirect())
    headers = {"User-Agent": "tgsh-open-release-operator", "Accept-Encoding": "identity"}
    return opener.open(Request(url, headers=headers), timeout=60)


def verify_public(release, release_id, body, assets, save_to=None):
    api = f"https://api.github.com/repos/{release.repo}/releases/tags/{quote(release.tag, safe='')}"
    with public_get(api) as response:
        require(response.status == 200, "Public release metadata is unavailable")
        data = decode_json(response.read())
    uploaded = release_metadata(data, release, release_id, body, assets, draft=False)
    with public_get(release.url) as response:
        require(response.status == 200, "Public release page is unavailable")
    if save_to is not None:
        save_to.mkdir(mode=0o700)
        downloads = save_to / "downloaded"
        downloads.mkdir(mode=0o700)
    for name in uploaded:
        with public_get(release.asset_url(name), asset=True) as response:
            require(response.status == 200, f"Public download is unavailable: {name}")
            if save_to is None:
                assets[name].compare(response)
            else:
                with (downloads / name).open("xb") as dest:
                    assets[name].compare(response, dest)
    if save_to is not None:
        # Metadata is the completion marker. Preserve partial transfers for diagnosis.
        with (save_to / "release.json").open("x", encoding="utf-8") as file:
            json.dump(data, file, ensure_ascii=False, indent=2)
            file.write("\n")
