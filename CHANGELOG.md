# Changelog

All notable changes to `oclean` are documented in this file. The format is
based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [0.1.0] - 2026-12-21

Initial release.

### Added

- `oclean analyze`: read-only database health report.
- `oclean vacuum`: reclaim preview with a 50% threshold gate
  (`--min-shrink-percent`), staged `VACUUM INTO` rebuild, verification, and
  safe swap with renamed-original backup (`--no-backup` supported).
- Flags `--force`/`-f`, `--skip-fuser`, `--no-color`, `--path`; version output
  via `--version` / `version`; built-in help.
- Typed errors, centralized exit codes, standard-library terminal detection,
  and Makefile build/release/version stamping.
- Tag-triggered GitHub Release workflow publishing prebuilt Linux, macOS, and
  Windows binaries on amd64 and arm64 with SHA-256 checksums and changelog
  release notes.

### Security

- OpenCode process guard, database-handle check, pre-swap recheck, and
  single-instance vacuum lock.
- Trusted-path resolution for `pgrep` and `fuser` that ignores `PATH`.
- Symlink, backup-path, and free-space checks; staged database parity
  verification; fail-closed swap recovery marker.
