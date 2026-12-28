#!/usr/bin/env python3
"""Offline integration test: a protected bare main, disposable clone, stub gh."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
IMAGE = "ghcr.io/tripleaze/chainguard"
BASE_DIGEST = "sha256:" + "a" * 64
NEW_DIGEST = "sha256:" + "b" * 64
MANIFEST = "deploy/deployment.yml"


class GitOpsDryRun(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.remote = self.root / "remote.git"
        self.work = self.root / "work"
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.log = self.root / "gh.json"
        self.git("init", "--bare", "--initial-branch=main", str(self.remote))
        self.git("clone", str(self.remote), str(self.work))
        self.git("config", "user.name", "Test", cwd=self.work)
        self.git("config", "user.email", "test@example.invalid", cwd=self.work)
        (self.work / "deploy").mkdir()
        (self.work / MANIFEST).write_text(
            f"kind: Deployment\nspec:\n  image: {IMAGE}@{BASE_DIGEST}\n"
            "  other: unchanged\n"
        )
        (self.work / "scripts").mkdir()
        for filename in ("calendar_manifest.py", "propose_calendar_manifest.sh"):
            shutil.copy(ROOT / "scripts" / filename, self.work / "scripts" / filename)
        (self.work / "razz-bug-calenderapp").mkdir()
        (self.work / "razz-bug-calenderapp" / "README.md").write_text("original\n")
        self.git("add", ".", cwd=self.work)
        self.git("commit", "-m", "fixture", cwd=self.work)
        self.git("push", "origin", "main", cwd=self.work)
        self.base = self.git("rev-parse", "HEAD", cwd=self.work).stdout.strip()
        hook = self.remote / "hooks" / "pre-receive"
        hook.write_text("#!/bin/sh\nwhile read old new ref; do\n"
                        '  [ "$ref" != refs/heads/main ] || exit 1\n'
                        "done\n")
        hook.chmod(0o755)
        gh = self.bin / "gh"
        gh.write_text("#!/usr/bin/env python3\n"
                      "import json, os, sys\n"
                      "from pathlib import Path\n"
                      "Path(os.environ['GH_TEST_LOG']).write_text(json.dumps(sys.argv[1:]))\n")
        gh.chmod(0o755)

    def git(self, *args, cwd=None):
        return subprocess.run(["git", *args], cwd=cwd, text=True,
                              capture_output=True, check=True)

    def propose(self, digest=NEW_DIGEST, source=None):
        env = dict(os.environ, PATH=f"{self.bin}:{os.environ['PATH']}",
                   IMAGE_REF=IMAGE, DIGEST=digest, GITHUB_SHA=source or self.base,
                   GITHUB_RUN_ID="123", GITHUB_RUN_ATTEMPT="1",
                   GITHUB_SERVER_URL="https://github.example.invalid",
                   GITHUB_REPOSITORY="example/fixture", GH_TEST_LOG=str(self.log))
        return subprocess.run(["bash", "scripts/propose_calendar_manifest.sh"],
                              cwd=self.work, env=env, text=True, capture_output=True)

    def test_pr_branch_only_and_exact_digest(self):
        result = self.propose()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.git("--git-dir", str(self.remote), "rev-parse", "main").stdout.strip(), self.base)
        branch = "gitops/calendar-123-1"
        self.assertEqual(self.git("--git-dir", str(self.remote), "diff", "--name-only", f"main..{branch}").stdout.strip(), MANIFEST)
        new_manifest = self.git("--git-dir", str(self.remote), "show", f"{branch}:{MANIFEST}").stdout
        self.assertIn(f"{IMAGE}@{NEW_DIGEST}", new_manifest)
        self.assertIn("other: unchanged", new_manifest)
        args = json.loads(self.log.read_text())
        self.assertEqual(args[:2], ["pr", "create"])
        self.assertEqual(args[args.index("--base") + 1], "main")
        self.assertEqual(args[args.index("--head") + 1], branch)
        self.assertIn(self.base, args[args.index("--body") + 1])
        self.assertIn(NEW_DIGEST, args[args.index("--body") + 1])

    def test_noop_does_not_push_or_create_pr(self):
        result = self.propose(BASE_DIGEST)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertFalse(self.log.exists())
        self.assertEqual(self.git("--git-dir", str(self.remote), "branch", "--list").stdout.strip(), "* main")

    def test_invalid_digest_fails_closed(self):
        result = self.propose("latest")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(self.log.exists())
        self.assertIn(BASE_DIGEST, (self.work / MANIFEST).read_text())

    def test_stale_build_rejected(self):
        (self.work / "razz-bug-calenderapp" / "README.md").write_text("new source\n")
        self.git("add", ".", cwd=self.work)
        self.git("commit", "-m", "newer source", cwd=self.work)
        # Pretend it is the latest main in the remote before the older run completes.
        self.git("--git-dir", str(self.remote), "config", "core.hooksPath", str(self.root / "no-hooks"))
        self.git("push", "origin", "main", cwd=self.work)
        result = self.propose(source=self.base)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("refusing stale candidate", result.stdout)
        self.assertFalse(self.log.exists())

    def test_manifest_reader_rejects_wrong_or_duplicate_reference(self):
        path = self.work / MANIFEST
        original = path.read_text()
        for text in [original.replace(BASE_DIGEST, "latest"), original + original]:
            path.write_text(text)
            result = subprocess.run(["python3", "scripts/calendar_manifest.py", IMAGE],
                                    cwd=self.work, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
        path.write_text(original)
        result = subprocess.run(["python3", "scripts/calendar_manifest.py", IMAGE],
                                cwd=self.work, capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout.strip(), f"{IMAGE}@{BASE_DIGEST}")

    def test_arbitrary_path_argument_rejected(self):
        outside = self.root / "outside.yml"
        outside.write_text(f"image: {IMAGE}@{BASE_DIGEST}\n")
        result = subprocess.run(
            ["python3", "scripts/calendar_manifest.py", str(outside), IMAGE,
             "--digest", NEW_DIGEST], cwd=self.work, capture_output=True
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(BASE_DIGEST, outside.read_text())

    def test_symlinked_manifest_rejected(self):
        target = self.root / "outside.yml"
        target.write_text(f"image: {IMAGE}@{BASE_DIGEST}\n")
        manifest = self.work / MANIFEST
        manifest.unlink()
        manifest.symlink_to(target)
        result = subprocess.run(
            ["python3", "scripts/calendar_manifest.py", IMAGE, "--digest", NEW_DIGEST],
            cwd=self.work, capture_output=True
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(BASE_DIGEST, target.read_text())


if __name__ == "__main__":
    unittest.main(verbosity=2)
