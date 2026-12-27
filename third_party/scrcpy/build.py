#!/usr/bin/env python3
"""Build and verify the pinned Android server without connecting to a device."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile

from fetch import ROOT, fetch

TASK = ':server:assembleRelease'


def assemble(source, gradle, sdk, offline):
    (source / 'local.properties').write_text(f'sdk.dir={sdk.resolve()}\n')
    command = [gradle, '-p', source, TASK, '--no-daemon', '--console=plain',
               '--no-configuration-cache', '-I', ROOT / 'build-info.gradle']
    if offline:
        command.append('--offline')
    result = subprocess.run(command, stdout=subprocess.PIPE, text=True)
    print(result.stdout, end='')
    result.check_returncode()
    builds = [line.removeprefix('scrcpy-build ') for line in result.stdout.splitlines()
              if line.startswith('scrcpy-build ')]
    if len(builds) != 1:
        raise SystemExit('Expected one scrcpy Gradle build identity')
    release = source / 'server/build/outputs/apk/release'
    metadata = json.loads((release / 'output-metadata.json').read_text())
    element, = metadata['elements']
    apk = release / 'server-release-unsigned.apk'
    if metadata['applicationId'] != 'com.genymobile.scrcpy' or element['outputFile'] != apk.name:
        raise SystemExit('Unexpected scrcpy release APK identity')
    return apk, element['versionName'], f'{builds[0]} {TASK}'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--gradle', required=True)
    parser.add_argument('--android-sdk', type=Path, required=True)
    parser.add_argument('--offline', action='store_true', help='Use only cached source and Gradle dependencies')
    parser.add_argument('--update-receipt', action='store_true', help='Regenerate artifact.json for review')
    args = parser.parse_args()
    receipt = ROOT / 'artifact.json'
    expected = None if args.update_receipt else json.loads(receipt.read_text())
    output = ROOT / 'build'
    output.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output) as temporary:
        source, commit = fetch(Path(temporary), args.offline)
        apk, version, build = assemble(source, args.gradle, args.android_sdk, args.offline)
        with apk.open('rb') as stream:
            digest = hashlib.file_digest(stream, 'sha256').hexdigest()
        actual = {'version': version, 'sourceCommit': commit, 'artifactSha256': digest,
                  'build': build, 'deviceExecution': False}
        if args.update_receipt:
            updated = Path(temporary) / receipt.name
            updated.write_text(json.dumps(actual, indent=2) + '\n')
            updated.replace(receipt)
        else:
            if not isinstance(expected, dict):
                raise SystemExit('Expected a scrcpy artifact.json object')
            differences = actual.keys() ^ expected.keys()
            for key in actual.keys() & expected.keys():
                if expected[key] != actual[key] or type(expected[key]) is not type(actual[key]):
                    differences.add(key)
            if differences:
                raise SystemExit('Pinned scrcpy receipt differs: ' + ', '.join(sorted(differences))
                                 + '\nActual: ' + json.dumps(actual))
        apk.replace(output / 'scrcpy-server')
        print(json.dumps(actual))


if __name__ == '__main__':
    main()
