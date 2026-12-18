#!/usr/bin/env python3
"""Check fork workflow routing and release gates without publishing. Requires PyYAML."""
import ast
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = yaml.safe_load((ROOT / '.github/workflows/release.yml').read_text())
TAG = 'v1.3.4-widal.2'
COMMIT = 'a660d1a7f8a794c0941bbc6e561fa4c2a04fb18b'


def step(job, name):
    return next(s['run'] for s in WORKFLOW['jobs'][job]['steps'] if s.get('name') == name)


def expression_value(expression, context):
    """Evaluate only the string/boolean subset used by runner and push selectors.

    Unknown contexts, calls and other syntax fail closed. These scenarios use
    only strings and booleans, whose truthiness matches Actions.
    """
    expression = expression.removeprefix('${{').removesuffix('}}').strip()
    expression = re.sub(r'\b(?:github|vars|matrix)\.[A-Za-z_]+',
                        lambda match: repr(context[match.group()]), expression)
    expression = expression.replace('&&', ' and ').replace('||', ' or ')
    tree = ast.parse(expression, mode='eval')
    allowed = (ast.Expression, ast.BoolOp, ast.And, ast.Or, ast.Compare,
               ast.Eq, ast.NotEq, ast.Constant)
    if any(not isinstance(node, allowed) for node in ast.walk(tree)):
        raise ValueError(f'Unsupported workflow expression: {expression}')
    return eval(compile(tree, '<workflow expression>', 'eval'), {'__builtins__': {}})


class WorkflowRouting(unittest.TestCase):
    intel_pr_jobs = ('check-doc-freshness-platforms', 'pr-preflight-platforms')

    def test_fork_variable_and_native_platform_routes(self):
        for name in ('pr.yml', 'pr-risk.yml', 'main.yml', 'release.yml'):
            workflow = yaml.safe_load((ROOT / '.github/workflows' / name).read_text())
            for job_name, job in workflow['jobs'].items():
                runner = job['runs-on']
                matrix = job.get('strategy', {}).get('matrix', {})
                platforms = matrix.get('os') or [x['os'] for x in matrix.get('include', [])
                                                if 'os' in x]
                if not platforms:
                    platforms = [runner if not runner.startswith('${{') else 'ubuntu-latest']
                for platform in platforms:
                    for repository in ('Widal-Inc/beads', 'gastownhall/beads', 'example/beads'):
                        for variable in ('', 'ubuntu-latest', 'ubuntu-24.04', 'widal-ci', 'custom-build-pool'):
                            with self.subTest(workflow=name, job=job_name, platform=platform,
                                              repository=repository, variable=variable):
                                context = {'github.repository': repository, 'vars.CI_RUNNER': variable,
                                           'matrix.os': platform}
                                actual = expression_value(runner, context) if runner.startswith('${{') else runner
                                expected = (variable if repository == 'Widal-Inc/beads' and
                                            platform == 'ubuntu-latest' and variable else platform)
                                if (repository == 'Widal-Inc/beads' and name == 'pr.yml' and
                                        job_name in self.intel_pr_jobs and platform == 'macos-latest'):
                                    expected = 'macos-26-intel'
                                self.assertEqual(actual, expected)

    def test_native_pr_jobs_remain_required(self):
        jobs = yaml.safe_load((ROOT / '.github/workflows/pr.yml').read_text())['jobs']
        gate = jobs['ci-gate']
        env = next(s['env'] for s in gate['steps'] if s.get('name') == 'Evaluate CI gate')
        for name in self.intel_pr_jobs:
            key = name.upper().replace('-', '_')
            self.assertIn(name, gate['needs'])
            self.assertIn(key, env['CI_GATE_REQUIRED'].split())
            self.assertEqual(env[key], '${{ needs.' + name + '.result }}')
            self.assertNotIn('if', jobs[name])
            self.assertNotIn('continue-on-error', jobs[name])

    def test_main_job_families_admit_only_main_and_fork_baseline_pushes(self):
        workflow = yaml.safe_load((ROOT / '.github/workflows/main.yml').read_text())
        # PyYAML's YAML 1.1 resolver reads the Actions "on" key as True.
        self.assertEqual(workflow[True]['push']['branches'], ['main', 'baseline/her-551-v1.3.4'])
        cases = (
            ('Widal-Inc/beads', 'push', 'refs/heads/baseline/her-551-v1.3.4', True),
            ('Widal-Inc/beads', 'push', 'refs/heads/main', True),
            ('gastownhall/beads', 'push', 'refs/heads/main', True),
            ('gastownhall/beads', 'push', 'refs/heads/baseline/her-551-v1.3.4', False),
            ('Widal-Inc/beads', 'push', 'refs/heads/other', False),
            ('Widal-Inc/beads', 'pull_request', 'refs/heads/baseline/her-551-v1.3.4', False),
            ('Widal-Inc/beads', 'pull_request', 'refs/pull/7/merge', False),
            ('Widal-Inc/beads', 'workflow_dispatch', 'refs/heads/baseline/her-551-v1.3.4', False),
            ('Widal-Inc/beads', 'push', 'refs/tags/v1.3.4-widal.2', False),
        )
        for job_name in ('test', 'main-linux-integration-packages',
                         'main-linux-integration-cmd-bd', 'test-proxied-cmd', 'test-windows'):
            job = workflow['jobs'][job_name]
            self.assertEqual(job.get('needs'), None if job_name == 'test-windows' else 'build-artifacts')
            for repository, event, ref, expected in cases:
                with self.subTest(job=job_name, repository=repository, event=event, ref=ref):
                    self.assertEqual(expression_value(job['if'], {
                        'github.repository': repository, 'github.event_name': event,
                        'github.ref': ref,
                    }), expected)


class Provenance(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.repo = Path(cls.temp.name) / 'source'
        subprocess.run(['git', 'clone', '--quiet', '--depth=1', '--branch', TAG,
                        f'file://{ROOT}', str(cls.repo)], check=True, capture_output=True)
        cls.version = cls.repo / 'cmd/bd/version.go'
        cls.original_version = cls.version.read_text()
        cls.script = step('verify-fork-release', 'Verify immutable source and version')

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def setUp(self):
        self.version.write_text(self.original_version)
        self.output = Path(self.temp.name) / 'outputs'
        self.output.write_text('')
        self.env = {**os.environ, 'GITHUB_OUTPUT': str(self.output)}

    def run_gate(self):
        return subprocess.run(['bash', '-euc', self.script], cwd=self.repo,
                              env=self.env, capture_output=True)

    def test_exact_source_passes_and_emits_provenance(self):
        result = self.run_gate()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.output.read_text(), f'tag={TAG}\ncommit={COMMIT}\n')

    def test_wrong_base_version_fails_without_outputs(self):
        self.version.write_text(self.original_version.replace('Version = "1.3.4"', 'Version = "1.3.5"'))
        self.assertNotEqual(self.run_gate().returncode, 0)
        self.assertEqual(self.output.read_text(), '')

    def test_moved_tag_and_wrong_checkout_fail(self):
        # Model read-only rev-parse answers; never retag the real repository.
        bindir = Path(self.temp.name) / 'bin'
        bindir.mkdir(exist_ok=True)
        git = bindir / 'git'
        git.write_text('#!/bin/bash\nset -eu\ntest "$1" = rev-parse\n'
                       'if [ "$2" = "$WRONG_REF" ]; then echo bad; '
                       f'else echo {COMMIT}; fi\n')
        git.chmod(0o755)
        for ref in ('HEAD', f'{TAG}^{{commit}}'):
            with self.subTest(ref=ref):
                self.env.update(PATH=f'{bindir}:{os.environ["PATH"]}', WRONG_REF=ref)
                self.assertNotEqual(self.run_gate().returncode, 0)
                self.assertEqual(self.output.read_text(), '')


class ArchiveContract(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.assets = self.root / 'assets'
        self.assets.mkdir()
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        gh = self.bin / 'gh'
        gh.write_text('#!/bin/bash\nset -eu\n'
                      'test "$1 $2 $3 $4" = "release download v1.3.4-widal.2 --dir"\n'
                      'cp "$FIXTURE_ASSETS"/* "$5/"\n')
        gh.chmod(0o755)
        self.rows = []
        for platform in ('linux_amd64', 'linux_arm64', 'darwin_amd64', 'darwin_arm64'):
            name = f'beads_1.3.4-widal.2_{platform}.tar.gz'
            path = self.assets / name
            # Only the checksum gate is under test, not the native builder.
            path.write_bytes(b'fixture archive\n')
            self.rows.append(f'{hashlib.sha256(path.read_bytes()).hexdigest()}  {name}\n')
        self.sums = self.assets / 'checksums.txt'
        self.sums.write_text(''.join(self.rows))

    def run_gate(self):
        script = step('goreleaser-macos', 'Verify four-platform archive and checksum contract')
        return subprocess.run(['bash', '-euc', script], cwd=self.root, capture_output=True,
                              env={**os.environ, 'PATH': f'{self.bin}:{os.environ["PATH"]}',
                                   'FIXTURE_ASSETS': str(self.assets),
                                   'TMPDIR': str(self.root), 'RELEASE_TAG': TAG})

    def test_complete_release_passes(self):
        result = self.run_gate()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_missing_archive_fails(self):
        next(self.assets.glob('*darwin_arm64*')).unlink()
        self.assertNotEqual(self.run_gate().returncode, 0)

    def test_missing_or_duplicate_checksum_fails(self):
        self.sums.write_text(''.join(self.rows[1:]))
        self.assertNotEqual(self.run_gate().returncode, 0)
        self.sums.write_text(''.join(self.rows + [self.rows[0]]))
        self.assertNotEqual(self.run_gate().returncode, 0)

    def test_corrupt_archive_fails(self):
        next(self.assets.glob('*linux_arm64*')).write_bytes(b'corrupt')
        self.assertNotEqual(self.run_gate().returncode, 0)


if __name__ == '__main__':
    unittest.main(verbosity=2)
