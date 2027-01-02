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
            guides = [route for route in search.pages() if route != 'docs/' and route.startswith('docs/')]
            documents = json.loads(search.DOCS.read_text(encoding='utf-8'))
            self.assertEqual(guides, ['docs/' + item['slug'] + '/' for item in documents])
            self.assertIn('docs/getting-started/', guides)
            for route in ['docs/', 'gallery/', *guides, 'docs/unlisted/']:
                (root / route).mkdir(parents=True)
                (root / route / 'index.html').write_text('first')
            initial = search.build(root)
            self.assertEqual(search.changed({}, initial), ['', 'docs/', 'help.html', 'gallery/', *guides])
            self.assertEqual(search.changed(initial, search.build(root)), [])
            (root / 'releases').mkdir()
            (root / 'releases/index.html').write_text('v1')
            (root / 'docs/index.html').write_text('second')
            current = search.build(root)
            self.assertEqual(search.changed(initial, current), ['docs/', 'releases/'])
            self.assertEqual(json.loads((root / search.MANIFEST).read_text()), current)
            xml = ET.parse(root / 'sitemap.xml')
            self.assertEqual(xml.findall('.//{*}loc')[0].tag, '{http://www.sitemaps.org/schemas/sitemap/0.9}loc')
            self.assertEqual([node.text for node in xml.findall('.//{*}loc')],
                             [BASE + route for route in ['', 'docs/', 'help.html', 'gallery/', 'releases/', *guides]])
            (root / guides[0] / 'index.html').write_text('second')
            updated = search.build(root)
            self.assertEqual(search.changed(current, updated), [guides[0]])
            (root / 'contributors.json').write_text('second')
            (root / 'releases/index.html').unlink()
            self.assertEqual(search.changed(updated, search.build(root)), ['', 'releases/'])
            (root / guides[0] / 'index.html').unlink()
            with self.assertRaises(FileNotFoundError):
                search.build(root)

    def test_document_registry_rejects_invalid_and_duplicate_slugs(self):
        with patch.object(search, 'DOCS') as registry:
            for entries in [[], {}, [{}], [{'slug': 1}], [{'slug': '../help.html'}],
                            [{'slug': 'user-guide'}], [{'slug': 'guide'}, {'slug': 'guide'}]]:
                registry.read_text.return_value = json.dumps(entries)
                with self.subTest(entries=entries), self.assertRaises(ValueError):
                    search.pages()

    def test_only_well_formed_removed_pages_are_notified(self):
        before = {'docs/old-guide/': 'a' * 64, 'docs/../': 'b' * 64, 'unrelated/': 'c' * 64}
        self.assertEqual(search.changed(before, {'docs/new-guide/': 'd' * 64}),
                         ['docs/new-guide/', 'docs/old-guide/'])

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
            # The post-deployment checkout does not include the document registry.
            responses = [verification, result]
            with patch.object(search, 'DOCS', None), patch.object(search, 'urlopen', side_effect=responses) as send:
                search.submit(['', 'docs.html', 'docs/getting-started/', 'docs/old-guide/'], key)
                check, post = send.call_args_list
                self.assertEqual(check.args[0], location)
                request = post.args[0]
                self.assertEqual(request.full_url, 'https://api.indexnow.org/indexnow')
                self.assertEqual(json.loads(request.data), {
                    'host': 'alibaba.github.io', 'key': key, 'keyLocation': location,
                    'urlList': [BASE, BASE + 'docs.html', BASE + 'docs/getting-started/', BASE + 'docs/old-guide/'],
                })

    def test_rejects_wrong_keys_and_out_of_scope_urls(self):
        with patch.object(search, 'urlopen') as send, patch.object(search.time, 'sleep'):
            for routes in ([], ['../'], ['https://example.org'], ['#demo'], ['help.html?doc=a'],
                           ['docs/../'], ['docs/%2e%2e/'], ['docs/x/#demo'], ['docs/slug/index.html'],
                           ['docs/user-guide/'], ['docs/x?query/'], ['docs/a/b/'], [{}]):
                with self.assertRaises(ValueError):
                    search.submit(routes, 'test-key')
            send.assert_not_called()
            with self.assertRaises(RuntimeError):
                search.submit(['docs.html'], 'test-key')
            self.assertTrue(all(call.args[0] == BASE + 'test-key.txt' for call in send.call_args_list))


if __name__ == '__main__':
    unittest.main()
