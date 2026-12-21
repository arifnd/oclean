# oclean

`oclean` is a small Go CLI I built to check and clean up my OpenCode SQLite database.

It was inspired by [chncaesar/opencode-db-clean](https://github.com/chncaesar/opencode-db-clean) (the Python `ocdbc` tool).

## Story

My OpenCode database reached **6 GB**.

I looked around for something that could clean it safely and found `ocdbc`. It was exactly the kind of tool I needed, but setting up Python packages just for one cleanup task felt like more than I wanted to manage. I preferred to keep my environment clean and use a single self-contained tool.

So I rewrote the idea in Go as `oclean`:

- one binary I can build and run right away
- no Python, no pip, no virtualenv
- easy to delete when I'm done

Credit for the original idea, safety flow, and report concept goes to the upstream `opencode-db-clean` project. This repo is my own Go implementation.

## What it does

OpenCode stores its data in a SQLite file at:

```text
~/.local/share/opencode/opencode.db
```

SQLite can keep freed pages inside the database file instead of handing that space back to the filesystem. That means the file can look huge even when a lot of it is empty space.

`oclean` has two commands:

- **`oclean analyze`**: shows how much space is really used vs. empty. Read-only and safe.
- **`oclean vacuum`**: safely rebuilds the database to reclaim empty space, with a backup and integrity checks.

## Quick start

Runtime requirements for `vacuum`: `pgrep` (to detect a running OpenCode
process) and `fuser` (to detect open database handles). `analyze` only needs the
`oclean` binary itself.

For safety, `vacuum` does not trust `PATH`: it resolves `pgrep` and `fuser`
only from absolute trusted system directories (`/usr/bin`, `/bin`, `/usr/sbin`,
`/sbin`, checked in that order). A fake tool in a user-writable or unexpected
directory on `PATH` is ignored. If a trusted tool is missing or unusable,
`vacuum` fails closed instead of guessing: missing `pgrep` always aborts, and
missing `fuser` aborts unless you explicitly pass `--skip-fuser`.

Close OpenCode first. Then:

```bash
# 1. Build it
go build -o oclean ./cmd/oclean

# 2. Look at the database (does not change anything)
./oclean analyze

# 3. If there is meaningful space to reclaim, clean it
./oclean vacuum
```

`vacuum` asks for confirmation, creates a timestamped backup, and only then rebuilds the database.

## Build

Requirements: Go 1.27+ (see `go.mod`). The SQLite driver is pure Go (`modernc.org/sqlite`), so you do not need a C compiler or CGO.

```bash
go build -o oclean ./cmd/oclean
```

Or run from source:

```bash
go run ./cmd/oclean --help
```

## Commands

| Command | What it does | Safe? |
| --- | --- | --- |
| `oclean analyze` | Prints database size, live data, unused space, table stats, session ages, and largest messages. | Yes: read-only, never writes to the DB. |
| `oclean vacuum` | Aborts if OpenCode is running or the DB is in use, checkpoints WAL, verifies integrity, creates a verified backup, enables incremental auto-vacuum, runs VACUUM, restores WAL, and runs a final integrity check. | Changes the DB, but only after confirmation and backup by default. |

Built-in help:

```bash
oclean --help
oclean analyze --help
oclean vacuum --help
```

## What `analyze` shows

- File path and detected OpenCode history layout (`1.x` or `2.x`, including child sessions)
- File size, page size, page count, journal mode, auto-vacuum mode, foreign-key status
- Live data size vs. freelist (unused) space and estimated savings from VACUUM
- Row counts and payload sizes for message, part, and event tables
- Session count, oldest/newest dates (UTC), and age distribution
- The five largest message rows

Payload sizes are measured as encoded bytes. If a newer database still has old tables around, `oclean` sticks to the current history layout. Missing history tables show as `N/A`.

## What `vacuum` does

In order:

1. **Checks OpenCode is not running**: aborts with a warning if any `opencode` process is detected. The check fails closed if it cannot be performed and cannot be skipped with `--force` or `--skip-fuser`.
2. **Checks for open handles**: uses `fuser`; refuses to continue if OpenCode still has the file open.
3. **Acquires a single-instance lock**: creates a sidecar lock file (`<db>.oclean.lock`) so a second `oclean vacuum` cannot overlap; aborts if another run already holds it.
4. **Checkpoints WAL**: moves write-ahead log data into the main DB.
5. **Checks integrity**: aborts if the DB looks corrupt.
6. **Creates a backup**: copies the DB to `<db>.backup.<timestamp>` and verifies the copy.
7. **Sets `auto_vacuum = INCREMENTAL`**: prepares the DB for incremental cleanup later.
8. **Runs `VACUUM`**: rebuilds the database and checks the setting took effect.
9. **Re-enables WAL**: switches journal mode back to `wal`.
10. **Runs final integrity check**: confirms the rebuilt DB is healthy.

You'll see a prompt:

```text
Proceed with VACUUM? [y/N]
```

Type `y` or `yes` to continue. Anything else cancels without changing the database.

## Options

| Flag | Applies to | Meaning |
| --- | --- | --- |
| `--path <file>` | `analyze`, `vacuum` | Use a custom DB path instead of the default. |
| `--force`, `-f` | `vacuum` | Skip the confirmation prompt. Still makes a backup unless `--no-backup` is also set. Does not bypass the running-OpenCode guard. |
| `--no-backup` | `vacuum` | Skip the backup step. Risky: no backup means no easy restore. |
| `--skip-fuser` | `vacuum` | Continue even if `fuser` is not installed. Does not bypass the running-OpenCode guard. Only use this when you are sure OpenCode is closed. |
| `--no-color` | all | Turn off ANSI colors. Colors also turn off automatically when output is not a terminal. |
| `-h`, `--help` | all | Show help. |

## Examples

```bash
# Check the default database
oclean analyze

# Check a database somewhere else
oclean analyze --path /tmp/my.db

# Clean with confirmation and backup
oclean vacuum

# Skip confirmation (backup still created)
oclean vacuum --force

# Custom database path
oclean vacuum --path /tmp/my.db

# fuser is not installed, but OpenCode is definitely closed
oclean vacuum --skip-fuser --force

# No backup and no confirmation (use with care)
oclean vacuum --no-backup --force

# Help
oclean --help
oclean analyze --help
oclean vacuum --help
```

## Safety

- **Close OpenCode before running `vacuum`.** Do not run it while OpenCode is using the same database.
- `vacuum` resolves `pgrep` and `fuser` only from trusted system directories (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`) and ignores `PATH`, so a fake executable in a user-writable directory cannot spoof a safety check. This is a fixed trust list with no environment or flag override.
- `vacuum` first checks for running `opencode` processes and cancels with a warning if any are found. If the process check cannot be performed (including missing or untrusted `pgrep`), `vacuum` fails closed instead of guessing. `--force` and `--skip-fuser` do not bypass this guard.
- `vacuum` also checks for open handles with `fuser` and refuses to continue if the DB is busy. If `fuser` is unavailable from the trusted system directories, `vacuum` fails closed unless you pass `--skip-fuser`.
- `vacuum` takes a single-instance lock (`<db>.oclean.lock`) so two vacuums cannot run at the same time against the same database; the lock is released and the lock file removed when the run ends.
- Integrity is checked before and after the rebuild.
- A verified backup is saved next to the DB as `<db>.backup.<timestamp>` unless `--no-backup` is used.
- `oclean` does not delete sessions or decide what history matters. It only analyzes storage and rebuilds the file when asked.
- Tests use temporary synthetic databases only. They never need OpenCode installed or touch a real user database.

## Troubleshooting

**`Database not found`**
Check the path. The default is `~/.local/share/opencode/opencode.db`. Use `--path` if your database lives elsewhere.

**`Database is in use by PID(s)`**
OpenCode still has the database open. Quit OpenCode completely and run the command again.

**`OpenCode is running`**
`vacuum` aborts before making any changes when an `opencode` process is detected. Close OpenCode completely, then run it again. `--force` and `--skip-fuser` do not bypass this guard.

**`Could not verify whether OpenCode is running`**
The process check failed (for example, `pgrep` is unavailable from the trusted system directories, untrusted, or timed out). `vacuum` refuses to continue without verifying that OpenCode is closed. Install `pgrep` in a trusted system directory (`/usr/bin`, `/bin`, `/usr/sbin`, or `/sbin`) and make sure `PATH` does not need to supply it, then retry. `--skip-fuser` does not bypass this guard.

**`Another oclean vacuum is already running`**
Another `oclean vacuum` process is working on the same database. Wait for it to finish, then run the command again. The lock is released automatically when that process exits.

**`fuser is not installed`**
Install `fuser` in a trusted system directory (often via the `psmisc` package on Linux), or run `oclean vacuum --skip-fuser` only if you are certain OpenCode is closed. `fuser` is never resolved from `PATH`, so a copy in a user-writable directory will not be used.

**Where is the backup?**
The path is printed during the backup step and again in the results. It looks like:

```text
/path/to/opencode.db.backup.2026-07-22T123045
```

Restore it with:

```bash
cp /path/to/opencode.db.backup.TIMESTAMP /path/to/opencode.db
```

Keep the backup until you've checked that OpenCode starts and your sessions look right.

**The report says the freelist is already small**
If unused space is below 5%, VACUUM won't free much. You can skip it; running it would still enable incremental auto-vacuum.

## Development

```bash
gofmt -w .
go build ./...
go test ./...
go vet ./...
```

Or with the Makefile:

```bash
make build
make test
make vet
make cover       # writes coverage.out, prints coverage, fails below 85%
make ci-local    # formatting, vet, race/shuffled tests, coverage, build smoke
make security    # govulncheck + gosec (downloads pinned tool versions)
make staticcheck # staticcheck (downloads pinned tool version)
```

CI runs the same checks in `.github/workflows/ci.yml`: formatting, vet,
race/shuffled tests, the 85% coverage gate for `internal/oclean`,
`govulncheck`, `gosec`, `staticcheck`, a build, and safe `--help` smoke tests.
Tests are hermetic and use only temporary synthetic databases; CI never
touches a real OpenCode database or real process checks.

Layout:

```text
cmd/oclean/main.go        thin entrypoint
internal/oclean/          CLI, formatting, stats, analyze, vacuum
internal/oclean/*_test.go tests using synthetic temp databases
tasks/                    task breakdown and tracking files
```

Dependencies: the Go standard library plus one direct external module,
[`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite) (pure Go, no
CGO).

## Credits

- Original idea and safety workflow: [chncaesar/opencode-db-clean](https://github.com/chncaesar/opencode-db-clean)
- Go implementation: this repo (`oclean`)

## License

MIT. See [LICENSE](LICENSE).
