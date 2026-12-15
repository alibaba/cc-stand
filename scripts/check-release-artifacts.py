#!/usr/bin/env python3
"""Verify the exact assets destined for GitHub Releases, without unpacking to disk."""

import argparse
import hashlib
import json
from pathlib import Path
import sys
import tarfile
import zipfile


def require(condition, message):
    if not condition:
        raise ValueError(message)


def check_archive(path, executable):
    if path.suffix == '.zip':
        with zipfile.ZipFile(path) as package:
            require(package.namelist() == [executable] and
                    package.getinfo(executable).file_size > 0 and package.testzip() is None,
                    f'{path.name}: expected only {executable}')
    else:
        with tarfile.open(path, 'r:gz') as package:
            require(package.getnames() == [executable], f'{path.name}: expected only {executable}')
            entry = package.getmember(executable)
            require(entry.isfile() and entry.size > 0 and entry.mode & 0o111,
                    f'{executable}: empty or not executable')


def check_launcher(path, tag):
    with tarfile.open(path, 'r:gz') as package:
        for name in ['package.json', 'install.js', 'run.js', 'telemetry.js']:
            entry = package.getmember(f'package/{name}')
            require(entry.isfile() and entry.size > 0, f'{path.name}: invalid {name}')
        pkg = json.load(package.extractfile('package/package.json'))
        require(pkg['name'] == 'cc-stand' and 'v' + pkg['version'] == tag,
                f'{path.name}: package name or version mismatch')
        require(pkg['bin']['cc-stand'] == 'run.js', f'{path.name}: missing launcher')


def check(tag, directory):
    manifest = json.loads((directory / 'latest.json').read_text())
    require(manifest['version'] == tag, 'latest.json version mismatch')
    platforms = {f'{os}-{arch}' for os in ('linux', 'darwin', 'windows')
                 for arch in ('amd64', 'arm64')}
    require(set(manifest['downloads']) == platforms, 'expected all six download links')
    launcher = f'cc-stand-{tag[1:]}.tgz'
    expected = {launcher}
    for platform in sorted(platforms):
        stem = f'cc-stand-{tag}-{platform}'
        windows = platform.startswith('windows-')
        name = stem + ('.zip' if windows else '.tar.gz')
        expected.add(name)
        require(manifest['downloads'][platform].endswith(f'/{tag}/{name}'),
                f'{platform}: incorrect download URL')
        check_archive(directory / name, stem + ('.exe' if windows else ''))
    check_launcher(directory / launcher, tag)

    files = {entry['name']: entry for entry in manifest['files']}
    require(set(files) == expected | {'checksums.txt'} and len(files) == len(manifest['files']),
            'latest.json must list each archive and checksums.txt once')
    require({p.name for p in directory.iterdir()} == set(files) | {'latest.json'},
            'unexpected or missing release files')
    lines = (directory / 'checksums.txt').read_text().splitlines()
    sums = {name: digest for digest, name in (line.split() for line in lines)}
    require(set(sums) == expected and len(lines) == len(expected), 'incorrect checksum entries')
    for name in sorted(expected):
        path = directory / name
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        require(digest == sums[name] == files[name]['sha256'], f'{name}: SHA256 mismatch')
        require(path.stat().st_size == files[name]['size'], f'{name}: size mismatch')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('tag')
    parser.add_argument('directory', type=Path)
    args = parser.parse_args()
    try:
        check(args.tag, args.directory)
    except (KeyError, OSError, ValueError, tarfile.TarError, zipfile.BadZipFile) as error:
        sys.exit(f'Invalid release: {error}')
    print(f'{args.tag}: verified six platform archives, npm launcher, checksums and latest.json')
