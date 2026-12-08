#!/usr/bin/env python3
"""Exercise Release's actual shell gates without publishing. Requires PyYAML."""
import hashlib
import os
from pathlib import Path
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
