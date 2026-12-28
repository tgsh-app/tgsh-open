"""Offline tests for the release dispatch and candidate entry points."""

import importlib.util
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import textwrap
import unittest
from unittest.mock import patch


SCRIPTS = Path(__file__).resolve().parent
REPO = SCRIPTS.parents[1]
WORKFLOW = (REPO / ".github/workflows/release-candidates.yml").read_text(encoding="utf-8")
SHA = "a" * 40
OTHER = "b" * 40
TAG = "v9.8.7-rc.1+test"

spec = importlib.util.spec_from_file_location("accept_cli", SCRIPTS / "accept-cli.py")
accept_cli = importlib.util.module_from_spec(spec)
spec.loader.exec_module(accept_cli)


def bash_step(name):
    # Read the workflow's literal Bash block without depending on a YAML package
    # or maintaining a separate copy of the validation logic in these tests.
    step = WORKFLOW.split(f"      - name: {name}\n", 1)[1]
    script = re.search(r"^        run: (?:&\w+ )?\|\n((?:^ {10}.*\n)+)", step, re.MULTILINE)
    if script is None:
        raise AssertionError(f"missing literal Bash for {name}")
    return textwrap.dedent(script[1])


class DispatchTests(unittest.TestCase):
    def dispatch(self, tag="", expected="", ref="refs/heads/main", sha=SHA):
        with tempfile.TemporaryDirectory(prefix="release dispatch ") as work:
            output = Path(work) / "step output"
            env = dict(os.environ, GITHUB_SHA=sha, GITHUB_REF=ref, GITHUB_OUTPUT=str(output),
                       RELEASE_TAG=tag, EXPECTED_SHA=expected)
            result = subprocess.run(["bash", "-euo", "pipefail", "-c", bash_step("Validate release dispatch")],
                                    cwd=work, env=env, text=True, capture_output=True, timeout=10)
            values = output.read_text(encoding="utf-8") if output.exists() else ""
        return result, values

    def test_commit_dispatch_pins_the_commit(self):
        for sha in (SHA, "c" * 64):
            with self.subTest(length=len(sha)):
                result, values = self.dispatch(sha=sha)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(values, f"ref={sha}\nsha={sha}\ntag=\nversion=commit-{sha}\n")

    def test_release_dispatch_pins_the_full_tag(self):
        result, values = self.dispatch(TAG, SHA, f"refs/heads/ci/check-{TAG}")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(values, f"ref=refs/tags/{TAG}\nsha={SHA}\ntag={TAG}\nversion={TAG}\n")

    def test_invalid_dispatch_emits_no_checkout_ref(self):
        branch = f"refs/heads/ci/check-{TAG}"
        baseline = f"v0.0.0-ci-{SHA}"
        for tag, expected, ref, sha in (
            (TAG, "", branch, SHA), ("", SHA, branch, SHA),
            (TAG, SHA[:12], branch, SHA), (TAG, SHA.upper(), branch, SHA),
            (TAG, OTHER, branch, SHA), (TAG, SHA + "\nref=HEAD", branch, SHA),
            (TAG, SHA, "refs/heads/main", SHA), (TAG, SHA, f"refs/tags/{TAG}", SHA),
            ("", "", "refs/heads/main", "HEAD"),
            (baseline, SHA, f"refs/heads/ci/check-{baseline}", SHA),
        ):
            with self.subTest(tag=tag, expected=expected, ref=ref, sha=sha):
                result, values = self.dispatch(tag, expected, ref, sha)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(values, "")

    def test_malformed_tags_cannot_inject_commands_or_outputs(self):
        for tag in ("refs/tags/" + TAG, "-n", "v9.8.7\nref=HEAD", "v9.8.7$(exit 0)",
                    "v9.8.7/other", "v9.8.7..0", "v9.8.7.", "v9.8.7-" + "x" * 128):
            with self.subTest(tag=tag):
                result, values = self.dispatch(tag, SHA, f"refs/heads/ci/check-{tag}")
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(values, "")
                self.assertIn("Invalid release tag", result.stderr)

    def test_checkout_guard_rejects_mismatched_head_and_moved_tag(self):
        script = bash_step("Require the reviewed source and release tag")
        # Model only Git's exact ref lookups. No network or local refs are needed.
        git = textwrap.dedent("""\
            git() {
                [[ $# == 3 && $1 == rev-parse && $2 == --verify ]] || return 2
                case "$3" in
                    HEAD) printf '%s\\n' "$MOCK_HEAD" ;;
                    "refs/tags/$RELEASE_TAG^{commit}") test -n "$MOCK_TAG" && printf '%s\\n' "$MOCK_TAG" ;;
                    *) return 2 ;;
                esac
            }
        """)
        for tag, dispatch, head, resolved, success in (
            ("", SHA, SHA, "", True), (TAG, SHA, SHA, SHA, True),
            (TAG, OTHER, SHA, SHA, False), (TAG, SHA, OTHER, SHA, False),
            (TAG, SHA, SHA, OTHER, False), (TAG, SHA, SHA, "", False),
        ):
            with self.subTest(tag=tag, dispatch=dispatch, head=head, resolved=resolved):
                env = dict(os.environ, GITHUB_SHA=dispatch, SOURCE_SHA=SHA, RELEASE_TAG=tag,
                           MOCK_HEAD=head, MOCK_TAG=resolved)
                result = subprocess.run(["bash", "-c", git + script], env=env, capture_output=True, timeout=10)
                self.assertEqual(result.returncode == 0, success, result.stderr)

    def test_gates_run_in_build_and_native_order(self):
        build, native = WORKFLOW.split("\n  native:\n", 1)
        for workflow, checkout_ref in (
            (build, "steps.source.outputs.ref"), (native, "needs.build.outputs.source-ref"),
        ):
            checkout = workflow.index(f"ref: ${{{{ {checkout_ref} }}}}")
            guard = workflow.index("name: Require the reviewed source and release tag")
            self.assertLess(checkout, guard)
            self.assertLess(guard, workflow.index("uses: actions/setup-go@"))
        self.assertIn("run: *require_reviewed_source", native)
        self.assertLess(build.index("Validate release dispatch"), build.index("uses: actions/checkout@"))
        self.assertLess(build.index("Check packaged CLI scenarios"), build.index("uses: actions/upload-artifact@"))
        self.assertIn("Check packaged candidate", native)
        self.assertIn("Require Windows ACL and installer tests", native)
        self.assertEqual(re.findall(r"^          - target: (.+)$", native, re.MULTILINE),
                         ["linux-amd64", "windows-amd64", "darwin-arm64", "darwin-amd64"])

    def test_injected_go_gate_requires_each_named_pass(self):
        stub = textwrap.dedent("""\
            go() {
                test "$1 $2 $3 $4 $5" = 'test -mod=readonly -count=1 -v -run' || return 2
                local tests=${6:2:-2} name
                local -a names
                IFS='|' read -r -a names <<< "$tests"
                for name in "${names[@]}"; do
                    if [[ $name != "$MOCK_SKIP" ]]; then printf '%s\\n' "--- PASS: $name (0.00s)"; fi
                done
            }
        """)
        self.assertIn("run: bash scripts/release/check-injected.sh", WORKFLOW)
        script = stub + (SCRIPTS / "check-injected.sh").read_text(encoding="utf-8")
        missing = "TestContinueFloodWaitPreservesPublishedHistory"
        for skipped in ("", missing):
            with self.subTest(skipped=skipped):
                result = subprocess.run(["bash", "-eo", "pipefail", "-c", script],
                                        env=dict(os.environ, MOCK_SKIP=skipped), text=True,
                                        capture_output=True, timeout=10)
                self.assertEqual(result.returncode == 0, not skipped, result.stderr)
                if skipped:
                    self.assertIn(f"Required test did not pass: {missing}", result.stderr)


class CandidateTests(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory(prefix="candidate path ")
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.package = f"tgsh-open-{TAG}-linux-amd64"
        self.archive = self.root / (self.package + ".tar.gz")

    def write_archive(self, names, member_type=tarfile.REGTYPE):
        script = f'#!/bin/sh\nprintf \'%s\\n\' \'{{"version":"{TAG}"}}\'\n'.encode()
        with tarfile.open(self.archive, "w:gz") as tar:
            for name in names:
                member = tarfile.TarInfo(name)
                member.mode = 0o755
                member.type = member_type
                if member.isreg():
                    member.size = len(script)
                    tar.addfile(member, io.BytesIO(script))
                else:
                    member.linkname = "/bin/sh"
                    tar.addfile(member)

    def test_stages_only_the_packaged_executable(self):
        self.write_archive(["../unexpected", f"{self.package}/tgsh-open"])
        stage = self.root / "staging"
        stage.mkdir()
        binary = accept_cli.stage_binary(self.archive, TAG, stage)
        self.assertEqual(accept_cli.Candidate(binary, stage).report(0, "--version"), {"version": TAG})
        self.assertFalse((self.root / "unexpected").exists())

    def test_refuses_missing_duplicate_or_linked_executables(self):
        name = f"{self.package}/tgsh-open"
        for names, kind in ((["tgsh-open"], tarfile.REGTYPE), ([name, name], tarfile.REGTYPE),
                            ([name], tarfile.SYMTYPE), ([name], tarfile.LNKTYPE)):
            with self.subTest(names=names, kind=kind):
                self.write_archive(names, kind)
                with self.assertRaises(ValueError):
                    accept_cli.stage_binary(self.archive, TAG, self.root)
                self.assertFalse((self.root / "tgsh-open").exists())

    def test_wrong_version_fails_before_fixture_generation(self):
        self.write_archive([f"{self.package}/tgsh-open"])
        binary = accept_cli.stage_binary(self.archive, TAG, self.root)
        with patch.object(accept_cli, "fixture_path") as fixture, patch.object(sys, "stderr", new=io.StringIO()):
            with patch.object(sys, "argv",
                              ["accept-cli.py", "--expected-version", f"commit-{SHA}", str(binary)]):
                self.assertEqual(accept_cli.main(), 1)
                self.assertIn("does not report the expected version", sys.stderr.getvalue())
            fixture.assert_not_called()

    def test_fixture_generation_uses_offline_go_from_spaced_path(self):
        tool_dir = self.root / "Go installation"
        tool_dir.mkdir()
        go = tool_dir / "go"
        go.write_text(textwrap.dedent("""\
            #!/bin/sh
            set -eu
            test "$GOPROXY/$GOSUMDB/$GOTOOLCHAIN/$GOENV/$GOWORK" = off/off/local/off/off
            test "$*" = 'test -mod=readonly -count=1 -run ^TestArchiveRecoverManualFixture$ ./cmd/tgsh-open'
            printf 'fixture' > "$TGSH_RECOVERY_FIXTURE_DIR/archive.sqlite"
        """), encoding="utf-8")
        go.chmod(0o700)
        with patch.dict(os.environ, PATH=str(tool_dir)):
            self.assertEqual(accept_cli.fixture_path(self.root, None).read_bytes(), b"fixture")

    def test_clean_candidate_rejects_non_commit_before_creating_output(self):
        output = self.root / "new output"
        result = subprocess.run(["bash", str(SCRIPTS / "clean-candidate.sh"), "refs/heads/main", str(output)],
                                cwd=self.root, text=True, capture_output=True, timeout=10)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("full lowercase commit SHA", result.stderr)
        self.assertFalse(output.exists())


if __name__ == "__main__":
    unittest.main()
