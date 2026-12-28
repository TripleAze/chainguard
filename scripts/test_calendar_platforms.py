#!/usr/bin/env python3
"""Offline contract tests for digest selection and fail-closed calendar gates."""
import copy
import json
import os
import re
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
HELPER = ROOT / 'scripts/calendar_platforms.sh'
D = 'sha256:' + 'a'*64
A = 'sha256:' + 'b'*64
B = 'sha256:' + 'c'*64


def child(arch, digest, os_name='linux'):
    return {'platform': {'os': os_name, 'architecture': arch}, 'digest': digest}


class PlatformTests(unittest.TestCase):
    def parse_index(self, manifests):
        return subprocess.run(['bash', str(HELPER), 'children'], input=json.dumps({'manifests': manifests}), text=True, capture_output=True)

    def test_exact_two_platforms(self):
        result = self.parse_index([child('arm64', B), child('unknown', D, 'unknown'), child('amd64', A)])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines(), [f'amd64={A}', f'arm64={B}'])

    def test_rejects_incomplete_duplicate_unexpected_invalid(self):
        for manifests in ([child('amd64', A)], [child('arm64', A), child('amd64', A)], [child('amd64', A), child('amd64', B)], [child('amd64', A), child('arm64', B), child('386', D)], [child('amd64', A), child('arm64', 'bad')], [child('amd64', A), child('arm64', B, 'windows')]):
            with self.subTest(manifests=manifests):
                self.assertNotEqual(self.parse_index(manifests).returncode, 0)

    def verify(self, doc, exit_code=0):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            (path/'report.json').write_text(json.dumps(doc))
            executable = path/'chaincheck'
            executable.write_text(f'#!/bin/sh\ncat report.json\nexit {exit_code}\n')
            executable.chmod(0o755)
            env = dict(os.environ, CHAINCHECK_BIN=str(executable), IMAGE='ghcr.io/tripleaze/chainguard', DIGEST=D, SIGNER='test')
            return subprocess.run(['bash', str(HELPER), 'verify'], env=env, cwd=path, capture_output=True, text=True)

    def report(self):
        children = [{'platform': 'linux/amd64', 'digest': A, 'passed': True}, {'platform': 'linux/arm64', 'digest': B, 'passed': True}]
        return {'digest': D, 'passed': True, 'overall': 'PASS', 'signature': {'passed': True}, 'provenance': {'passed': True}, 'sbom': {'passed': True, 'platforms': copy.deepcopy(children)}, 'vuln_scan': {'passed': True, 'platforms': copy.deepcopy(children), 'summary': {'critical': 0}}}

    def test_valid_report(self):
        self.assertEqual(self.verify(self.report()).returncode, 0)

    def test_no_missing_or_invalid_evidence(self):
        for field in ('signature', 'provenance', 'sbom', 'vuln_scan'):
            doc = self.report()
            doc[field]['passed'] = False
            self.assertNotEqual(self.verify(doc).returncode, 0, field)
        for field in ('sbom', 'vuln_scan'):
            doc = self.report()
            doc[field]['platforms'].pop()
            self.assertNotEqual(self.verify(doc).returncode, 0, field)
        doc = self.report()
        doc['vuln_scan']['platforms'][1]['digest'] = D
        self.assertNotEqual(self.verify(doc).returncode, 0)
        doc = self.report()
        doc['vuln_scan']['summary']['critical'] = 1
        self.assertNotEqual(self.verify(doc).returncode, 0)
        doc = self.report()
        doc['digest'] = B
        self.assertNotEqual(self.verify(doc).returncode, 0)
        self.assertNotEqual(self.verify(self.report(), 1).returncode, 0)
        self.assertNotEqual(self.verify({}).returncode, 0)

    def test_manifest_pr_and_docs_only_pr(self):
        # Execute the actual workflow step in a disposable Git repo.
        text = (ROOT/'.github/workflows/verify-calendar-deployment.yml').read_text()
        line = text.split('      - name: Determine whether the deployment manifest changed', 1)[1].split('        run: |\n', 1)[1].split('\n\n', 1)[0]
        script = '\n'.join(part[10:] for part in line.splitlines())
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def git(*args):
                return subprocess.run(['git', *args], cwd=root, text=True, capture_output=True, check=True).stdout.strip()
            git('init', '-b', 'main')
            git('config', 'user.name', 'Test')
            git('config', 'user.email', 'test@example.invalid')
            (root/'deploy').mkdir()
            (root/'deploy/deployment.yml').write_text('initial')
            (root/'README.md').write_text('initial')
            git('add', '.')
            git('commit', '-m', 'base')
            base = git('rev-parse', 'HEAD')
            output = root/'output.txt'
            summary = root/'summary.txt'
            env = dict(os.environ, EVENT='pull_request', BASE=base, GITHUB_OUTPUT=str(output), GITHUB_STEP_SUMMARY=str(summary))
            for filename, expected in [('README.md', 'false'), ('deploy/deployment.yml', 'true')]:
                (root/filename).write_text('changed')
                git('add', '.')
                git('commit', '-m', filename)
                output.write_text('')
                result = subprocess.run(['bash', '-c', script], cwd=root, env=env, text=True, capture_output=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(output.read_text().strip(), f'needed={expected}')
            result = subprocess.run(['bash', '-c', script], cwd=root, env=dict(env, BASE='nonexistent'), text=True, capture_output=True)
            self.assertNotEqual(result.returncode, 0)

    def test_workflow_contract(self):
        ci = (ROOT/'.github/workflows/ci.yml').read_text()
        checks = (ROOT/'.github/workflows/verify-calendar-deployment.yml').read_text()
        self.assertIn('PLATFORMS: linux/amd64,linux/arm64', ci)
        self.assertIn('needs: [build, verify-candidate, validate-gitops-flow]', ci)
        self.assertIn('push: false', ci)
        self.assertIn('matrix:\n        arch: [amd64, arm64]', ci)
        self.assertIn('pull_request:\n    branches: [main]\n  push:', checks)
        self.assertIn('git diff --quiet "$BASE" HEAD -- deploy/deployment.yml', checks)
        self.assertIn('scripts/calendar_platforms.sh verify', checks)
        self.assertNotIn('chaincheck/install.sh', checks)
        self.assertNotIn('grype/main/install.sh', ci)
        self.assertEqual(ci.count('sha256sum --check --strict'), 2)
        self.assertEqual(ci.count("--proto-redir '=https'"), 2)
        for ref in re.findall(r'uses: ([^\s]+)', ci + checks):
            if ref.startswith('slsa-framework/'):  # upstream generator requires a release tag
                continue
            self.assertRegex(ref, r'@[a-f0-9]{40}$')

if __name__ == '__main__':
    unittest.main()
