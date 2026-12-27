#!/usr/bin/env python3
"""Acquire the reviewed scrcpy archive and extract its pinned source."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil
import tarfile
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parent


def verify(archive, lock):
    with archive.open('rb') as stream:
        if hashlib.file_digest(stream, 'sha256').hexdigest() != lock['archiveSha256']:
            raise SystemExit('Pinned scrcpy archive changed')


def fetch(destination, offline):
    lock = json.loads((ROOT / 'source.lock.json').read_text())
    commit = lock['commit']
    archive = ROOT / 'source.tar.gz'
    if archive.exists():
        verify(archive, lock)
    else:
        if offline:
            raise SystemExit(f'Offline build requires {archive}')
        with tempfile.TemporaryDirectory(dir=ROOT) as temporary:
            download = Path(temporary) / archive.name
            with urllib.request.urlopen(lock['url'], timeout=60) as src, download.open('wb') as out:
                shutil.copyfileobj(src, out)
            verify(download, lock)
            download.replace(archive)

    # A persistent runner may have a source/ left over from a different pin.
    with tarfile.open(archive) as bundle:
        bundle.extractall(destination, filter='data')
    source = destination / ('scrcpy-' + commit)
    if (source / 'LICENSE').read_text().rstrip('\n') != (ROOT / 'LICENSE').read_text().rstrip('\n'):
        raise SystemExit('Review the changed scrcpy LICENSE before building')
    print('Pinned scrcpy source', commit, lock['archiveSha256'])
    return source, commit


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--offline', action='store_true')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(dir=ROOT) as temporary:
        source, _ = fetch(Path(temporary), args.offline)
        if not (ROOT / 'source').exists():
            source.rename(ROOT / 'source')
