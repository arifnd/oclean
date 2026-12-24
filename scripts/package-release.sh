#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <stage-dir> <archive.tar.gz>" >&2
  exit 2
fi

stage_dir="$1"
archive="$2"
parent="$(dirname "$stage_dir")"
name="$(basename "$stage_dir")"
list_file="$(mktemp)"
trap 'rm -f "$list_file"' EXIT

TZ=UTC find "$stage_dir" -exec touch -t 202001010000 {} +

tar_version="$(tar --version 2>/dev/null || true)"
case "$tar_version" in
  *"GNU tar"*)
    tar --sort=name --mtime='UTC 2020-01-01' --owner=0 --group=0 --numeric-owner -C "$parent" -cf - "$name" | gzip -n > "$archive"
    ;;
  *)
    (
      cd "$parent"
      TZ=UTC COPYFILE_DISABLE=1 find "$name" -print | LC_ALL=C sort > "$list_file"
      tar --format ustar --uid 0 --gid 0 --uname '' --gname '' --no-recursion -cf - -T "$list_file"
    ) | gzip -n > "$archive"
    ;;
esac
