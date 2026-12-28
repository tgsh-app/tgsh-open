#!/usr/bin/env python3
"""Operate and verify a tgsh-open stock prerelease."""

import argparse
import hashlib
import sys
import tempfile
import zipfile
from pathlib import Path

# Keeping the checkout clean also applies to the operator's own imports.
sys.dont_write_bytecode = True

from release_checks import (GateError, Release, approval, ci_metadata, ci_zip, compare_directory,
                            notes_body, read_json, release_metadata, require, reviewed_assets, run_metadata)
from release_remote import GitHub, clean_source, command, local_refs, prepare_refs, verify_public


def identifier(value):
    if len(value) > 19 or not value.isascii() or not value.isdecimal() or not 1 <= int(value) < 2**63:
        raise argparse.ArgumentTypeError("expected a positive numeric ID or attempt")
    return int(value)


def parser():
    cli = argparse.ArgumentParser(
        description=__doc__, epilog="Use COMMAND --help for its arguments. Mutations default to a local preview.",
        allow_abbrev=False)
    actions = cli.add_subparsers(dest="action", required=True)

    def action(name, help_text, *, local=False, write=False, scope=False, draft=False,
               notes=False, assets=False, ci=False):
        sub = actions.add_parser(name, help=help_text, description=help_text, allow_abbrev=False)
        sub.add_argument("--repo", required=True, metavar="OWNER/tgsh-open", help="GitHub repository")
        sub.add_argument("--tag", required=True, help="stock version tag")
        sub.add_argument("--sha", required=True, help="full reviewed commit object ID")
        if write or local:
            sub.add_argument("--apply", action="store_true", help="execute this command's mutations")
        if scope:
            sub.add_argument("--approval", type=Path, help="owner approval JSON for this scope")
        if draft:
            sub.add_argument("--release-id", required=True, type=identifier, help="reviewed release ID")
        if notes:
            sub.add_argument("--notes", required=True, type=Path, help="reviewed UTF-8 release notes")
        if assets:
            sub.add_argument("--assets", required=True, type=Path, help="directory of eight reviewed stock files")
        if ci:
            sub.add_argument("--run-id", required=True, type=identifier, help="selected hosted workflow run ID")
            sub.add_argument("--attempt", required=True, type=identifier, help="selected workflow run attempt")
        return sub

    preflight = action("preflight", "Check the local checkout and preview the selected release.")
    preflight.add_argument("--notes", type=Path)
    preflight.add_argument("--assets", type=Path)
    action("prepare-refs", "Create the local annotated tag and technical branch.", local=True)
    build = action("build", "Build all four versioned stock archives and their sidecars.", local=True)
    build.add_argument("--output", required=True, type=Path, help="new directory under an existing parent")
    action("push-refs", "Create the prepared public refs with owner approval.", write=True, scope=True)
    action("dispatch", "Dispatch versioned CI from the verified technical branch.", write=True, scope=True)
    action("create-draft", "Create a prerelease draft on the reviewed SHA.", write=True, notes=True)
    action("upload", "Upload missing stock files to the reviewed draft.", write=True, draft=True,
           notes=True, assets=True)
    action("check-draft", "Verify the live draft and download and compare all eight files.",
           draft=True, notes=True, assets=True)
    action("check-refs", "Verify the remote annotated tag, technical branch and main.")
    action("check-ci", "Verify the exact hosted run attempt and its candidate ZIP.", assets=True, ci=True)
    action("publish", "Publish the existing reviewed draft after all live gates.",
           write=True, scope=True, draft=True, notes=True, assets=True, ci=True)
    public = action("verify-public", "Verify the prerelease and all downloads anonymously.",
           draft=True, notes=True, assets=True)
    public.add_argument("--save-to", type=Path, help="new directory for release.json and downloaded files")
    replay = action("replay", "Replay release and optional CI checks entirely offline.",
                    draft=True, notes=True, assets=True)
    replay.add_argument("--response", required=True, type=Path, help="local GitHub release response JSON")
    replay.add_argument("--downloaded", required=True, type=Path, help="directory of eight downloaded files")
    replay.add_argument("--published", action="store_true", help="expect a published prerelease")
    replay.add_argument("--ci-dir", type=Path, help="directory with run.json, jobs.json, artifacts.json, candidates.zip")
    replay.add_argument("--run-id", type=identifier)
    replay.add_argument("--attempt", type=identifier)
    return cli


def build_assets(release, output):
    # The same entry point as the two-host rehearsal. No refs in the operator clone.
    command(["bash", "scripts/release/stage-tag.sh", release.tag, release.sha, str(output)],
            output=None)
    reviewed_assets(release, output / "assets")


def live_ci(github, release, args, assets):
    prefix = f"actions/runs/{args.run_id}"
    run = github.json(prefix)
    run_metadata(run, release, args.run_id, args.attempt)
    jobs = github.json(f"{prefix}/attempts/{args.attempt}/jobs?per_page=100")
    artifacts = github.json(f"{prefix}/artifacts?per_page=100")
    artifact = ci_metadata(run, jobs, artifacts, release, args.run_id, args.attempt)
    with tempfile.TemporaryDirectory() as work:
        path = Path(work) / "candidates.zip"
        with path.open("wb") as stream:
            github.api(f"{github.base}/actions/artifacts/{artifact['id']}/zip", output=stream)
        ci_zip(path, artifact, release, assets)
    run_metadata(github.json(prefix), release, args.run_id, args.attempt)


def replay(args, release, body, assets):
    ci_requested = (args.ci_dir, args.run_id, args.attempt)
    require(all(ci_requested) or not any(ci_requested),
            "Use --ci-dir, --run-id and --attempt together")
    release_metadata(read_json(args.response), release, args.release_id,
                     body, assets, draft=not args.published)
    compare_directory(args.downloaded, assets)
    if args.ci_dir:
        evidence = [read_json(args.ci_dir / f"{name}.json") for name in ("run", "jobs", "artifacts")]
        artifact = ci_metadata(*evidence, release, args.run_id, args.attempt)
        ci_zip(args.ci_dir / "candidates.zip", artifact, release, assets)


def operate(args):
    release = Release(args.repo, args.tag, args.sha)
    verb = args.action
    if verb != "replay":
        clean_source(release)
    body = notes_body(args.notes) if getattr(args, "notes", None) is not None else None
    assets = reviewed_assets(release, args.assets) if getattr(args, "assets", None) is not None else None
    if verb == "replay":
        replay(args, release, body, assets)
        print(f"Offline replay passed for release {args.release_id} ({release.tag}).")
        return

    if hasattr(args, "approval") and (args.apply or args.approval is not None):
        publication = verb == "publish"
        approval(args.approval, "publish" if publication else "public-refs", release,
                 release_id=args.release_id if publication else None)

    print(f"{verb}: {release.repo} {release.tag} {release.sha} ({release.branch})", flush=True)
    if hasattr(args, "apply") and not args.apply:
        for name in ("release_id", "run_id", "attempt", "output"):
            value = getattr(args, name, None)
            if value is not None:
                print(f"{name}: {value}")
        if body is not None:
            print(f"Notes SHA-256: {hashlib.sha256(body.encode('utf-8')).hexdigest()}")
        for name, asset in (assets or {}).items():
            print(f"{asset.digest}  {name}")
        print("Preview only. Pass --apply to execute this command.")
        return
    if verb == "preflight":
        local_refs(release)
        if body is not None:
            print(f"Notes SHA-256: {hashlib.sha256(body.encode('utf-8')).hexdigest()}")
        if assets:
            for name, asset in assets.items():
                print(f"{asset.digest}  {name}")
        print("Local preflight passed.")
        return
    if verb == "prepare-refs":
        prepare_refs(release)
        print("Local refs verified.")
        return
    if verb == "build":
        build_assets(release, args.output)
        print(f"Eight stock files verified in {args.output / 'assets'}.")
        return
    if verb == "verify-public":
        verify_public(release, args.release_id, body, assets, args.save_to)
        print(f"Anonymous verification passed for {release.url} (eight assets).")
        return

    github = GitHub(release)
    if verb == "push-refs":
        github.push_refs()
    elif verb == "dispatch":
        github.dispatch()
        print("Dispatch accepted. Record the resulting run ID and attempt in Actions.")
    elif verb == "create-draft":
        print(f"Draft release ID: {github.create_draft(body)}")
    elif verb == "upload":
        github.draft_refs()
        github.upload(args.release_id, body, assets)
    elif verb == "check-draft":
        github.check_draft(args.release_id, body, assets)
    elif verb == "check-refs":
        github.verify_refs()
    elif verb == "check-ci":
        github.verify_refs()
        live_ci(github, release, args, assets)
        print(f"Run {args.run_id}, attempt {args.attempt}: five jobs and eight stock files verified.")
    elif verb == "publish":
        before = github.verify_refs()
        draft = github.check_draft(args.release_id, body, assets)
        live_ci(github, release, args, assets)
        clean_source(release)
        require(github.draft(args.release_id, body, assets) == draft, "Draft asset metadata changed")
        require(github.verify_refs() == before, "Remote refs changed")
        run = github.json(f"actions/runs/{args.run_id}")
        run_metadata(run, release, args.run_id, args.attempt)
        github.publish(args.release_id, body, assets)
        print(f"Publication accepted for release {args.release_id}. Checking anonymous downloads.", flush=True)
        require(github.verify_refs() == before, "Remote refs changed during publication")
        verify_public(release, args.release_id, body, assets)
        print(f"Anonymous verification passed for {release.url} (eight assets).")
    print(f"{verb} passed.")


def main(argv=None):
    args = parser().parse_args(argv)
    try:
        operate(args)
    except (GateError, OSError, ValueError, RuntimeError, EOFError, zipfile.BadZipFile,
            zipfile.LargeZipFile, KeyboardInterrupt) as error:
        print(f"Release gate failed: {error or type(error).__name__}", file=sys.stderr)
        if args.action in {"push-refs", "dispatch", "create-draft", "upload", "publish"} and args.apply:
            print("Re-read the remote state before retrying an interrupted operation.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
