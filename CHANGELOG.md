# Changelog

All notable changes to `oclean` are documented in this file. The format is
based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

- One-command, checksum-verified `scripts/install.sh` installer for macOS and Linux with architecture detection, no-sudo default install, PATH guidance, and macOS quarantine cleanup.
- Universal macOS release archive (`oclean_<version>_darwin_universal.tar.gz`) built and smoke-tested on native Intel and Apple Silicon runners, with minimum macOS 13.0, lipo, ad-hoc signature, archive mode, and timestamp checks.
- Native Windows vacuum safety guards using Toolhelp process snapshots and Restart Manager open-handle detection.
- CI jobs for Windows tests, on-demand Intel/Apple Silicon macOS tests, installer/shell checks, and security scans ignoring local agent skills.
- GitHub build provenance attestations for every release archive, with `gh attestation verify` documentation and offline checksums retained.
- `oclean analyze --json` machine-readable report with schema version 1, table/payload/session statistics, and warnings kept on stderr.

### Changed

- Release artifacts now publish five archives: Linux amd64/arm64, Windows amd64/arm64, and one universal macOS archive instead of separate macOS per-architecture archives.
- README macOS installation, Gatekeeper troubleshooting, architecture, and release verification documentation synchronized with the current workflow and staged vacuum design.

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
