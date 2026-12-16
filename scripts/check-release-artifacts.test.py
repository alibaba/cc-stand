#!/usr/bin/env python3
"""Exercise the release gate with small local assets and no network access."""

import hashlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

CHECK = Path(__file__).with_name('check-release-artifacts.py')
TAG = 'v1.2.3'
LAUNCHER = 'cc-stand-1.2.3.tgz'


def tar(path, files):
    with tarfile.open(path, 'w:gz') as archive:
        for name, data in files.items():
            member = tarfile.TarInfo(name)
            member.size = len(data)
            member.mode = 0o755
            archive.addfile(member, io.BytesIO(data))


class ReleaseAssetsTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        downloads = {}
        for os in ['linux', 'darwin', 'windows']:
            for arch in ['amd64', 'arm64']:
                platform = f'{os}-{arch}'
                stem = f'cc-stand-{TAG}-{platform}'
                if os == 'windows':
                    path = self.root / (stem + '.zip')
                    with zipfile.ZipFile(path, 'w') as archive:
                        archive.writestr(stem + '.exe', b'payload')
                else:
                    path = self.root / (stem + '.tar.gz')
                    tar(path, {stem: b'payload'})
                downloads[platform] = f'https://example.org/download/{TAG}/{path.name}'
        pkg = dict(name='cc-stand', version='1.2.3', bin={'cc-stand': 'run.js'})
        tar(self.root / LAUNCHER, {
            'package/package.json': json.dumps(pkg).encode(), 'package/run.js': b'run',
            'package/install.js': b'install', 'package/telemetry.js': b'local',
        })
        files = [dict(name=p.name, size=p.stat().st_size,
                      sha256=hashlib.sha256(p.read_bytes()).hexdigest()) for p in self.root.iterdir()]
        self.sums = self.root / 'checksums.txt'
        self.sums.write_text(''.join(f"{f['sha256']}  {f['name']}\n" for f in files))
        files.append(dict(name='checksums.txt', size=self.sums.stat().st_size, sha256=None))
        self.manifest = self.root / 'latest.json'
        self.manifest.write_text(json.dumps(dict(version=TAG, downloads=downloads, files=files)))

    def check(self, error=None):
        result = subprocess.run([sys.executable, CHECK, TAG, self.root], text=True, capture_output=True)
        self.assertEqual(result.returncode, int(bool(error)), result.stderr)
        if error:
            self.assertIn(error, result.stderr)

    def test_complete_release(self):
        self.check()

    def test_missing_platform(self):
        (self.root / 'cc-stand-v1.2.3-linux-arm64.tar.gz').unlink()
        self.check('linux-arm64.tar.gz')

    def test_wrong_executable(self):
        tar(self.root / 'cc-stand-v1.2.3-linux-amd64.tar.gz', {'wrong': b'payload'})
        self.check('expected only')

    def test_launcher_missing_in_checksums(self):
        self.sums.write_text(''.join(l for l in self.sums.read_text().splitlines(True) if LAUNCHER not in l))
        self.check('incorrect checksum entries')

    def test_manifest_checksum_disagrees(self):
        data = json.loads(self.manifest.read_text())
        data['files'][0]['sha256'] = '0' * 64
        self.manifest.write_text(json.dumps(data))
        self.check('SHA256 mismatch')


if __name__ == '__main__':
    unittest.main()
