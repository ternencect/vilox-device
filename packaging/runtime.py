#!/usr/bin/env python3
"""Build the prebuilt native runtime payload consumed by the Vilox packaging flow.

Produces one directory containing:
    native/vilox-device.apk                   Android executor (unsigned release)
    native/scrcpy-server                      pinned third_party scrcpy server artifact
    native/compliance/                        mobile inventory, notices and provenance
    native/harmony/entry-default-unsigned.hap  Harmony default HAP (macOS only)
    native/harmony/entry-ohosTest-unsigned.hap Harmony ohosTest HAP (macOS only)
    native/ios-simulator/...                  iOS simulator test products (macOS only)
    native/ios-physical/...                   iOS physical test products (macOS only)
    templates/ios/                            iOS project template for device preparation
    web/vilox-harmony.zip                     unsigned Harmony project archive

No command signs executables with a machine identity or installs anything;
executors ship unsigned and device preparation signs frozen copies locally.
"""
from pathlib import Path
import argparse
import hashlib
import json
import os
import re
import runpy
import shutil
import subprocess
import sys
import tempfile
import time
import zipfile

ROOT = Path(__file__).resolve().parent.parent

# Names excluded when freezing source trees into the build work copy and into
# the templates payload. These are basename globs; build state, VCS metadata
# and local-only operator files must never enter a payload.
IGNORED = shutil.ignore_patterns(
    'node_modules', '.toolchains', '.checks', 'dist', 'target', 'build',
    '.gradle', '.idea', '.kotlin', '.hvigor', '.build', '.cxx', 'oh_modules',
    '__pycache__', '.git', '.vilox', 'runs', '.playwright-cli', '.state',
    '.swiftpm', 'source.tar.gz', 'local.properties', '.DS_Store',
    '__vilox_draft__.vilox.ts', '*.log', 'DerivedData', '*.xcuserstate')

REQUIRED = ('native/vilox-device.apk', 'native/scrcpy-server', 'native/compliance/sbom.json',
            'templates/ios/Vilox.xcodeproj/project.pbxproj', 'web/vilox-harmony.zip')
if sys.platform == 'darwin':
    REQUIRED += ('native/harmony/entry-default-unsigned.hap',
                 'native/harmony/entry-ohosTest-unsigned.hap',
                 'native/ios-simulator/vilox-simulator.xctestrun')


def numeric_version_parts(name):
    parts = name.split('.')
    if not parts or any(not part.isdigit() or str(int(part)) != part for part in parts):
        return None
    return tuple(int(part) for part in parts)


def valid_harmony_sdk_root(root):
    root = Path(root).expanduser()
    return ((root / 'toolchains' / 'hdc').is_file()
            and (root / 'native' / 'llvm').is_dir()
            and (root / 'ets').is_dir()
            and (root / 'js').is_dir())


def normalize_harmony_sdk(candidate):
    # hvigor expects OHOS_BASE_SDK_HOME to be the parent directory that holds
    # per-API-version subdirectories such as "26.0.0". Operators commonly
    # point it at the API directory itself; normalize that form by walking up
    # one level so both spellings work. Returns (sdk_root, api_dir) or None.
    candidate = Path(candidate).expanduser().resolve()
    if not candidate.is_dir():
        return None
    if valid_harmony_sdk_root(candidate):
        # candidate itself is an API directory; lift to the parent SDK root.
        parent = candidate.parent
        if numeric_version_parts(candidate.name) is not None or candidate.name == 'openharmony':
            return parent, candidate
        # The directory has the API layout but its name is not a version; treat
        # it as a single-version SDK root containing only itself.
        return candidate, candidate
    # candidate may be a parent SDK root; pick the newest usable API directory.
    children = []
    try:
        children = sorted((child for child in candidate.iterdir() if child.is_dir()),
                          key=lambda child: numeric_version_parts(child.name) or (), reverse=True)
    except OSError:
        children = []
    for child in children:
        if numeric_version_parts(child.name) is not None and valid_harmony_sdk_root(child):
            return candidate, child
    default = candidate / 'default' / 'openharmony'
    if valid_harmony_sdk_root(default):
        return candidate, default
    return None


def resolve_harmony_sdk():
    # Resolve to a (sdk_root, api_dir, source) triple. sdk_root is what hvigor
    # consumes via OHOS_BASE_SDK_HOME; api_dir is where the native compiler and
    # sysroot live. Explicit operator overrides always beat discovery and the
    # repository-pinned copy.
    explicit = os.environ.get('OHOS_BASE_SDK_HOME')
    if explicit:
        resolved = normalize_harmony_sdk(explicit)
        if resolved:
            sdk_root, api_dir = resolved
            return sdk_root, api_dir, 'OHOS_BASE_SDK_HOME'
        raise SystemExit('OHOS_BASE_SDK_HOME does not contain a usable OpenHarmony SDK: ' + str(explicit))
    deveco = os.environ.get('DEVECO_SDK_HOME')
    if not deveco and sys.platform == 'darwin':
        deveco = '/Applications/DevEco-Studio.app/Contents/sdk'
    for root in [deveco, Path.home() / 'Library/Huawei/Sdk/openharmony']:
        if not root:
            continue
        resolved = normalize_harmony_sdk(root)
        if resolved:
            sdk_root, api_dir = resolved
            return sdk_root, api_dir, 'local discovery'
    pinned_root = ROOT / '.toolchains/ohos-sdk-26'
    resolved = normalize_harmony_sdk(pinned_root)
    if resolved:
        sdk_root, api_dir = resolved
        return sdk_root, api_dir, 'pinned .toolchains SDK'
    raise SystemExit('OpenHarmony SDK is required to build current Harmony sources; set OHOS_BASE_SDK_HOME or prepare .toolchains/ohos-sdk-26')


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + '\n')


def run(command, **kwargs):
    subprocess.run([str(item) for item in command], check=True, **kwargs)


def copy_ios_products(derived, destination, descriptor_name):
    """Copy one xcodebuild test-products layout into the payload.

    The xctestrun file generated in the build root is renamed to the fixed
    payload descriptor name; its internal paths are all __TESTROOT__-relative,
    so the frozen preparation snapshot logic only depends on the directory
    layout, not the file name. Only the xctestrun and the product directory it
    names are payload material.
    """
    products = Path(derived) / 'Build/Products'
    runs = sorted(products.glob('*.xctestrun'))
    if len(runs) != 1:
        raise SystemExit('iOS build produced an ambiguous xctestrun inventory: ' + str(products))
    destination.mkdir(parents=True)
    for entry in products.iterdir():
        if entry.name.startswith('.'):
            continue
        target = destination / entry.name
        if entry.suffix == '.xctestrun':
            shutil.copy2(entry, destination / descriptor_name)
        elif entry.is_dir():
            shutil.copytree(entry, target, symlinks=True)


def read_manifest(root):
    native = json.loads((root / "contracts/generated/native-source-manifest.json").read_text())
    return {
        "version": (root / "VERSION").read_text().strip(),
        "nativeSchemaHash": digest(root / "contracts/generated/native-schema.json"),
        "executors": {platform: info["sourceHash"] for platform, info in native.items()},
    }


def build(output, gradle, scrcpy=None, without_ios_physical=False):
    output = output.resolve()
    gradle = Path(gradle).expanduser().resolve()
    if not gradle.is_file():
        raise SystemExit('Gradle is required to build current Android sources: ' + str(gradle))
    scrcpy = (scrcpy.expanduser().resolve() if scrcpy
              else ROOT / 'third_party/scrcpy/build/scrcpy-server')
    output.mkdir(parents=True, exist_ok=False)
    try:
        run(['python3', ROOT / 'contracts/generate.py', '--check'], cwd=ROOT)
        # Templates include precompiled UiTest bridges. Copying their manifest
        # identity alone cannot prove they were built from the current C++ source.
        # Verify both ABIs without changing the frozen inputs or building a HAP.
        run(['python3', ROOT / 'scripts/build-harmony.py', '--bridge-only', '--check-bridge'], cwd=ROOT)
        # Frozen compile inputs and intermediate outputs belong to this build only;
        # final payloads and logs stay in the caller's output root.
        with tempfile.TemporaryDirectory(prefix='vilox-runtime-build-') as temporary:
            _build(output, Path(temporary), gradle, scrcpy, without_ios_physical)
    except BaseException as error:
        write_json(output / 'build-error.json', {'errorType': type(error).__name__, 'installable': False})
        raise
    check_files(output)
    source = read_manifest(ROOT)
    write_json(output / "device-runtime.json", source)
    print(json.dumps({'status': 'built', 'runtime': str(output)}))


def _build(output, work, gradle, scrcpy, without_ios_physical):
    native = output / 'native'
    native.mkdir(parents=True)
    # Compile inputs for every executor are frozen into one work copy. Harmony
    # builds resolve contracts/, scripts/ and device/ relative to that copy's
    # repository root, and contracts/generate.py hashes the full executor
    # source graph including providers/android/assets/app-command.sh, so all
    # of them stay under it.
    shutil.copytree(ROOT / 'contracts', work / 'contracts', ignore=IGNORED)
    shutil.copytree(ROOT / 'scripts', work / 'scripts', ignore=IGNORED)
    shutil.copytree(ROOT / 'providers/android', work / 'providers/android', ignore=IGNORED)
    shutil.copytree(ROOT / 'device', work / 'device', ignore=IGNORED)
    android = work / 'device/android'
    android_environment = dict(os.environ)
    android_environment.setdefault('ANDROID_HOME', str(Path.home() / 'Android/sdk'))
    android_command = [gradle, '-p', android, '-I', ROOT / 'packaging/android-inventory.gradle',
                       ':app:assembleRelease', ':app:viloxRuntimeInventory', '--no-daemon']
    with (output / 'android-build.log').open('wb') as log:
        run(android_command, env=android_environment, stdout=log, stderr=subprocess.STDOUT)
    release_apk = android / 'app/build/outputs/apk/release/app-release-unsigned.apk'
    if not release_apk.is_file():
        raise SystemExit('Android release build did not produce app-release-unsigned.apk')
    shutil.copy2(release_apk, native / 'vilox-device.apk')
    write_mobile_inventory(work, native / 'compliance')
    expected_schema = digest(ROOT / 'contracts/generated/native-schema.json')
    with zipfile.ZipFile(native / 'vilox-device.apk') as archive:
        if hashlib.sha256(archive.read('assets/schema.json')).hexdigest() != expected_schema:
            raise SystemExit('APK schema asset differs from the compiled protocol')
    sdk = Path(os.environ.get('ANDROID_HOME') or Path.home() / 'Android/sdk')
    build_tools = sorted((path for path in (sdk / 'build-tools').glob('*/aapt')
                          if re.fullmatch(r'[0-9]+(\.[0-9]+)*', path.parent.name)),
                         key=lambda path: tuple(int(part) for part in path.parent.name.split('.')))
    if not build_tools:
        raise SystemExit('Android aapt required to verify actual APK package identities')
    executor_version = {}
    for line in (android / 'app/executor-version.properties').read_text().splitlines():
        key, separator, value = line.partition('=')
        if separator:
            executor_version[key.strip()] = value.strip()
    badging = subprocess.check_output([str(build_tools[-1]), 'dump', 'badging', str(native / 'vilox-device.apk')], text=True)
    actual_package = re.match(r"package: name='([^']+)' versionCode='([0-9]+)' versionName='([^']*)'", badging)
    if not actual_package or actual_package[1] != 'dev.vilox.mobile':
        raise SystemExit('Actual APK package identity differs: vilox-device.apk')
    if actual_package[2] != executor_version.get('versionCode'):
        raise SystemExit('Actual APK versionCode differs from the generated executor version: vilox-device.apk')
    signature = subprocess.run(
        [build_tools[-1].with_name('apksigner'), 'verify', native / 'vilox-device.apk'],
        capture_output=True, text=True,
    )
    if signature.returncode != 1 or 'Missing META-INF/MANIFEST.MF' not in signature.stderr:
        raise SystemExit('The Android release payload must contain an unsigned APK: '
                         + (signature.stdout + signature.stderr).strip())
    # Harmony executor: both HAPs of one executor share a version code, built
    # unsigned. Device preparation signs frozen copies with the operator's own
    # DevEco debug material on the machine that runs the engine; no publisher
    # key or build-machine identity ever enters the payload. DevEco is a macOS
    # toolchain, so the HAP build joins the payload on the same platform
    # condition as iOS.
    harmony_project = work / 'device/harmony'
    # Export the unsigned source project before Hvigor writes local build state.
    profile = json.loads((harmony_project / 'build-profile.json5').read_text())
    if profile['app'].get('signingConfigs') or any(
        path.suffix.lower() in {'.p12', '.p7b', '.cer', '.jks', '.keystore', '.pem', '.key'}
        or path.name == 'material' for path in harmony_project.rglob('*')
    ):
        raise SystemExit('Use a clean HarmonyOS project without personal signing material')
    (output / 'web').mkdir()
    shutil.make_archive(str(output / 'web/vilox-harmony'), 'zip', harmony_project.parent, 'harmony')
    if sys.platform == 'darwin':
        harmony_native = native / 'harmony'
        harmony_native.mkdir()
        harmony_sdk_root, harmony_api_dir, harmony_sdk_source = resolve_harmony_sdk()
        print('Using HarmonyOS SDK from ' + harmony_sdk_source + ': root=' + str(harmony_sdk_root) + ' api=' + str(harmony_api_dir))
        harmony_version_code = int(time.time())
        for target in ['default', 'ohosTest']:
            harmony_command = ['python3', work / 'scripts/build-harmony.py', '--target', target,
                               '--version-code', str(harmony_version_code),
                               '--sdk', harmony_sdk_root, '--api-dir', harmony_api_dir]
            with (output / ('harmony-' + target + '-build.log')).open('wb') as log:
                run(harmony_command, cwd=work, stdout=log, stderr=subprocess.STDOUT)
            artifact = work / ('device/harmony/entry/build/default/outputs/' + target + '/entry-' + target + '-unsigned.hap')
            shutil.copy2(artifact, harmony_native / ('entry-' + target + '-unsigned.hap'))
    # iOS executors: simulator and physical products are separate builds. The
    # simulator product uses the explicit local ad-hoc identity; the physical
    # product ships unsigned by xcodebuild and is re-signed by brand-runner.py
    # at preparation time with the device owner's own certificate and profile.
    ios_source = work / 'device/ios'
    shutil.copytree(ROOT / 'device/ios', output / 'templates/ios', ignore=IGNORED)
    if sys.platform == 'darwin':
        ios_sim_derived = work / 'ios-simulator-derived'
        simulator_command = ['xcodebuild', '-project', ios_source / 'Vilox.xcodeproj', '-scheme', 'ViloxAutomation',
                             '-sdk', 'iphonesimulator', '-destination', 'generic/platform=iOS Simulator',
                             '-derivedDataPath', ios_sim_derived,
                             'CODE_SIGNING_ALLOWED=YES', 'CODE_SIGNING_REQUIRED=YES', 'CODE_SIGN_STYLE=Manual',
                             'CODE_SIGN_IDENTITY=-', 'DEVELOPMENT_TEAM=', 'build-for-testing']
        with (output / 'ios-simulator-build.log').open('wb') as log:
            run(simulator_command, stdout=log, stderr=subprocess.STDOUT)
        copy_ios_products(ios_sim_derived, native / 'ios-simulator', 'vilox-simulator.xctestrun')
        shutil.rmtree(ios_sim_derived)
        if not without_ios_physical:
            ios_phys_derived = work / 'ios-physical-derived'
            physical_command = ['xcodebuild', '-project', ios_source / 'Vilox.xcodeproj', '-scheme', 'ViloxAutomation',
                                '-sdk', 'iphoneos', '-destination', 'generic/platform=iOS',
                                '-derivedDataPath', ios_phys_derived,
                                'CODE_SIGNING_ALLOWED=NO', 'build-for-testing']
            with (output / 'ios-physical-build.log').open('wb') as log:
                run(physical_command, stdout=log, stderr=subprocess.STDOUT)
            copy_ios_products(ios_phys_derived, native / 'ios-physical', 'vilox-physical.xctestrun')
    shutil.copy2(scrcpy, native / 'scrcpy-server')


def write_mobile_inventory(work, output):
    # Vilox loads runtime.py by path and has its own mobile_licenses module.
    collector = runpy.run_path(str(ROOT / 'packaging/mobile_licenses.py'))
    for name in ('LICENSE', 'NOTICE'):
        shutil.copy2(ROOT / name, work / name)
    components, missing = collector['collect_resolved'](work, output, ROOT / '.checks/license-source-cache')
    write_json(output / 'sbom.json', {'components': components, 'unresolved': missing})
    if missing:
        raise SystemExit(f'Unresolved mobile dependencies: {output / "sbom.json"}')


def check_files(output):
    for name in REQUIRED:
        if not (output / name).is_file():
            raise SystemExit('Required runtime payload missing: ' + name)
    provenance = json.loads((ROOT / 'third_party/scrcpy/artifact.json').read_text())
    if digest(output / 'native/scrcpy-server') != provenance['artifactSha256']:
        raise SystemExit('Pinned scrcpy artifact hash differs')


def check_complete(output):
    """Validate a supplied Runtime before release or integration into Vilox."""
    check_files(output)
    check_mobile_inventory(output / 'native/compliance')


def check_mobile_inventory(compliance):
    inventory = json.loads((compliance / 'sbom.json').read_text())
    kinds = {entry['kind'] for entry in inventory['components']}
    if inventory['unresolved'] != [] or not {'maven-native-runtime', 'ohpm-native-runtime-graph'} <= kinds:
        raise SystemExit('Incomplete mobile dependency inventory')
    for entry in inventory['components']:
        if entry['kind'] == 'maven-native-runtime':
            declarations = entry.get('licenseDeclarations')
            if not declarations or not all(item['name'].strip() for item in declarations):
                raise SystemExit('Missing mobile license declaration: ' + entry['name'])
        if entry['kind'] != 'ohpm-native-runtime-graph' and not entry.get('observedLicenseFiles'):
            raise SystemExit('Missing mobile license text: ' + entry['name'])
        if entry['kind'] in ('maven-native-runtime', 'ohpm-native-runtime-graph') and not entry.get('metadataProvenance'):
            raise SystemExit('Missing mobile provenance: ' + entry['name'])
        for group, folder in [('observedLicenseFiles', 'licenses'), ('metadataProvenance', 'provenance')]:
            for document in entry.get(group, []):
                identity = document['sha256']
                if (not re.fullmatch('[0-9a-f]{64}', identity)
                        or document['path'] != f'{folder}/{identity}'
                        or not (compliance / document['path']).is_file()
                        or digest(compliance / document['path']) != identity):
                    raise SystemExit('Mobile dependency document differs: ' + document['name'])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True,
                        help='new prebuilt runtime directory to produce')
    parser.add_argument('--gradle', type=Path, required=True,
                        help='Gradle executable used for the Android executor build')
    parser.add_argument('--scrcpy', type=Path,
                        help='prebuilt scrcpy-server artifact; defaults to '
                             'third_party/scrcpy/build/scrcpy-server')
    parser.add_argument('--without-ios-physical', action='store_true',
                        help='explicitly build without the physical iOS executor; simulators remain supported')
    args = parser.parse_args()
    build(args.output, args.gradle, scrcpy=args.scrcpy,
          without_ios_physical=args.without_ios_physical)


if __name__ == '__main__':
    main()
