"""Refusals before invoking Go or creating the disposable tag."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


class StageTest(unittest.TestCase):
    def test_preconditions(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            repo = root / "repo"
            tool = repo / "scripts/release/stage-tag.sh"
            tool.parent.mkdir(parents=True)
            shutil.copyfile(Path(__file__).with_name(tool.name), tool)

            def git(*args):
                return subprocess.check_output(["git", *args], cwd=repo, text=True).strip()

            git("init", "-q")
            git("add", ".")
            git("-c", "user.name=Test", "-c", "user.email=test@example.org",
                "-c", "commit.gpgSign=false", "commit", "-qm", "test")
            sha = git("rev-parse", "HEAD")
            tag = "v9.8.7-rc.3"

            def refused(reason, version=tag, commit=sha, out=root / "results"):
                result = subprocess.run(["bash", tool, version, commit, out],
                                        cwd=repo, text=True, capture_output=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(reason, result.stderr)
                self.assertFalse(out.exists())

            refused("version tag", version="refs/heads/main")
            refused("full commit", commit=sha[:12])
            refused("HEAD differs", commit="0" * 40)
            refused("outside", out=repo / "untracked")
            (repo / "extra").touch()
            refused("clean checkout")
            self.assertEqual(git("tag", "--list"), "")
            git("-c", "tag.gpgSign=false", "tag", tag, sha)
            git("add", "extra")
            git("-c", "user.name=Test", "-c", "user.email=test@example.org",
                "-c", "commit.gpgSign=false", "commit", "-qm", "new")
            refused("local tag differs", commit=git("rev-parse", "HEAD"))
            self.assertEqual(git("rev-parse", tag), sha)
