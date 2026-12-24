#!/bin/sh
set -eu

DEFAULT_RELEASES_URL="https://github.com/arifnd/oclean/releases"
install_dir="${OCLEAN_INSTALL_DIR:-}"
version="${OCLEAN_VERSION:-}"
releases_url="${OCLEAN_RELEASES_URL:-$DEFAULT_RELEASES_URL}"
releases_url="${releases_url%/}"

usage() {
  cat <<'EOF'
Install oclean from GitHub Releases.

Usage: install.sh [--version <tag>] [--dir <directory>]

Options:
  --version <tag>    Install a specific release tag (for example v0.1.0).
  --dir <directory>  Install directory (default: $HOME/.local/bin).
  -h, --help         Show this help.

Environment:
  OCLEAN_VERSION         Default pinned release tag.
  OCLEAN_INSTALL_DIR     Default install directory.
  OCLEAN_RELEASES_URL    Override the GitHub Releases base URL.
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

warn() {
  printf 'warning: %s\n' "$*" >&2
}

cleanup() {
  if [ -n "${tmpdir:-}" ]; then
    rm -rf "$tmpdir"
    tmpdir=""
  fi
  if [ -n "${staged_file:-}" ]; then
    rm -f "$staged_file"
    staged_file=""
  fi
}
trap cleanup 0
trap 'cleanup; exit 1' HUP INT TERM

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || die "--version requires a release tag"
      version="$2"
      shift 2
      ;;
    --version=*)
      version="${1#--version=}"
      [ -n "$version" ] || die "--version requires a release tag"
      shift
      ;;
    --dir)
      [ "$#" -ge 2 ] || die "--dir requires a directory"
      install_dir="$2"
      shift 2
      ;;
    --dir=*)
      install_dir="${1#--dir=}"
      [ -n "$install_dir" ] || die "--dir requires a directory"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown option: $1 (use --help)"
      ;;
  esac
done

command -v curl >/dev/null 2>&1 || die "curl is required"
command -v tar >/dev/null 2>&1 || die "tar is required"

if command -v shasum >/dev/null 2>&1; then
  sha256_command="shasum"
elif command -v sha256sum >/dev/null 2>&1; then
  sha256_command="sha256sum"
else
  die "shasum or sha256sum is required to verify the download"
fi

sha256_file() {
  if [ "$sha256_command" = "shasum" ]; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

if [ -z "$version" ]; then
  latest_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "${releases_url}/latest")" || die "could not resolve the latest release"
  case "$latest_url" in
    */tag/v*) version="${latest_url##*/}" ;;
    *) die "could not determine the latest release tag from '$latest_url'" ;;
  esac
fi

case "$version" in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) die "invalid version '$version'; expected a release tag like v0.1.0" ;;
esac
case "$version" in
  *[!0-9A-Za-z.+-]*) die "invalid version '$version'" ;;
esac

os_name="$(uname -s)"
machine="$(uname -m)"
case "$os_name" in
  Darwin)
    case "$machine" in
      arm64|x86_64) archive_platform="darwin_universal" ;;
      *) die "unsupported macOS architecture: $machine" ;;
    esac
    ;;
  Linux)
    case "$machine" in
      x86_64|amd64) linux_arch="amd64" ;;
      arm64|aarch64) linux_arch="arm64" ;;
      *) die "unsupported Linux architecture: $machine" ;;
    esac
    archive_platform="linux_${linux_arch}"
    ;;
  *)
    die "unsupported operating system: $os_name (supported: macOS, Linux)"
    ;;
esac

archive="oclean_${version}_${archive_platform}.tar.gz"
stage="${archive%.tar.gz}"
download_base="${releases_url}/download/${version}"
tmpdir="$(mktemp -d)" || die "could not create a temporary directory"
archive_path="$tmpdir/$archive"
checksums_path="$tmpdir/checksums.txt"

curl -fsSL --retry 3 --retry-delay 2 -o "$checksums_path" "${download_base}/checksums.txt" || die "failed to download checksums.txt for ${version}"
curl -fsSL --retry 3 --retry-delay 2 -o "$archive_path" "${download_base}/${archive}" || die "failed to download ${archive}"

expected="$(awk -v asset="$archive" '
  {
    name = $2
    sub(/^\*/, "", name)
    if (name == asset) {
      print $1
      exit
    }
  }
' "$checksums_path")"
[ -n "$expected" ] || die "checksum for ${archive} not found in checksums.txt"
expected="$(printf '%s' "$expected" | tr 'A-F' 'a-f')"
case "$expected" in
  *[!0-9a-f]*) die "invalid checksum entry for ${archive}" ;;
esac
[ "${#expected}" -eq 64 ] || die "invalid checksum length for ${archive}"

actual="$(sha256_file "$archive_path")"
if [ "$actual" != "$expected" ]; then
  die "checksum mismatch for ${archive}: expected ${expected}, got ${actual}"
fi

tar -xzf "$archive_path" -C "$tmpdir" || die "failed to extract ${archive}"
extracted="$tmpdir/$stage/oclean"
[ -f "$extracted" ] || die "archive ${archive} does not contain ${stage}/oclean"

if [ -z "$install_dir" ]; then
  [ -n "${HOME:-}" ] || die "HOME is not set; pass --dir or set OCLEAN_INSTALL_DIR"
  install_dir="$HOME/.local/bin"
fi
mkdir -p "$install_dir" || die "could not create install directory: $install_dir"
[ -d "$install_dir" ] || die "install path is not a directory: $install_dir"
[ -w "$install_dir" ] || die "install directory is not writable: $install_dir (pass --dir or set OCLEAN_INSTALL_DIR)"

staged_file="$install_dir/.oclean.tmp.$$"
(umask 022 && cp "$extracted" "$staged_file") || die "could not copy oclean into $install_dir"
chmod 0755 "$staged_file" || die "could not make oclean executable"
if [ "$os_name" = "Darwin" ] && command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "$staged_file" 2>/dev/null || true
fi

target="$install_dir/oclean"
mv -f "$staged_file" "$target" || die "could not install oclean to $target"
staged_file=""

if [ "$os_name" = "Darwin" ] && command -v codesign >/dev/null 2>&1; then
  if ! codesign --verify --strict "$target" >/dev/null 2>&1; then
    warn "installed binary does not have a valid code signature"
  fi
fi

printf 'Installed oclean %s to %s\n' "$version" "$target"
case ":${PATH:-}:" in
  *":${install_dir}:"*)
    printf 'Run: oclean --version\n'
    ;;
  *)
    printf '\n%s is not on your PATH. Add it with:\n' "$install_dir"
    printf "  export PATH=\"%s:\$PATH\"\n" "$install_dir"
    printf 'Then run: oclean --version\n'
    ;;
esac
