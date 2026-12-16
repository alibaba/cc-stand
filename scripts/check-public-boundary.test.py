#!/usr/bin/env python3
"""Exercise the public gate against allowed public APIs and internal artifacts."""
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent

class PublicBoundaryTest(unittest.TestCase):
    def check(self, body, accepted, artifact=None, *, remove_tracked=False, expected_error=None):
        with tempfile.TemporaryDirectory(prefix='ccstand-boundary-') as directory:
            root = Path(directory)
            (root/'scripts').mkdir()
            shutil.copy2(ROOT/'scripts/check-public-boundary.sh', root/'scripts')
            shutil.copy2(ROOT/'.gitignore', root/'.gitignore')
            (root/'npm').mkdir()
            shutil.copy2(ROOT/'npm/.gitignore', root/'npm/.gitignore')
            (root/'example.txt').write_text(body)
            if artifact:
                target = root/artifact
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text('retired internal implementation')
            subprocess.run(['git','init','-q'], cwd=root, check=True)
            subprocess.run(['git','add','-f','.'], cwd=root, check=True)
            if remove_tracked:
                (root/'example.txt').unlink()
            result = subprocess.run(['sh','scripts/check-public-boundary.sh'], cwd=root, capture_output=True, text=True)
            self.assertEqual(result.returncode == 0, accepted, result.stdout + result.stderr)
            if expected_error:
                self.assertIn(expected_error, result.stderr)

    def test_no_match_does_not_hide_a_later_match(self):
        self.check('__SLS_PROJECT__', False, expected_error='public tree contains internal telemetry material')

    def test_missing_tracked_file_is_a_scan_error(self):
        self.check('public fixture', False, remove_tracked=True, expected_error='cannot scan the public tree')

    def test_public_apis_and_ordinary_identity_are_allowed(self):
        self.check('https://dashscope.aliyuncs.com/api/v1\nhttps://example.oss-cn-hangzhou.aliyuncs.com\nhttps://example.cn-hangzhou.log.aliyuncs.com\nhttps://www.alibaba.com\n庄潮丰 墨陌 王子敬 敬明 陈乐 秦粤 340282 223367 089108 AI00002605\n', True)

    def test_company_internal_hosts_are_rejected(self):
        for url in ('https://code.alibaba-inc.com/example', 'https://service.aliyun-inc.com/example', 'https://service.antfin-inc.com/example'):
            with self.subTest(url=url):
                self.check(url, False)

    def test_retired_internal_artifacts_are_rejected(self):
        for artifact in ('npm/telemetry-internal.js', 'dingconfig/testdata/review-invite-handoff-template.example.json', 'specs/epic-handoff-cli-ergonomics.md'):
            with self.subTest(artifact=artifact):
                self.check('public fixture', False, artifact)

if __name__ == '__main__':
    unittest.main()
