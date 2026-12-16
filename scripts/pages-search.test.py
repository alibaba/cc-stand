"""Offline tests for the project Pages search integration."""

import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import MagicMock, patch
from urllib.error import HTTPError
from xml.etree import ElementTree as ET

spec = importlib.util.spec_from_file_location('pages_search', Path(__file__).with_name('pages-search.py'))
search = importlib.util.module_from_spec(spec)
spec.loader.exec_module(search)
BASE = 'https://alibaba.github.io/cc-stand/'


class SearchTest(unittest.TestCase):
    def test_published_routes_and_deltas(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ['index.html', 'help.html', 'docs.html', 'google-test.html', 'contributors.json']:
                (root / name).write_text('first')
            initial = search.build(root)
            self.assertEqual(search.changed({}, initial), ['', 'docs.html', 'help.html'])
            self.assertEqual(search.changed(initial, search.build(root)), [])
            (root / 'releases').mkdir()
            (root / 'releases/index.html').write_text('v1')
            (root / 'docs.html').write_text('second')
            current = search.build(root)
            self.assertEqual(search.changed(initial, current), ['docs.html', 'releases/'])
            self.assertEqual(json.loads((root / search.MANIFEST).read_text()), current)
            xml = ET.parse(root / 'sitemap.xml')
            self.assertEqual(xml.findall('.//{*}loc')[0].tag, '{http://www.sitemaps.org/schemas/sitemap/0.9}loc')
            self.assertEqual([node.text for node in xml.findall('.//{*}loc')],
                             [BASE, BASE + 'docs.html', BASE + 'help.html', BASE + 'releases/'])
            (root / 'contributors.json').write_text('second')
            (root / 'releases/index.html').unlink()
            self.assertEqual(search.changed(current, search.build(root)), ['', 'releases/'])

    def test_manifest_errors_do_not_resubmit_every_page(self):
        for code, expected in [(404, {}), (503, None)]:
            with patch.object(search, 'urlopen', side_effect=HTTPError(BASE, code, '', {}, None)):
                self.assertEqual(search.previous(), expected)

    def test_notify_only_after_key_is_live(self):
        key = 'test-indexnow-key'
        location = BASE + key + '.txt'
        for status in (200, 202):
            verification, result = MagicMock(), MagicMock()
            response = verification.__enter__.return_value
            response.read.return_value = key.encode()
            response.geturl.return_value = location
            result.__enter__.return_value.status = status
            with patch.object(search, 'urlopen', side_effect=[verification, result]) as send:
                search.submit(['', 'docs.html'], key)
                check, post = send.call_args_list
                self.assertEqual(check.args[0], location)
                request = post.args[0]
                self.assertEqual(request.full_url, 'https://api.indexnow.org/indexnow')
                self.assertEqual(json.loads(request.data), {
                    'host': 'alibaba.github.io', 'key': key, 'keyLocation': location,
                    'urlList': [BASE, BASE + 'docs.html'],
                })

    def test_rejects_wrong_keys_and_out_of_scope_urls(self):
        with patch.object(search, 'urlopen') as send, patch.object(search.time, 'sleep'):
            for routes in ([], ['../'], ['https://example.org'], ['#demo'], ['help.html?doc=a']):
                with self.assertRaises(ValueError):
                    search.submit(routes, 'test-key')
            send.assert_not_called()
            with self.assertRaises(RuntimeError):
                search.submit(['docs.html'], 'test-key')
            self.assertTrue(all(call.args[0] == BASE + 'test-key.txt' for call in send.call_args_list))


if __name__ == '__main__':
    unittest.main()
