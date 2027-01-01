"""Build the project sitemap and notify IndexNow only after a Pages deployment."""

import hashlib
import json
import os
from pathlib import Path
import re
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen
from xml.etree import ElementTree as ET

BASE = 'https://alibaba.github.io/cc-stand/'
PAGES = {'': 'index.html', 'docs/': 'docs/index.html', 'help.html': 'help.html',
         'gallery/': 'gallery/index.html', 'releases/': 'releases/index.html'}
DOCS = Path(__file__).resolve().parents[1] / 'web/scripts/docs-pages.json'
MANIFEST = 'page-digests.json'


def project_route(route):
    # The submit job checks out only this script. Former slugs are valid removal
    # notifications, but raw Markdown, query strings and nested paths never are.
    if not isinstance(route, str) or route == 'docs/user-guide/':
        return False
    return route in PAGES or route == 'docs.html' or re.fullmatch(r'docs/[a-z0-9]+(?:-[a-z0-9]+)*/', route) is not None


def pages():
    entries = json.loads(DOCS.read_text(encoding='utf-8'))
    if not isinstance(entries, list) or not entries:
        raise ValueError('Expected a non-empty document registry')
    routes = PAGES.copy()
    for entry in entries:
        slug = entry.get('slug') if isinstance(entry, dict) else None
        route = f'docs/{slug}/'
        if not isinstance(slug, str) or not project_route(route) or route in routes:
            raise ValueError(f'Invalid or duplicate document slug: {slug!r}')
        routes[route] = route + 'index.html'
    return routes


def build(root):
    sitemap = ET.Element('urlset', xmlns='http://www.sitemaps.org/schemas/sitemap/0.9')
    digests = {}
    for route, filename in pages().items():
        path = root / filename
        if route == 'releases/' and not path.exists():
            continue  # A fresh installation may not have a stable release yet.
        ET.SubElement(ET.SubElement(sitemap, 'url'), 'loc').text = BASE + route
        digest = hashlib.sha256(path.read_bytes())
        if not route:
            for asset in ('contributors.json', 'site.js', 'community.js'):
                if (root / asset).is_file():
                    digest.update((root / asset).read_bytes())
        elif route == 'gallery/':
            for asset in ('gallery/gallery.js', 'plugin-gallery/index.json'):
                if (root / asset).is_file():
                    digest.update((root / asset).read_bytes())
        digests[route] = digest.hexdigest()
    ET.indent(sitemap)
    ET.ElementTree(sitemap).write(root / 'sitemap.xml', encoding='utf-8', xml_declaration=True)
    (root / MANIFEST).write_text(json.dumps(digests), encoding='utf-8')
    return digests


def previous():
    try:
        with urlopen(BASE + MANIFEST, timeout=10) as response:
            data = json.loads(response.read(65536))
            if isinstance(data, dict):
                return data
    except HTTPError as error:
        if error.code == 404:
            return {}
    except (OSError, ValueError):
        pass
    print('::warning::Could not compare published Pages content. Skipping IndexNow.')
    return None


def changed(before, after):
    return [route for route in after | before
            if project_route(route) and before.get(route) != after.get(route)]


def submit(routes, key):
    if not isinstance(routes, list) or not routes or not all(map(project_route, routes)):
        raise ValueError('Expected known project pages')
    location = BASE + key + '.txt'
    # The Pages CDN may take a moment to serve a new key.
    for attempt in range(6):
        try:
            with urlopen(location, timeout=10) as response:
                if response.geturl() == location and response.read(256) == key.encode():
                    break
        except URLError:
            pass
        if attempt < 5:
            time.sleep(10)
    else:
        raise RuntimeError('IndexNow verification file not available on Pages')
    payload = {'host': urlsplit(BASE).hostname, 'key': key, 'keyLocation': location,
               'urlList': [BASE + route for route in routes]}
    request = Request('https://api.indexnow.org/indexnow', json.dumps(payload).encode(),
                      {'Content-Type': 'application/json; charset=utf-8'})
    with urlopen(request, timeout=20) as response:
        if response.status not in (200, 202):
            raise RuntimeError(f'Unexpected IndexNow response: {response.status}')
        status = 'received' if response.status == 200 else 'key verification pending'
        print(f'IndexNow HTTP {response.status} ({status}):', *payload['urlList'])


if __name__ == '__main__':
    mode, arg = sys.argv[1:]
    key = os.environ.get('INDEXNOW_KEY', '')
    if key and not re.fullmatch('[a-zA-Z0-9-]{8,128}', key):
        raise ValueError('Invalid IndexNow key format')
    if mode == 'build':
        root = Path(arg)
        current = build(root)
        if key:
            (root / (key + '.txt')).write_text(key, encoding='utf-8')
            old = previous()
            if old is not None:
                routes = changed(old, current)
                with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as output:
                    print('routes=' + json.dumps(routes), file=output)
        else:
            print('::notice::IndexNow not configured. Generated sitemap only.')
    elif mode == 'submit' and key:
        submit(json.loads(arg), key)
    else:
        raise ValueError('Expected build <directory> or submit <routes> with a key')
