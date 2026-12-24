#!/bin/sh
set -eu

script_dir="$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)"
installer="$script_dir/install.sh"
root="$(mktemp -d)"
trap 'rm -rf "$root"' 0 1 2 3 15

fail() {
  printf 'test failed: %s\n' "$*" >&2
  exit 1
}

version="v0.0.0-test"
os_name="$(uname -s)"
machine="$(uname -m)"
case "$os_name" in
  Darwin)
    case "$machine" in
      arm64|x86_64) platform="darwin_universal" ;;
      *) fail "unsupported test host macOS architecture: $machine" ;;
    esac
    ;;
  Linux)
    case "$machine" in
      x86_64|amd64) platform="linux_amd64" ;;
      arm64|aarch64) platform="linux_arm64" ;;
      *) fail "unsupported test host Linux architecture: $machine" ;;
    esac
    ;;
  *)
    fail "unsupported test host operating system: $os_name"
    ;;
esac

stage="oclean_${version}_${platform}"
archive="${stage}.tar.gz"
release_base="$root/releases"
release_dir="$release_base/download/$version"
fixture="$root/fixture"
mkdir -p "$release_dir" "$fixture/$stage"

cat > "$fixture/$stage/oclean" <<EOF
#!/bin/sh
if [ "\${1:-}" = "--version" ]; then
  printf 'oclean ${version}\n'
  exit 0
fi
printf 'unexpected arguments\n' >&2
exit 2
EOF
chmod 0755 "$fixture/$stage/oclean"
printf 'license\n' > "$fixture/$stage/LICENSE"
printf 'readme\n' > "$fixture/$stage/README.md"
(cd "$fixture" && tar -czf "$archive" "$stage")
cp "$fixture/$archive" "$release_dir/$archive"

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

hash="$(sha256_file "$release_dir/$archive")"
printf '%s  %s\n' "$hash" "$archive" > "$release_dir/checksums.txt"

run_installer() {
  OCLEAN_RELEASES_URL="file://$release_base" sh "$installer" "$@"
}

# Help works without downloading anything.
sh "$installer" --help | grep -q 'Usage: install.sh'

# Pinned install into a missing directory, with PATH guidance.
install_a="$root/install-a"
output="$(run_installer --version "$version" --dir "$install_a" 2>&1)"
printf '%s\n' "$output" | grep -q "Installed oclean $version to $install_a/oclean"
printf '%s\n' "$output" | grep -q "not on your PATH"
[ -x "$install_a/oclean" ] || fail "installed binary is not executable"
actual="$("$install_a/oclean" --version)"
[ "$actual" = "oclean $version" ] || fail "unexpected version: $actual"

# No PATH guidance when the install directory is already on PATH.
output="$(PATH="$install_a:$PATH" run_installer --version "$version" --dir "$install_a" 2>&1)"
if printf '%s\n' "$output" | grep -q "not on your PATH"; then
  fail "printed PATH guidance for a directory already on PATH"
fi

# Latest-release resolution through the /releases/latest redirect.
fakebin="$root/fakebin"
mkdir -p "$fakebin"
real_curl="$(command -v curl)"
cat > "$fakebin/curl" <<EOF
#!/bin/sh
case " \$* " in
  *" -w %{url_effective} "*)
    printf 'file://%s/tag/%s\n' "$release_base" "$version"
    exit 0
    ;;
esac
exec "$real_curl" "\$@"
EOF
chmod 0755 "$fakebin/curl"
install_latest="$root/install-latest"
output="$(PATH="$fakebin:$PATH" run_installer --dir "$install_latest" 2>&1)"
printf '%s\n' "$output" | grep -q "Installed oclean $version to $install_latest/oclean"
actual="$("$install_latest/oclean" --version)"
[ "$actual" = "oclean $version" ] || fail "latest install version mismatch: $actual"

# Checksum mismatch aborts and leaves an existing installation intact.
install_bad="$root/install-bad"
mkdir -p "$install_bad"
printf 'keep-me\n' > "$install_bad/oclean"
chmod 0755 "$install_bad/oclean"
zeros="0000000000000000000000000000000000000000000000000000000000000000"
printf '%s  %s\n' "$zeros" "$archive" > "$release_dir/checksums.txt"
if output="$(run_installer --version "$version" --dir "$install_bad" 2>&1)"; then
  fail "installer succeeded with a bad checksum"
fi
printf '%s\n' "$output" | grep -q "checksum mismatch"
[ "$(cat "$install_bad/oclean")" = "keep-me" ] || fail "failed install modified the existing binary"

# Missing checksum entry aborts before extraction or installation.
install_missing="$root/install-missing"
printf '%s  other.tar.gz\n' "$zeros" > "$release_dir/checksums.txt"
if output="$(run_installer --version "$version" --dir "$install_missing" 2>&1)"; then
  fail "installer succeeded without a matching checksum entry"
fi
printf '%s\n' "$output" | grep -q "not found in checksums.txt"
[ ! -e "$install_missing/oclean" ] || fail "failed install created a binary"

# Unknown options and invalid versions fail with actionable errors.
if sh "$installer" --bogus >"$root/out" 2>&1; then
  fail "installer accepted an unknown option"
fi
grep -q "unknown option" "$root/out"
if run_installer --version "not-a-version" --dir "$install_missing" >"$root/out" 2>&1; then
  fail "installer accepted an invalid version"
fi
grep -q "invalid version" "$root/out"

# Restore a valid checksum file and verify extraction rejects a malformed archive.
printf '%s  %s\n' "$hash" "$archive" > "$release_dir/checksums.txt"
printf 'not a tarball\n' > "$release_dir/$archive"
new_hash="$(sha256_file "$release_dir/$archive")"
printf '%s  %s\n' "$new_hash" "$archive" > "$release_dir/checksums.txt"
install_corrupt="$root/install-corrupt"
if run_installer --version "$version" --dir "$install_corrupt" >"$root/out" 2>&1; then
  fail "installer succeeded on a malformed archive"
fi
grep -q "failed to extract" "$root/out"
[ ! -e "$install_corrupt/oclean" ] || fail "malformed archive created a binary"

printf 'installer tests passed on %s/%s\n' "$os_name" "$machine"
