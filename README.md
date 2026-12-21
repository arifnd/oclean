# oclean

A small single-binary Go CLI to inspect and safely shrink my OpenCode SQLite database.

Inspired by [chncaesar/opencode-db-clean](https://github.com/chncaesar/opencode-db-clean) (`ocdbc`), rewritten in Go with no Python environment, no pip, and no virtualenv.

OpenCode stores its data in `~/.local/share/opencode/opencode.db`. SQLite can keep freed pages inside the file, making it look huge even when much of it is empty.

## Story

My OpenCode database reached **6 GB**.

I looked around for something that could clean it safely and found `ocdbc`. It was exactly the kind of tool I needed, but setting up Python packages just for one cleanup task felt like more than I wanted to manage. I preferred to keep my environment clean and use a single self-contained tool.

So I rewrote the idea in Go as `oclean`:

- one binary I can build and run right away
- no Python, no pip, no virtualenv
- easy to delete when I'm done

Credit for the original idea, safety flow, and report concept goes to the upstream `opencode-db-clean` project. This repo is my own Go implementation.

## Commands

| Command | What it does | Safe? |
| --- | --- | --- |
| `oclean analyze` | Shows file size, live data, freelist, table stats, session ages, and largest messages. | Yes: read-only. |
| `oclean vacuum` | Previews estimated reclaim; skips below 50% by default; otherwise stages a compacted DB with `VACUUM INTO`, verifies it, and swaps it in safely. | Changes DB after preview, confirmation, verification, and backup by default. |

Built-in help: `oclean --help`, `oclean analyze --help`, `oclean vacuum --help`. Check the build version with `oclean --version` or `oclean version`. Release history is in [CHANGELOG.md](CHANGELOG.md).

## Download

Prebuilt binaries for Linux, macOS, and Windows (amd64 and arm64) are attached to each tagged release on the repository's GitHub Releases page. Each release publishes:

- `oclean_<version>_<os>_<arch>.tar.gz` for Linux/macOS, or `.zip` for Windows, containing the binary, `LICENSE`, and `README.md`
- `checksums.txt` with SHA-256 hashes for every archive

Verify the archive before running it:

```bash
sha256sum -c checksums.txt           # Linux
shasum -a 256 -c checksums.txt       # macOS
```

On Windows, compare `Get-FileHash <archive> -Algorithm SHA256` with the matching line in `checksums.txt`. Then extract the archive and run `oclean --version` to confirm it matches the release tag.

## Build and run

Requires Go 1.27+ (`go.mod`). SQLite is pure Go (`modernc.org/sqlite`); no C compiler/CGO.

```bash
go build -o oclean ./cmd/oclean
./oclean analyze
./oclean vacuum
```

`oclean --version` prints `oclean dev` for local builds. Release builds stamp the version from the Makefile, for example `make build VERSION=v0.1.0` (or `make release VERSION=v0.1.0` for stripped binaries) prints `oclean v0.1.0`.

`vacuum` runtime tools: `pgrep` and `fuser`. They are resolved only from trusted system directories (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`); `PATH` is ignored. Missing/untrusted tools fail closed (`--skip-fuser` waives only missing `fuser`, never the running-OpenCode guard).

Close OpenCode before `vacuum`. Closing the desktop window may leave the background service holding the DB; stop it with `opencode service stop` and verify with `pgrep -fl opencode` and `lsof ~/.local/share/opencode/opencode.db`.

## What `vacuum` does

1. **Recovery check**: refuses to proceed if an incomplete-swap marker `<db>.oclean-recovery` exists, printing recovery steps.
2. **Path and process guards**: rejects a symlinked `--path`; aborts if OpenCode is running, the DB is open, or the single-instance lock (`<db>.oclean.lock`) is held. `--force`/`--skip-fuser` cannot bypass these.
3. **Preview + 50% gate**: computes page-based reclaim bytes/percentage once and shows current size, live data, freelist, estimated new size, and estimated reclaim. Below `--min-shrink-percent` (default `50`) it skips with exit `0` and leaves the DB/artifacts untouched. `--force` does not bypass this gate.
4. **Confirm + preflight**: asks `Proceed with VACUUM? [y/N]`, checkpoints WAL, checks integrity, rechecks processes/handles, and requires free space of estimated new size + `max(64 MiB, 5%)`.
5. **Stage**: creates a private `0700` staging directory and runs `VACUUM INTO ?` into a random SQLite-created file. Main DB stays untouched.
6. **Verify**: checks `PRAGMA integrity_check = ok`, WAL mode, `auto_vacuum = INCREMENTAL`, size, and full logical parity of all user schema objects, table row counts, `user_version`, and `application_id` (ignoring SQLite-internal `sqlite_*` bookkeeping objects). Mode is capped at `0600`.
7. **Swap**: fsyncs staged DB/directory, removes stale main `-wal`/`-shm` after checkpoint, writes an fsynced `<db>.oclean-recovery` marker, then uses atomic exchange where available or a marker-protected two-step rename with rollback. The old main DB becomes `<db>.backup.<timestamp>` (`.1`, `.2`, … on collisions) without copying, unless `--no-backup` is used.
8. **Finalize**: verifies the swapped DB, removes the marker, cleans staging, and reports before/after/reclaimed/elapsed/backup path.

`--force` skips only confirmation; it never bypasses the threshold or safety guards. `--no-backup` deletes the previous DB after final verification and is irreversible. An interrupted swap is detected next run via `<db>.oclean-recovery`.

Example preview (numbers illustrative):

```text
Vacuum preview
  Current size        : 6.0 GB
  Live data           : 2.0 GB
  Freelist            : 4.0 GB (67% reclaimable)
  Estimated new DB    : ~2.0 GB
  Estimated reclaim   : ~4.0 GB (67%)

Reclaim ~4.0 GB (67%) by rebuilding into a ~2.0 GB database.
Proceed with VACUUM? [y/N]
```

Below threshold:

```text
Estimated reclaim (3%) is below the 50% threshold.
Skipping vacuum; database left untouched.
Use --min-shrink-percent=<value> to override.
```

## Options

| Flag | Applies to | Meaning |
| --- | --- | --- |
| `--path <file>` | `analyze`, `vacuum` | Custom DB path instead of the default. |
| `--min-shrink-percent <0-100>` | `vacuum` | Minimum estimated reclaim percentage; default `50`; `0` allows any reclaim; rejects invalid values including `NaN`/`Inf`. |
| `--force`, `-f` | `vacuum` | Skip confirmation prompt only. Does not bypass threshold or safety checks. |
| `--no-backup` | `vacuum` | Remove the old DB after final verification instead of keeping the renamed backup. **Irreversible.** |
| `--skip-fuser` | `vacuum` | Continue if trusted `fuser` is missing. Never bypasses running-OpenCode or detected open-handle checks. |
| `--no-color` | all | Disable ANSI colors (also auto-disabled for non-terminals). |
| `--version`, `version` | root | Print the build version and exit without touching any database. |
| `-h`, `--help` | all | Show help. |

Examples:

```bash
oclean analyze
oclean analyze --path /tmp/my.db
oclean vacuum
oclean vacuum --force
oclean vacuum --min-shrink-percent=25
oclean vacuum --min-shrink-percent=0 --force
oclean vacuum --skip-fuser --force
oclean vacuum --no-backup --force   # irreversible
```

## How `oclean` differs from `ocdbc`

`ocdbc` is the Python tool that inspired this project. `oclean` keeps the same goal: check and shrink OpenCode's database safely, but works differently:

- **One ready-to-run program**: no Python or package setup.
- **Smarter by default**: shows how much space can be reclaimed and skips when it is below 50%; `--min-shrink-percent` overrides that.
- **Safer cleaning**: builds and checks a smaller copy beside the original, then swaps it in. The old database becomes the backup, with no full-size copy needed.
- **Protects your data**: stops if OpenCode is still open or something looks unsafe, and detects an interrupted cleanup on the next run.

## Safety and recovery

- **Close OpenCode before `vacuum`** (including `opencode service stop` if the desktop app is closed but the background service remains).
- Reclaim below the threshold skips without modifying the DB or leaving backup/staging/lock artifacts.
- Backups are the renamed original DB: `<db>.backup.<timestamp>` (or suffixed `.1`, `.2`, …), permissions capped at `0600`.
- **Restore only with OpenCode fully closed**: `cp /path/to/opencode.db.backup.TIMESTAMP /path/to/opencode.db`, then verify before starting OpenCode.
- Keep the backup until OpenCode starts cleanly. With `--no-backup`, the old DB is deleted after verification and cannot be restored through `oclean`.
- If a crash interrupts a swap, the next run fails closed on `<db>.oclean-recovery`. With OpenCode fully closed, restore the recorded backup if needed, verify, then remove the marker (`rm <marker>`).
- Tests use only temporary synthetic databases and stubbed process checks; no real user DB or real `pgrep`/`fuser` binaries are touched.

## Troubleshooting

- **OpenCode is running**: close the desktop app. If it is already closed, stop its background service: `opencode service stop`.
- **Database is in use by PID(s)**: close OpenCode and its background service (`opencode service stop`), check `lsof ~/.local/share/opencode/opencode.db`, then retry.
- **Could not verify whether OpenCode is running / fuser not installed**: install the tool in a trusted system directory (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`); `--skip-fuser` covers only missing `fuser`.
- **Another oclean vacuum is already running**: wait for the other run; the lock is released on exit.
- **Refusing to operate on symlinked database path**: pass the real DB file, not a symlink.
- **Insufficient free disk space**: free space next to the DB and retry.
- **Swap recovery required**: follow the recorded paths/steps printed in the error while OpenCode is closed, then remove the marker.
- **Below 50% threshold**: use `--min-shrink-percent=<value>` only if you still want a rebuild.

## Development

```bash
make build
make release VERSION=v0.1.0
make release-check VERSION=v0.1.0
make test
make vet
make cover       # coverage gate: 85%
make ci-local    # fmt check, vet, race/shuffle tests, coverage, build smoke
make security    # govulncheck + gosec
make staticcheck # staticcheck
```

CI (`.github/workflows/ci.yml`) runs formatting, vet, `go test -race -shuffle=on`, the 85% coverage gate, `govulncheck`, `gosec`, `staticcheck`, a build, and `--help` smoke tests. Tests are hermetic and use temporary synthetic databases only.

## Releasing

1. Update `CHANGELOG.md` with a dated `[X.Y.Z]` section, commit it, then create and push a SemVer tag: `git tag -a vX.Y.Z -m "vX.Y.Z"` and `git push origin vX.Y.Z`.
2. The `Release` workflow builds Linux, macOS, and Windows archives for amd64 and arm64, generates `checksums.txt`, extracts release notes from the matching `CHANGELOG.md` section (falling back to generated notes), and publishes a non-draft GitHub Release titled with the tag. Re-running the workflow for the same tag intentionally replaces assets and refreshes notes.
3. For a dry run without publishing, start the `Release` workflow manually (`workflow_dispatch`); it builds and uploads workflow artifacts only.
4. After pushing a real tag, wait for the `Release` workflow to finish, then verify the release title, notes, all six archives, and `checksums.txt`. Download one archive, verify its checksum, confirm `oclean --version` matches the tag, and run help plus `analyze` against a synthetic database only.

Local preflight: `make release-check VERSION=v0.1.0` builds the stripped binary, verifies `--version` and help smoke checks, and confirms `CHANGELOG.md` has the matching version section.

Layout: `cmd/oclean` entrypoint; `internal/oclean` CLI, formatting, stats, analyze, staged vacuum, swap/disk helpers, and synthetic tests.

Dependencies: Go standard library, pure-Go `modernc.org/sqlite`, and `golang.org/x/sys` for platform rename/disk-space helpers.

## Credits

Original idea and safety workflow: [chncaesar/opencode-db-clean](https://github.com/chncaesar/opencode-db-clean)

## License

MIT. See [LICENSE](LICENSE).
