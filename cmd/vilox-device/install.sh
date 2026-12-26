#!/bin/sh
# Install or update a signed vilox-device release on Apple silicon.
#
#   curl -fsSL https://raw.githubusercontent.com/vilox-io/vilox-device/main/cmd/vilox-device/install.sh | sh
#
# First install and `vilox-device update` run this same file; the CLI carries
# it embedded and writes it to a temporary file before invoking it. Releases
# sign "vilox-device release <version>" plus the SHA256SUMS text with the
# Vilox release key; the private half exists only in the release pipeline.
set -eu

REPO="vilox-io/vilox-device"
DEVICE_HOME="${VILOX_DEVICE_HOME:-$HOME/.vilox-device}"
# The public half (base64) of the Vilox release signing key, the same key
# vilox's scripts/install.sh and engine/internal/selfupdate/signed.go carry.
RELEASE_PUBLIC_KEY='+2bGwBmJeSPWDor2SuIfO+Rc4fcGHVG+ShNNXBWc6Rc='

log() { printf '%s\n' "==> $*" >&2; }
die() { printf '%s\n' "vilox-device: $*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "Missing required command: $1"; }
fetch() { curl -fsSL --proto '=https' --proto-redir '=https' "$@"; }

# Ed25519 verification needs OpenSSL 3: the system openssl on macOS is
# LibreSSL, whose pkeyutl has no -rawin. Prefer OpenSSL on PATH, then the
# Homebrew openssl@3 installation that brew intentionally keeps off PATH.
select_openssl() {
  on_path="$(command -v openssl 2>/dev/null || true)"
  for candidate in "$on_path" /opt/homebrew/opt/openssl@3/bin/openssl /usr/local/opt/openssl@3/bin/openssl; do
    [ -n "$candidate" ] && [ -x "$candidate" ] || continue
    if "$candidate" pkeyutl -help 2>&1 | grep -q -- '-rawin'; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

os="$(uname -s)"
arch="$(uname -m)"
case "$os/$arch" in
  Darwin/arm64) platform=darwin-arm64 ;;
  *) die "No vilox-device release for $os/$arch" ;;
esac

need python3
need curl
need tar
need shasum
need find
OPENSSL="$(select_openssl)" ||
  die "Ed25519 verification requires OpenSSL 3: install it with 'brew install openssl@3' or put OpenSSL 3 on PATH"

case "$DEVICE_HOME" in /*) ;; *) DEVICE_HOME="$PWD/$DEVICE_HOME" ;; esac

versions_dir="$DEVICE_HOME/versions"
bin_dir="$DEVICE_HOME/bin"
entry="$bin_dir/vilox-device"
mkdir -p "$versions_dir" "$bin_dir"
stage="$(mktemp -d "$DEVICE_HOME/.install.XXXXXXXX")"
pending=""
cleanup() {
  if [ -n "$pending" ] && [ -L "$pending" ]; then
    unlink "$pending"
  fi
  find "$stage" -depth -delete
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

if [ -n "${VILOX_DEVICE_VERSION:-}" ]; then
  version="$VILOX_DEVICE_VERSION"
else
  log "Finding the latest release"
  release_url="$(fetch -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest")" ||
    die "Could not resolve the latest vilox-device release"
  case "$release_url" in
    "https://github.com/$REPO/releases/tag/v"*)
      version="${release_url#"https://github.com/$REPO/releases/tag/v"}" ;;
    *) die "Unexpected release URL: $release_url" ;;
  esac
fi

printf '%s\n' "$version" | LC_ALL=C grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$' ||
  die "Invalid release version: $version"

archive="vilox-device-$version-$platform.tar.gz"
base="https://github.com/$REPO/releases/download/v$version"

log "Verifying the release signature for vilox-device $version"
fetch "$base/SHA256SUMS" -o "$stage/SHA256SUMS"
fetch "$base/SHA256SUMS.sig" -o "$stage/SHA256SUMS.sig"

# The fixed base64 prefix encodes the Ed25519 SubjectPublicKeyInfo header.
printf '%s\n' '-----BEGIN PUBLIC KEY-----' \
  "MCowBQYDK2VwAyEA$RELEASE_PUBLIC_KEY" '-----END PUBLIC KEY-----' > "$stage/release.pem"
{ printf 'vilox-device release %s\n' "$version"; cat "$stage/SHA256SUMS"; } > "$stage/message"
"$OPENSSL" pkeyutl -verify -pubin -inkey "$stage/release.pem" -rawin -in "$stage/message" \
  -sigfile "$stage/SHA256SUMS.sig" >/dev/null ||
  die "Release signature verification failed"

expected="$(awk -v name="$archive" 'NF == 2 && $2 == name { print tolower($1) }' "$stage/SHA256SUMS")"
[ -n "$expected" ] || die "The signed SHA256SUMS does not list $archive"
log "Downloading $archive"
fetch "$base/$archive" -o "$stage/$archive"
actual="$(shasum -a 256 "$stage/$archive")"
[ "${actual%% *}" = "$expected" ] || die "Archive SHA-256 verification failed"

# The archive carries exactly one top-level directory, vilox-device/, holding
# bin/vilox-device, native/, and templates/.
listing="$stage/listing"
tar -tzf "$stage/$archive" >"$listing" || die "Cannot read $archive"
LC_ALL=C grep -Eq '^(\./)?vilox-device/' "$listing" ||
  die "The release archive has no vilox-device payload"
if LC_ALL=C grep -Ev '^(\./)?vilox-device(/|$)' "$listing" | grep -q .; then
  die "The release archive holds entries outside vilox-device/"
fi
if LC_ALL=C grep -E '(^|/)\.\.(/|$)|^/' "$listing" | grep -q .; then
  die "The release archive holds absolute or parent-traversing paths"
fi

payload="$stage/payload"
mkdir "$payload"
tar -xzf "$stage/$archive" -C "$payload"
payload="$payload/vilox-device"
[ -d "$payload" ] || die "The release archive is missing vilox-device/"
for path in "$payload/bin" "$payload/native" "$payload/templates"; do
  [ -d "$path" ] || die "The release archive is missing ${path#"$payload/"}"
done
cli="$payload/bin/vilox-device"
[ -f "$cli" ] && [ -x "$cli" ] || die "The release archive is missing bin/vilox-device"
if [ -n "$(find "$payload" -type l -print -quit)" ]; then
  die "Unexpected symlink in release payload"
fi
[ -f "$payload/device-runtime.json" ] || die "Missing device-runtime.json"

target="$versions_dir/$version"
if [ -e "$target" ] || [ -L "$target" ]; then
  [ -d "$target" ] && [ ! -L "$target" ] &&
    [ -f "$target/bin/vilox-device" ] && [ -x "$target/bin/vilox-device" ] &&
    [ -d "$target/native" ] && [ -d "$target/templates" ] ||
    die "$target exists but is incomplete. Remove it and rerun this installer."
  diff -qr "$payload" "$target" >/dev/null || die "Installed payload differs from signed release $version"
  log "vilox-device $version is already installed"
else
  # rename(2) will never nest this tree in an existing directory.
  python3 - "$payload" "$target" <<'PYTHON'
import os, sys
os.rename(sys.argv[1], sys.argv[2])
PYTHON
fi

# Switch ~/.vilox-device/bin/vilox-device atomically so a running CLI keeps
# its already-open binary while new invocations start the installed version.
if [ -e "$entry" ] && [ ! -L "$entry" ]; then
  die "$entry is a regular file. Check its origin and move it aside, or choose an empty VILOX_DEVICE_HOME."
fi
pending="$(mktemp "$bin_dir/.vilox-device.XXXXXXXX")"
unlink "$pending"
ln -s "../versions/$version/bin/vilox-device" "$pending" || die "Cannot stage $entry"
mv -f "$pending" "$entry" || die "Cannot switch $entry"
pending=
[ -L "$entry" ] && [ "$(readlink "$entry")" = "../versions/$version/bin/vilox-device" ] ||
  die "CLI destination changed during installation"
[ -x "$entry" ] || die "vilox-device $version was installed, but $entry does not resolve to an executable"

printf '\n' >&2
log "vilox-device $version installed at $entry"
