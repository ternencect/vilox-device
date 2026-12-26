#!/usr/bin/env python3
"""Build and verify the signed assets for a vilox-device GitHub release.

Produces in a fresh --output directory:

    vilox-device-<version>-darwin-arm64.tar.gz
        vilox-device/{bin/vilox-device, native/, templates/, web/,
                     device-runtime.json, LICENSE, NOTICE}
    vilox-device-runtime-<version>-darwin-arm64.tar.gz
        runtime/{native/, templates/, web/, device-runtime.json}
    SHA256SUMS
        one digest line for each archive; both consumers trust this list
    SHA256SUMS.sig
        present only when --signing-key names an external PKCS8 Ed25519
        PEM key. The signed message is "vilox-device release <version>"
        plus the SHA256SUMS text, verified against the public key
        embedded in cmd/vilox-device/install.sh. The private key is
        supplied by the release pipeline; this script only reads the
        path it is given.

The version comes from the VERSION file, not arguments, so the archive
name, the mcp.Version stamped into the CLI, and the signed message
cannot drift apart.
"""
from pathlib import Path
import argparse
import base64
import gzip
import hashlib
import json
import re
import stat
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / "cmd" / "vilox-device" / "install.sh"
MODULE = "github.com/vilox-io/vilox-device"
REPOSITORY = "vilox-io/vilox-device"
PLATFORM = "darwin-arm64"
SEMVER = r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?"
# Ed25519 SubjectPublicKeyInfo DER header, the same encoding the
# installer's PEM prologue "MCowBQYDK2VwAyEA" carries.
SPKI_PREFIX = bytes.fromhex("302a300506032b6570032100")


def fail(message):
    raise SystemExit("vilox-device release: " + message)


def read_version():
    path = ROOT / "VERSION"
    if not path.is_file():
        fail("VERSION file is missing")
    version = path.read_text().strip()
    if not re.fullmatch(SEMVER, version):
        fail("VERSION is not semver: " + version)
    return version


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def trust_anchor():
    match = re.search(r"^RELEASE_PUBLIC_KEY='([A-Za-z0-9+/=]+)'$",
                      INSTALLER.read_text(), re.M)
    if not match:
        fail("installer release trust anchor is missing")
    public = base64.b64decode(match[1], validate=True)
    if len(public) != 32:
        fail("installer release trust anchor is not a raw Ed25519 public key")
    return public


def require_openssl3():
    result = subprocess.run(["openssl", "pkeyutl", "-help"],
                            capture_output=True, text=True)
    if "-rawin" not in (result.stdout + result.stderr):
        fail("Ed25519 signing requires OpenSSL 3 or newer on PATH")


def release_key(path):
    try:
        path = path.expanduser().resolve(strict=True)
    except FileNotFoundError as error:
        fail("release signing key does not exist: " + str(path))
    if path.is_relative_to(ROOT):
        fail("release signing key must not live inside the repository")
    if stat.S_IMODE(path.stat().st_mode) & 0o077:
        fail("release signing key must not be readable by group or others")
    return path


def require_runtime(runtime):
    for name in ("native", "templates", "web"):
        if not (runtime / name).is_dir():
            fail("runtime payload is missing " + name + "/")
    manifest = runtime / "device-runtime.json"
    if not manifest.is_file() or manifest.is_symlink():
        fail("runtime payload is missing device-runtime.json")
    try:
        descriptor = json.loads(manifest.read_text())
    except ValueError as error:
        fail("device-runtime.json is not JSON: " + str(error))
    if not isinstance(descriptor, dict):
        fail("device-runtime.json is not a JSON object")


def tree_members(root, arcroot):
    """Sorted (arcname, source) pairs; source None marks a directory entry."""
    members = [(arcroot, None)]
    for path in sorted(root.rglob("*")):
        if path.is_symlink():
            fail("payload contains a symlink: " + str(path))
        relative = path.relative_to(root).as_posix()
        if path.is_dir():
            members.append((arcroot + "/" + relative, None))
        elif path.is_file():
            if path.name == ".DS_Store":
                continue
            members.append((arcroot + "/" + relative, path))
    return members


def write_archive(members, archive):
    with archive.open("wb") as raw:
        with gzip.GzipFile(fileobj=raw, mode="wb", mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode="w",
                              format=tarfile.PAX_FORMAT) as tar:
                for arcname, source in sorted(members, key=lambda item: item[0]):
                    if source is None:
                        info = tarfile.TarInfo(arcname)
                        info.type = tarfile.DIRTYPE
                        info.mode = 0o755
                    else:
                        info = tar.gettarinfo(str(source), arcname=arcname)
                    info.mtime = 0
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    if source is None:
                        tar.addfile(info)
                    else:
                        with source.open("rb") as stream:
                            tar.addfile(info, stream)


def build_cli(version, destination):
    destination.parent.mkdir(parents=True, exist_ok=True)
    ldflags = "-X " + MODULE + "/mcp.Version=" + version
    result = subprocess.run(
        ["go", "build", "-trimpath", "-ldflags", ldflags,
         "-o", str(destination), "./cmd/vilox-device"],
        cwd=ROOT, capture_output=True, text=True)
    if result.returncode:
        fail("go build failed: " + (result.stderr.strip() or "unknown error"))


def signature_message(version, sums):
    return ("vilox-device release " + version + "\n").encode("ascii") + sums


def sign(key, message, signature):
    with tempfile.TemporaryDirectory(prefix="vilox-device-sign-") as temporary:
        directory = Path(temporary)
        message_path = directory / "message"
        message_path.write_bytes(message)
        result = subprocess.run(
            ["openssl", "pkeyutl", "-sign", "-inkey", str(key), "-rawin",
             "-in", str(message_path), "-out", str(signature)],
            capture_output=True, text=True)
        if result.returncode:
            fail("release signing failed: " + result.stderr.strip())


def verify_signature(version, sums, signature):
    with tempfile.TemporaryDirectory(prefix="vilox-device-verify-") as temporary:
        directory = Path(temporary)
        key = directory / "public.der"
        message = directory / "message"
        key.write_bytes(SPKI_PREFIX + trust_anchor())
        message.write_bytes(signature_message(version, sums))
        result = subprocess.run(
            ["openssl", "pkeyutl", "-verify", "-pubin", "-keyform", "DER",
             "-inkey", str(key), "-rawin", "-in", str(message),
             "-sigfile", str(signature)],
            capture_output=True, text=True)
        if result.returncode:
            fail("release signature does not verify against the installer "
                 "trust anchor")


def archive_members(archive, top):
    """Every member must live under the single top-level directory."""
    with tarfile.open(archive, mode="r:gz") as bundle:
        entries = {entry.name: entry for entry in bundle}
    if top not in entries or not entries[top].isdir():
        fail(archive.name + " has no " + top + "/ top-level directory")
    for name, entry in entries.items():
        if name != top and not name.startswith(top + "/"):
            fail(archive.name + " holds an entry outside " + top + "/: " + name)
        if not (entry.isfile() or entry.isdir()):
            fail(archive.name + " holds a non-file member: " + name)
    return entries


def check_layout(entries, top, cli):
    for name in ("native", "templates", "web"):
        directory = entries.get(top + "/" + name)
        if directory is None or not directory.isdir():
            fail("archive is missing " + top + "/" + name + "/")
    manifest = entries.get(top + "/device-runtime.json")
    if manifest is None or not manifest.isfile():
        fail("archive is missing " + top + "/device-runtime.json")
    if cli:
        binary = entries.get(top + "/bin/vilox-device")
        if binary is None or not binary.isfile():
            fail("archive is missing " + top + "/bin/vilox-device")
        if not binary.mode & 0o111:
            fail("archive CLI is not executable")


def release_names(version, platform):
    return (f"vilox-device-{version}-{platform}.tar.gz",
            f"vilox-device-runtime-{version}-{platform}.tar.gz")


def build_release(args):
    version = read_version()
    runtime = args.runtime.resolve(strict=True)
    require_runtime(runtime)
    from runtime import read_manifest, check_complete
    check_complete(runtime)
    if not (runtime / "native/ios-physical/vilox-physical.xctestrun").is_file():
        fail("Physical iOS Runner required for a release")
    if json.loads((runtime/"device-runtime.json").read_text()) != read_manifest(ROOT):
        fail("Runtime and device source versions differ")
    license_file = ROOT / "LICENSE"
    notice_file = ROOT / "NOTICE"
    for source in (license_file, notice_file):
        if not source.is_file():
            fail("release payload is missing " + source.name)
    output = args.output.resolve()
    try:
        output.mkdir(parents=True, exist_ok=False)
    except FileExistsError as error:
        fail("release output already exists; choose a fresh directory")
    cli_name, runtime_name = release_names(version, args.platform)
    with tempfile.TemporaryDirectory(prefix="vilox-device-release-") as temporary:
        cli = Path(temporary) / "bin" / "vilox-device"
        build_cli(version, cli)
        def resources(top):
            items = [(top,None), (top+"/device-runtime.json", runtime/"device-runtime.json")]
            for directory in ("native", "templates", "web"):
                items.extend(tree_members(runtime/directory,top+"/"+directory))
            return items

        cli_members = resources("vilox-device")
        cli_members.append(("vilox-device/bin", None))
        cli_members.append(("vilox-device/bin/vilox-device", cli))
        cli_members.append(("vilox-device/LICENSE", license_file))
        cli_members.append(("vilox-device/NOTICE", notice_file))
        for notice in ("ios-events.LICENSE", "ios-events.md", "scrcpy/LICENSE", "scrcpy/NOTICE"):
            cli_members.append(("vilox-device/third_party/" + notice, ROOT / "third_party" / notice))
        write_archive(cli_members, output / cli_name)
        write_archive(resources("runtime"), output / runtime_name)
    cli_archive = output / cli_name
    runtime_archive = output / runtime_name
    sums = (digest(cli_archive) + "  " + cli_name + "\n"
            + digest(runtime_archive) + "  " + runtime_name + "\n")
    sums_bytes = sums.encode("ascii")
    (output / "SHA256SUMS").write_bytes(sums_bytes)
    signed = False
    if args.signing_key:
        require_openssl3()
        key = release_key(args.signing_key)
        signature_path = output / "SHA256SUMS.sig"
        sign(key, signature_message(version, sums_bytes), signature_path)
        verify_signature(version, sums_bytes, signature_path)
        signed = True
    print(json.dumps({
        "version": version,
        "tag": "v" + version,
        "archives": [cli_name, runtime_name],
        "output": str(output),
        "signed": signed,
    }))


def verify_release(args):
    version = read_version()
    assets = args.assets.resolve(strict=True)
    files = {file.name: file for file in assets.iterdir()}
    if any(file.is_symlink() or not file.is_file() for file in files.values()):
        fail("release assets must be ordinary files")
    cli_name, runtime_name = release_names(version, args.platform)
    required = {cli_name, runtime_name, "SHA256SUMS"}
    optional = {"SHA256SUMS.sig"}
    if set(files) - required - optional or not required <= set(files):
        fail("expected exactly the two archives, SHA256SUMS and an "
             "optional SHA256SUMS.sig")
    sums = files["SHA256SUMS"].read_bytes()
    expected_sums = {
        name.encode("ascii")
        for name in (cli_name, runtime_name)
    }
    digests = {}
    for line in sums.splitlines():
        fields = line.decode("ascii").split("  ", 1)
        if len(fields) != 2 or not re.fullmatch(r"[a-f0-9]{64}", fields[0]):
            fail("SHA256SUMS holds an invalid line: " + line.decode("ascii"))
        digests[fields[1].encode("ascii")] = fields[0]
    if set(digests) != expected_sums:
        fail("SHA256SUMS does not list exactly the two release archives")
    for name, sha256 in digests.items():
        archive = files[name.decode("ascii")]
        if digest(archive) != sha256:
            fail("archive SHA-256 verification failed: " + name.decode("ascii"))
    signature = files.get("SHA256SUMS.sig")
    if signature is not None:
        verify_signature(version, sums, signature)
    check_layout(archive_members(files[cli_name], "vilox-device"), "vilox-device", cli=True)
    check_layout(archive_members(files[runtime_name], "runtime"), "runtime", cli=False)
    print(json.dumps({
        "version": version,
        "archives": [cli_name, runtime_name],
        "signed": signature is not None,
        "sha256": digests[cli_name.encode("ascii")],
    }))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="action", required=True)
    item = sub.add_parser("build")
    item.add_argument("--runtime", type=Path, required=True)
    item.add_argument("--output", type=Path, required=True)
    item.add_argument("--signing-key", type=Path)
    item.add_argument("--platform", default=PLATFORM)
    item = sub.add_parser("verify")
    item.add_argument("--assets", type=Path, required=True)
    item.add_argument("--platform", default=PLATFORM)
    args = parser.parse_args()
    if args.action == "build":
        build_release(args)
    else:
        verify_release(args)


if __name__ == "__main__":
    main()
