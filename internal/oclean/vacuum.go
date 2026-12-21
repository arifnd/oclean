package oclean

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// defaultTrustedToolDirs lists the only directories where production process
// checks look for pgrep and fuser. PATH is intentionally ignored so a
// user-writable directory earlier on PATH cannot shadow these safety tools.
var defaultTrustedToolDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// resolveTrustedExecutable finds name only inside dirs (or the default trusted
// system directories when dirs is nil). It never consults PATH.
func resolveTrustedExecutable(name string, dirs []string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", fmt.Errorf("%s is not available: trusted system directories are not configured on Windows", name)
	}
	if dirs == nil {
		dirs = defaultTrustedToolDirs
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", fmt.Errorf("%s is not available in trusted system directories (%s)", name, strings.Join(dirs, ", "))
}

// FuserChecker checks for processes holding a database file open using fuser.
type FuserChecker struct {
	// Executable optionally injects the fuser path for tests. When empty,
	// production resolves fuser only from trusted system directories.
	Executable string
	// trustedDirs is a test seam; nil uses the production trusted paths.
	trustedDirs []string
}

// Check reports PIDs holding dbPath open. It returns (nil, nil) when fuser is
// unavailable (including no trusted binary) or times out.
func (c FuserChecker) Check(ctx context.Context, dbPath string) ([]string, error) {
	executable := c.Executable
	if executable == "" {
		resolved, err := resolveTrustedExecutable("fuser", c.trustedDirs)
		if err != nil {
			return nil, nil
		}
		executable = resolved
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(timeoutCtx, executable, dbPath) // #nosec G204 -- executable is resolved from fixed trusted system directories or injected by tests.
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard

	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if timeoutCtx.Err() == context.DeadlineExceeded {
			return nil, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			pids := strings.Fields(stdout.String())
			if len(pids) == 0 {
				return []string{}, nil
			}
			return pids, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	pids := strings.Fields(stdout.String())
	if len(pids) == 0 {
		return []string{}, nil
	}
	return pids, nil
}

// PgrepOpenCodeChecker detects running OpenCode processes by exact process
// name (case-insensitive) using pgrep. It does not match arbitrary command
// lines that merely contain the word "opencode".
type PgrepOpenCodeChecker struct {
	// Executable optionally injects the pgrep path for tests. When empty,
	// production resolves pgrep only from trusted system directories.
	Executable string
	// trustedDirs is a test seam; nil uses the production trusted paths.
	trustedDirs []string
}

// Check returns PIDs of processes named opencode/OpenCode. It returns a
// non-nil empty slice when no matching process is running, and an error when
// detection cannot be performed (fail closed).
func (c PgrepOpenCodeChecker) Check(ctx context.Context) ([]string, error) {
	executable := c.Executable
	if executable == "" {
		resolved, err := resolveTrustedExecutable("pgrep", c.trustedDirs)
		if err != nil {
			return nil, fmt.Errorf("pgrep is not available: %w", err)
		}
		executable = resolved
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(timeoutCtx, executable, "-i", "-x", "opencode") // #nosec G204 -- executable is resolved from fixed trusted system directories or injected by tests.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pgrep is not available: %w", err)
		}
		if timeoutCtx.Err() == context.DeadlineExceeded {
			return nil, errors.New("OpenCode process check timed out")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if strings.TrimSpace(stdout.String()) == "" {
				if exitErr.ExitCode() == 1 {
					return []string{}, nil
				}
				msg := strings.TrimSpace(stderr.String())
				if msg != "" {
					return nil, fmt.Errorf("pgrep failed (exit %d): %s", exitErr.ExitCode(), msg)
				}
				return nil, fmt.Errorf("pgrep failed (exit %d)", exitErr.ExitCode())
			}
		} else {
			return nil, fmt.Errorf("run pgrep: %w", err)
		}
	}

	pids := strings.Fields(stdout.String())
	if len(pids) == 0 {
		return []string{}, nil
	}
	return pids, nil
}

func (r *Runner) runVacuum(ctx context.Context, opts vacuumOptions) (runErr error) {
	start := time.Now()
	dbPath := r.effectivePath(opts.path)
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			return &RunError{
				Kind:    ErrDatabaseNotFound,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Database not found: %s", dbPath),
			}
		}
		return &RunError{
			Kind:    ErrDatabaseAccess,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Cannot access database %s: %v", dbPath, err),
		}
	}

	// 0. Refuse to run while any OpenCode process is running. This guard cannot
	// be bypassed with --force or --skip-fuser and fails closed if detection
	// cannot be performed.
	if r.OpenCodeChecker == nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Message: "Could not verify whether OpenCode is running (process check unavailable).\n" +
				"  Aborting without touching the database.\n" +
				"  This check cannot be skipped with --force or --skip-fuser.",
		}
	}
	openCodePIDs, err := r.OpenCodeChecker.Check(ctx)
	if err != nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Err:  err,
			Message: fmt.Sprintf(
				"Could not verify whether OpenCode is running: %v\n"+
					"  Aborting without touching the database.\n"+
					"  Close OpenCode completely, then try again. "+
					"This check cannot be skipped with --force or --skip-fuser.",
				err,
			),
		}
	}
	if openCodePIDs == nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Message: "Could not verify whether OpenCode is running (process check unavailable).\n" +
				"  Aborting without touching the database.\n" +
				"  This check cannot be skipped with --force or --skip-fuser.",
		}
	}
	if len(openCodePIDs) > 0 {
		return &RunError{
			Kind: ErrOpenCodeRunning,
			Path: dbPath,
			PIDs: openCodePIDs,
			Message: fmt.Sprintf(
				"Warning: OpenCode is running (PID(s): %s).\n"+
					"  Close OpenCode completely, then re-run 'oclean vacuum'.\n"+
					"  This safety check cannot be skipped with --force or --skip-fuser.",
				strings.Join(openCodePIDs, ", "),
			),
		}
	}

	// 1. Check that OpenCode is not holding the database file open.
	pids, err := r.ProcessChecker.Check(ctx, dbPath)
	if err != nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "fuser",
			Path: dbPath,
			Err:  err,
			Message: fmt.Sprintf(
				"Could not verify whether the database is in use: %v\n"+
					"  Re-run with --skip-fuser only if you are certain OpenCode is not running.",
				err,
			),
		}
	}
	switch {
	case pids == nil:
		if opts.skipFuser {
			r.info(r.c("yellow",
				"Could not verify DB is unused (fuser not available). "+
					"Proceeding because --skip-fuser was given.",
			))
		} else {
			return &RunError{
				Kind: ErrCheckUnavailable,
				Tool: "fuser",
				Path: dbPath,
				Message: "Could not verify whether the database is in use.\n" +
					"  fuser is not installed. Install it, or re-run with:\n" +
					"    oclean vacuum --skip-fuser\n" +
					"  (only if you are certain OpenCode is not running)",
			}
		}
	case len(pids) > 0:
		return &RunError{
			Kind: ErrDatabaseBusy,
			Path: dbPath,
			PIDs: pids,
			Message: fmt.Sprintf(
				"Database is in use by PID(s): %s.\n  Quit OpenCode completely, then re-run.",
				strings.Join(pids, ", "),
			),
		}
	default:
		r.ok("No process has the database open")
		r.info(r.c("dim",
			"Keep OpenCode closed until VACUUM completes — "+
				"re-opening it before this finishes will cause data loss.",
		))
	}

	// 1b. Acquire a single-instance advisory lock before reading or mutating
	// the database.
	if r.VacuumLock == nil {
		return &RunError{
			Kind: ErrLockFailed,
			Path: dbPath,
			Message: "Could not acquire vacuum lock (lock manager unavailable).\n" +
				"  Aborting without touching the database.",
		}
	}
	vacuumLock := r.VacuumLock
	if err := vacuumLock.Acquire(ctx, dbPath); err != nil {
		if errors.Is(err, ErrVacuumLocked) {
			return &RunError{
				Kind: ErrVacuumLocked,
				Path: dbPath,
				Err:  err,
				Message: fmt.Sprintf(
					"Another oclean vacuum is already running for %s.\n  Wait for it to finish, then try again.",
					dbPath,
				),
			}
		}
		return &RunError{
			Kind: ErrLockFailed,
			Path: dbPath,
			Err:  err,
			Message: fmt.Sprintf(
				"Could not acquire vacuum lock: %v\n  Aborting without touching the database.",
				err,
			),
		}
	}
	defer func() {
		if err := vacuumLock.Release(); err != nil {
			releaseErr := &RunError{
				Kind:    ErrLockFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to release vacuum lock: %v", err),
			}
			if runErr == nil {
				runErr = releaseErr
			} else {
				runErr = errors.Join(runErr, releaseErr)
			}
		}
	}()

	// 2. Collect before stats.
	before, err := CollectStats(ctx, dbPath, r.Err)
	if err != nil {
		return &RunError{
			Kind:    ErrDatabaseRead,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Failed to read database: %v", err),
		}
	}

	fmt.Fprintln(r.Out)
	fmt.Fprintf(r.Out, "  Current size:   %s\n", fmtBytes(before.FileSize))
	fmt.Fprintf(r.Out, "  Live data:      %s\n", fmtBytes(before.LiveBytes))
	fmt.Fprintf(r.Out, "  Freelist:       %s (%.0f%%)\n", fmtBytes(before.FreelistBytes), before.FreelistPct)
	if before.FreelistPct < 5 {
		fmt.Fprintln(r.Out)
		r.info("Freelist is already small. VACUUM won't reclaim much, but will enable auto_vacuum.")
	}

	// 3. Confirm.
	if !opts.force {
		fmt.Fprintln(r.Out)
		fmt.Fprintf(r.Out, "  %s [y/N] ", r.c("yellow", "Proceed with VACUUM?"))
		line, readErr := readLine(r.In)
		fmt.Fprintln(r.Out)
		if readErr != nil && line == "" {
			r.info("Cancelled.")
			return nil
		}
		resp := strings.ToLower(strings.TrimSpace(line))
		if resp != "y" && resp != "yes" {
			r.info("Cancelled.")
			return nil
		}
	}

	// 4. Checkpoint WAL + integrity check before making a backup.
	fmt.Fprintln(r.Out)
	r.info("Checkpointing WAL …")
	if err := checkpointWAL(ctx, dbPath); err != nil {
		return &RunError{
			Kind:    ErrCheckpointFailed,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("WAL checkpoint failed: %v", err),
		}
	}
	r.ok("WAL checkpointed")

	r.info("Running integrity check …")
	result, err := integrityCheck(ctx, dbPath)
	if err != nil {
		return &RunError{
			Kind:    ErrIntegrityFailed,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Integrity check failed: %v\n  Aborting.", err),
		}
	}
	if result != "ok" {
		return &RunError{
			Kind:    ErrIntegrityFailed,
			Path:    dbPath,
			Message: fmt.Sprintf("Integrity check failed: %s\n  Aborting.", result),
		}
	}
	r.ok("Integrity check passed")

	// 5. Create and verify backup.
	var backupPath string
	if !opts.noBackup {
		ts := r.Now().Format("2006-01-02T150405")
		backupPath = fmt.Sprintf("%s.backup.%s", dbPath, ts)
		r.info("Creating backup …")
		r.info("  " + backupPath)
		if err := copyFile(dbPath, backupPath); err != nil {
			return &RunError{
				Kind:    ErrBackupFailed,
				Path:    backupPath,
				Err:     diskFullError(backupPath, err),
				Message: fmt.Sprintf("Failed to create backup: %v", err),
			}
		}
		fi, err := os.Stat(backupPath)
		if err != nil {
			return &RunError{
				Kind:    ErrBackupFailed,
				Path:    backupPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to read backup size: %v", err),
			}
		}
		r.ok(fmt.Sprintf("Backup created (%s)", fmtBytes(fi.Size())))

		r.info("Verifying backup integrity …")
		backupResult, err := integrityCheck(ctx, backupPath)
		if err != nil {
			return &RunError{
				Kind:    ErrBackupFailed,
				Path:    backupPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to verify backup: %v", err),
			}
		}
		if backupResult != "ok" {
			return &RunError{
				Kind:    ErrBackupFailed,
				Path:    backupPath,
				Message: fmt.Sprintf("Backup integrity check failed: %s\n  Backup at %s may be corrupt.", backupResult, backupPath),
			}
		}
		r.ok("Backup integrity verified")
	} else {
		r.info(r.c("yellow", "Skipping backup (--no-backup)"))
	}

	// 5b. Recheck OpenCode processes and open DB handles immediately before the
	// destructive VACUUM step; never rely only on the initial preflight.
	if err := r.recheckBeforeVacuum(ctx, dbPath, opts, backupPath); err != nil {
		return err
	}

	// 6. Execute VACUUM sequence on one dedicated connection.
	r.info("Enabling auto_vacuum = INCREMENTAL …")
	err = withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		if err := execRowsPragma(ctx, conn, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to set auto_vacuum: %v", err),
			}
		}

		r.info("Running VACUUM (may take 30–90 seconds) …")
		if err := vacuumWithProgress(ctx, conn, dbPath, r.Out); err != nil {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("VACUUM failed: %v", err),
			}
		}
		r.ok("VACUUM complete")

		var mode int64
		if err := conn.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to read auto_vacuum: %v", err),
			}
		}
		if mode != 2 {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Message: fmt.Sprintf("Could not enable incremental vacuum (mode: %s)", autoVacuumLabel(int(mode))),
			}
		}
		r.ok(fmt.Sprintf("auto_vacuum set to %s", autoVacuumLabel(int(mode))))

		r.info("Re-enabling WAL journal mode …")
		if err := execRowsPragma(ctx, conn, "PRAGMA journal_mode = WAL"); err != nil {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to re-enable WAL journal mode: %v", err),
			}
		}
		var journal string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
			return &RunError{
				Kind:    ErrVacuumFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to read journal_mode: %v", err),
			}
		}
		r.ok(fmt.Sprintf("journal_mode = %s", journal))

		r.info("Running final integrity check …")
		var finalResult string
		if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&finalResult); err != nil {
			return &RunError{
				Kind:    ErrIntegrityFailed,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Post-VACUUM integrity check failed: %v%s", err, restoreHint(backupPath, dbPath)),
			}
		}
		if finalResult != "ok" {
			return &RunError{
				Kind:    ErrIntegrityFailed,
				Path:    dbPath,
				Message: fmt.Sprintf("Post-VACUUM integrity check failed: %s%s", finalResult, restoreHint(backupPath, dbPath)),
			}
		}
		r.ok("Integrity check passed")
		return nil
	})
	if err != nil {
		var runErr *RunError
		if errors.As(err, &runErr) {
			return runErr
		}
		return &RunError{
			Kind:    ErrVacuumFailed,
			Path:    dbPath,
			Err:     err,
			Message: err.Error(),
		}
	}

	// 7. Report results.
	fi, err := os.Stat(dbPath)
	if err != nil {
		return &RunError{
			Kind:    ErrDatabaseRead,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Failed to read database size: %v", err),
		}
	}
	afterSize := fi.Size()
	r.renderVacuumResults(before.FileSize, afterSize, backupPath, time.Since(start))
	return nil
}

// recheckBeforeVacuum repeats the OpenCode process and open-handle checks
// immediately before VACUUM so a process that started during backup/checkpoint
// still cancels the operation. It fails closed on any checker error/unavailable
// result and reports any backup already created before the abort.
func (r *Runner) recheckBeforeVacuum(ctx context.Context, dbPath string, opts vacuumOptions, backupPath string) error {
	unchangedNote := "\n  VACUUM was not started and the database was not modified."
	if backupPath != "" {
		unchangedNote += fmt.Sprintf("\n  Backup already created: %s", backupPath)
	}
	r.info("Running final safety recheck before VACUUM …")

	if r.OpenCodeChecker == nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Message: "Safety recheck failed before VACUUM: process check unavailable." +
				unchangedNote +
				"\n  This check cannot be skipped with --force or --skip-fuser.",
		}
	}
	openCodePIDs, err := r.OpenCodeChecker.Check(ctx)
	if err != nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Err:  err,
			Message: fmt.Sprintf(
				"Safety recheck failed before VACUUM: could not verify whether OpenCode is running: %v%s\n"+
					"  This check cannot be skipped with --force or --skip-fuser.",
				err, unchangedNote,
			),
		}
	}
	if openCodePIDs == nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "pgrep",
			Path: dbPath,
			Message: "Safety recheck failed before VACUUM: could not verify whether OpenCode is running (process check unavailable)." +
				unchangedNote +
				"\n  This check cannot be skipped with --force or --skip-fuser.",
		}
	}
	if len(openCodePIDs) > 0 {
		return &RunError{
			Kind: ErrOpenCodeRunning,
			Path: dbPath,
			PIDs: openCodePIDs,
			Message: fmt.Sprintf(
				"Warning: OpenCode is running (PID(s): %s) was detected during final safety recheck before VACUUM.%s\n"+
					"  Close OpenCode completely, then re-run 'oclean vacuum'. "+
					"This check cannot be skipped with --force or --skip-fuser.",
				strings.Join(openCodePIDs, ", "), unchangedNote,
			),
		}
	}

	if r.ProcessChecker == nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "fuser",
			Path: dbPath,
			Message: "Safety recheck failed before VACUUM: open-handle check unavailable." +
				unchangedNote,
		}
	}
	pids, err := r.ProcessChecker.Check(ctx, dbPath)
	if err != nil {
		return &RunError{
			Kind: ErrCheckUnavailable,
			Tool: "fuser",
			Path: dbPath,
			Err:  err,
			Message: fmt.Sprintf(
				"Safety recheck failed before VACUUM: could not verify whether the database is in use: %v%s\n"+
					"  Re-run with --skip-fuser only if you are certain OpenCode is not running.",
				err, unchangedNote,
			),
		}
	}
	switch {
	case pids == nil:
		if opts.skipFuser {
			r.info(r.c("yellow",
				"Could not verify DB is unused during final recheck (fuser not available). "+
					"Proceeding because --skip-fuser was given.",
			))
		} else {
			return &RunError{
				Kind: ErrCheckUnavailable,
				Tool: "fuser",
				Path: dbPath,
				Message: "Safety recheck failed before VACUUM: could not verify whether the database is in use.\n" +
					"  fuser is not installed. Install it, or re-run with:\n" +
					"    oclean vacuum --skip-fuser\n" +
					"  (only if you are certain OpenCode is not running)" + unchangedNote,
			}
		}
	case len(pids) > 0:
		return &RunError{
			Kind: ErrDatabaseBusy,
			Path: dbPath,
			PIDs: pids,
			Message: fmt.Sprintf(
				"Database is in use by PID(s): %s was detected during final safety recheck before VACUUM.%s\n"+
					"  Quit OpenCode completely, then re-run.",
				strings.Join(pids, ", "), unchangedNote,
			),
		}
	}

	r.ok("Final safety recheck passed")
	return nil
}

func (r *Runner) renderVacuumResults(beforeSize, afterSize int64, backupPath string, elapsed time.Duration) {
	reclaimed := beforeSize - afterSize

	fmt.Fprintln(r.Out)
	fmt.Fprintln(r.Out, r.c("bold", "Results"))
	fmt.Fprintln(r.Out, r.hr())
	fmt.Fprintf(r.Out, "  Before:   %s\n", fmtBytes(beforeSize))
	fmt.Fprintf(r.Out, "  After:    %s\n", fmtBytes(afterSize))
	if reclaimed >= 0 {
		detail := fmtBytes(reclaimed)
		if beforeSize > 0 {
			detail = fmt.Sprintf("%s (%.0f%%)", detail, float64(reclaimed)/float64(beforeSize)*100)
		}
		fmt.Fprintf(r.Out, "  Reclaimed: %s\n", r.c("green", detail))
	} else {
		detail := fmtBytes(-reclaimed)
		if beforeSize > 0 {
			detail = fmt.Sprintf("%s (%.0f%%)", detail, float64(-reclaimed)/float64(beforeSize)*100)
		}
		fmt.Fprintf(r.Out, "  Growth:   %s (unexpected — check backup)\n", r.c("yellow", detail))
	}
	fmt.Fprintf(r.Out, "  Elapsed time: %s\n", formatDuration(elapsed))
	if backupPath != "" {
		fmt.Fprintln(r.Out)
		fmt.Fprintf(r.Out, "  Backup:   %s\n", backupPath)
		fmt.Fprintf(r.Out, "  %s\n", r.c("dim", "(Keep it until you verify OpenCode works correctly)"))
	}
	fmt.Fprintln(r.Out)
}

func restoreHint(backupPath, dbPath string) string {
	if backupPath != "" {
		return fmt.Sprintf("\n  Restore from backup: cp %s %s", backupPath, dbPath)
	}
	return "\n  No backup was created (--no-backup was used)."
}

func readLine(r io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			return b.String(), err
		}
	}
}

func withRWConn(ctx context.Context, dbPath string, fn func(*sql.Conn) error) error {
	baseDSN, err := fileDSN(dbPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", baseDSN+"?mode=rw")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		return err
	}
	return fn(conn)
}

func execRowsPragma(ctx context.Context, conn *sql.Conn, statement string) error {
	rows, err := conn.QueryContext(ctx, statement)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func checkpointWAL(ctx context.Context, dbPath string) error {
	return withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		return execRowsPragma(ctx, conn, "PRAGMA wal_checkpoint(TRUNCATE)")
	})
}

func integrityCheck(ctx context.Context, dbPath string) (string, error) {
	var result string
	err := withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result)
	})
	return result, err
}

func vacuumWithProgress(ctx context.Context, conn *sql.Conn, dbPath string, out io.Writer) error {
	tempPath := dbPath + "-vacuum"

	if err := os.Remove(tempPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale vacuum temp file: %w", err)
	}

	pollCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()

		seen := make(map[int64]struct{})
		lastLen := 0
		check := func() {
			fi, err := os.Stat(tempPath)
			if err != nil {
				return
			}
			size := fi.Size()
			if _, ok := seen[size]; ok {
				return
			}
			seen[size] = struct{}{}
			line := fmt.Sprintf("\r    writing %s ...", fmtBytes(size))
			if l := len(line) - 1; l > lastLen {
				lastLen = l
			}
			fmt.Fprint(out, line)
		}

		check()
		for {
			select {
			case <-pollCtx.Done():
				fmt.Fprintf(out, "\r%s\r", strings.Repeat(" ", lastLen))
				return
			case <-ticker.C:
				check()
			}
		}
	}()

	_, execErr := conn.ExecContext(ctx, "VACUUM")
	cancel()
	wg.Wait()

	if err := os.Remove(tempPath); err != nil && !os.IsNotExist(err) {
		if execErr == nil {
			execErr = fmt.Errorf("remove vacuum temp file: %w", err)
		}
	}
	return execErr
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- src is the CLI-selected database path.
	if err != nil {
		return err
	}
	defer in.Close()

	fi, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm()) // #nosec G304 -- dst is the sibling backup path derived from the CLI-selected database path.
	if err != nil {
		return err
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = os.Remove(dst)
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	cleanup = false

	_ = os.Chmod(dst, fi.Mode().Perm())
	_ = os.Chtimes(dst, fi.ModTime(), fi.ModTime())
	return nil
}
