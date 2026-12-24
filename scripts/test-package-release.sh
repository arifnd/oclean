#!/bin/sh
set -eu

script_dir="$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)"
package_script="$script_dir/package-release.sh"
root="$(mktemp -d)"
trap 'rm -rf "$root"' 0 1 2 3 15

fail() {
  printf 'test failed: %s\n' "$*" >&2
  exit 1
}

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

stage_name="oclean_v0.0.0-test_darwin_universal"
stage_dir="$root/work/$stage_name"
mkdir -p "$stage_dir"
cat > "$stage_dir/oclean" <<'EOF'
#!/bin/sh
printf 'oclean v0.0.0-test\n'
EOF
chmod 0755 "$stage_dir/oclean"
printf 'license\n' > "$stage_dir/LICENSE"
printf 'readme\n' > "$stage_dir/README.md"

archive_a="$root/a.tar.gz"
archive_b="$root/b.tar.gz"
"$package_script" "$stage_dir" "$archive_a"

# Change source mtimes to prove the archive normalizes timestamps.
touch -t 203001010000 "$stage_dir/oclean" "$stage_dir/LICENSE" "$stage_dir/README.md"
"$package_script" "$stage_dir" "$archive_b"

hash_a="$(sha256_file "$archive_a")"
hash_b="$(sha256_file "$archive_b")"
[ "$hash_a" = "$hash_b" ] || fail "archive bytes changed between packaging runs"

top_level="$(tar -tzf "$archive_a" | cut -d/ -f1 | LC_ALL=C sort -u)"
[ "$top_level" = "$stage_name" ] || fail "unexpected top-level archive entries: $top_level"

expected="$(printf '%s\n' "$stage_name/" "$stage_name/LICENSE" "$stage_name/README.md" "$stage_name/oclean" | LC_ALL=C sort)"
actual="$(tar -tzf "$archive_a" | LC_ALL=C sort)"
[ "$actual" = "$expected" ] || fail "unexpected archive entries: $actual"

tar_version="$(tar --version 2>/dev/null || true)"
case "$tar_version" in
  *"GNU tar"*)
    listing="$(tar --numeric-owner -tvzf "$archive_a")"
    printf '%s\n' "$listing" | awk '$2 != "0/0" { bad = 1 } END { exit bad ? 1 : 0 }' || fail "archive entries are not owned by uid/gid 0"
    ;;
  *)
    listing="$(tar -tvzf "$archive_a")"
    printf '%s\n' "$listing" | awk '$2 != "0" || $3 != "0" { bad = 1 } END { exit bad ? 1 : 0 }' || fail "archive entries are not owned by uid/gid 0"
    ;;
esac

extract="$root/extract"
mkdir -p "$extract"
tar -xzf "$archive_a" -C "$extract"
binary="$extract/$stage_name/oclean"
[ -f "$binary" ] || fail "extracted oclean binary missing"
[ -x "$binary" ] || fail "extracted oclean binary is not executable"
[ -f "$extract/$stage_name/LICENSE" ] || fail "extracted LICENSE missing"
[ -f "$extract/$stage_name/README.md" ] || fail "extracted README.md missing"

case "$(uname -s)" in
  Darwin|*BSD)
    mode="$(stat -f '%Lp' "$binary")"
    [ "$mode" = "755" ] || fail "extracted binary mode is $mode, want 755"
    for file in "$binary" "$extract/$stage_name/LICENSE" "$extract/$stage_name/README.md"; do
      mtime="$(TZ=UTC stat -f '%Sm' -t '%Y-%m-%d' "$file")"
      [ "$mtime" = "2020-01-01" ] || fail "unexpected timestamp for $file: $mtime"
    done
    ;;
  *)
    mode="$(stat -c '%a' "$binary")"
    [ "$mode" = "755" ] || fail "extracted binary mode is $mode, want 755"
    for file in "$binary" "$extract/$stage_name/LICENSE" "$extract/$stage_name/README.md"; do
      mtime="$(TZ=UTC stat -c '%y' "$file" | cut -d' ' -f1)"
      [ "$mtime" = "2020-01-01" ] || fail "unexpected timestamp for $file: $mtime"
    done
    ;;
esac

if "$package_script" >/dev/null 2>&1; then
  fail "package script accepted missing arguments"
fi

# Mutation tests: prove that timestamp or mode regressions fail with a clear
# message. The copied test script skips this section to avoid recursion.
if [ "${OCLEAN_SKIP_MUTATION_TESTS:-0}" != "1" ]; then
  mutant_dir="$root/mutant-mode"
  mkdir -p "$mutant_dir"
  cp "$package_script" "$mutant_dir/package-release.sh"
  cp "$script_dir/test-package-release.sh" "$mutant_dir/test-package-release.sh"
  # shellcheck disable=SC2016
  sed 's|^stage_dir="\$1"|stage_dir="$1"; chmod 0644 "$stage_dir/oclean"|' \
    "$package_script" > "$mutant_dir/package-release.sh"
  if output="$(OCLEAN_SKIP_MUTATION_TESTS=1 sh "$mutant_dir/test-package-release.sh" 2>&1)"; then
    fail "mode mutation unexpectedly passed"
  fi
  printf '%s\n' "$output" | grep -q 'extracted oclean binary is not executable' ||
    fail "mode mutation failed without clear message: $output"

  mutant_dir="$root/mutant-timestamp"
  mkdir -p "$mutant_dir"
  cp "$package_script" "$mutant_dir/package-release.sh"
  cp "$script_dir/test-package-release.sh" "$mutant_dir/test-package-release.sh"
  sed -e 's|touch -t 202001010000|touch -t 203001010000|' \
    -e "s|--mtime='UTC 2020-01-01'|--mtime='UTC 2030-01-01'|" \
    "$package_script" > "$mutant_dir/package-release.sh"
  if output="$(OCLEAN_SKIP_MUTATION_TESTS=1 sh "$mutant_dir/test-package-release.sh" 2>&1)"; then
    fail "timestamp mutation unexpectedly passed"
  fi
  printf '%s\n' "$output" | grep -q 'unexpected timestamp' ||
    fail "timestamp mutation failed without clear message: $output"
fi

printf 'package release tests passed on %s/%s (including mutation checks)\n' "$(uname -s)" "$(uname -m)"
