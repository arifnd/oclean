package oclean

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestVacuumMissingDatabaseAndPathErrors(t *testing.T) {
	t.Run("missing database", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		checker := &stubChecker{pids: []string{}}
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", missing, "--force"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "Database not found") || !strings.Contains(errOut.String(), missing) {
			t.Errorf("stderr = %q, want missing path message", errOut.String())
		}
		if len(checker.calls) != 0 {
			t.Errorf("checker calls = %v, want none for missing DB", checker.calls)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("missing database was created (stat err=%v)", err)
		}
	})

	t.Run("multiple busy pids", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()

		checker := &stubChecker{pids: []string{"12", "34"}}
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "Database is in use by PID(s): 12, 34.") {
			t.Errorf("stderr = %q, want formatted pid list", errOut.String())
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("process checker error", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()

		checker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
			return nil, errors.New("checker exploded")
		})
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "checker exploded") || !strings.Contains(errOut.String(), "--skip-fuser") {
			t.Errorf("stderr = %q, want checker error and guidance", errOut.String())
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("directory path", func(t *testing.T) {
		parent := t.TempDir()
		dirPath := filepath.Join(parent, "dbdir")
		if err := os.Mkdir(dirPath, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		checker := &stubChecker{pids: []string{}}
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", dirPath, "--force", "--no-backup"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "Failed to read database") {
			t.Errorf("stderr = %q, want database read failure", errOut.String())
		}
		if len(checker.calls) != 1 || checker.calls[0] != dirPath {
			t.Errorf("checker calls = %v, want [%s]", checker.calls, dirPath)
		}
		if matches, _ := filepath.Glob(filepath.Join(parent, "*.backup.*")); len(matches) != 0 {
			t.Errorf("unexpected backups: %v", matches)
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "dbdir" {
			t.Errorf("unexpected files created: %v", entries)
		}
	})

	t.Run("corrupt database fails before backup", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "corrupt.db")
		content := []byte("this is definitely not a sqlite database")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}
		checker := &stubChecker{pids: []string{}}
		r, out, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (stdout %q)", code, out.String())
		}
		if !strings.Contains(errOut.String(), "Failed to read database") &&
			!strings.Contains(errOut.String(), "WAL checkpoint failed") &&
			!strings.Contains(errOut.String(), "Integrity check failed") {
			t.Errorf("stderr = %q, want database/checkpoint/integrity failure", errOut.String())
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "corrupt.db" {
			t.Errorf("directory contents = %v, want only corrupt.db", names)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read corrupt file after: %v", err)
		}
		if !bytes.Equal(after, content) {
			t.Errorf("corrupt database bytes changed")
		}
	})

	t.Run("backup creation failure", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()

		backupDir := path + ".backup.2026-07-22T123045"
		if err := os.Mkdir(backupDir, 0o755); err != nil {
			t.Fatalf("mkdir at backup path: %v", err)
		}
		checker := &stubChecker{pids: []string{}}
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "Failed to create backup") {
			t.Errorf("stderr = %q, want backup creation failure", errOut.String())
		}
		stats, err := CollectStats(context.Background(), path, nil)
		if err != nil {
			t.Fatalf("CollectStats: %v", err)
		}
		if stats.AutoVacuum != 0 {
			t.Errorf("auto_vacuum = %d, want 0 when backup fails before vacuum", stats.AutoVacuum)
		}
	})
}

func TestVacuumConfirmationAcceptedInputs(t *testing.T) {
	inputs := []struct {
		name  string
		input string
	}{
		{"lowercase y", "y\n"},
		{"yes", "yes\n"},
		{"mixed case with whitespace", "  YeS  \n"},
		{"y without newline", "y"},
	}
	for _, tt := range inputs {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			db := openTestDB(t, path)
			makeCurrentFixture(t, db)
			_ = db.Close()

			checker := &stubChecker{pids: []string{}}
			r, out, errOut := newTestRunner(tt.input, checker)
			code := r.Run(context.Background(), []string{"vacuum", "--path", path})
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
			}
			if !strings.Contains(out.String(), "auto_vacuum set to INCREMENTAL") {
				t.Errorf("vacuum did not complete:\n%s", out.String())
			}
			stats, err := CollectStats(context.Background(), path, nil)
			if err != nil {
				t.Fatalf("CollectStats: %v", err)
			}
			if stats.AutoVacuum != 2 || stats.JournalMode != "wal" {
				t.Errorf("auto_vacuum=%d journal_mode=%q, want 2/wal", stats.AutoVacuum, stats.JournalMode)
			}
		})
	}
}

func TestVacuumConfirmationCanceledInputs(t *testing.T) {
	inputs := []struct {
		name  string
		input string
	}{
		{"empty eof", ""},
		{"blank line", "\n"},
		{"n", "n\n"},
		{"no", "no\n"},
		{"maybe", "maybe\n"},
	}
	for _, tt := range inputs {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			db := openTestDB(t, path)
			makeLegacyFixture(t, db)
			_ = db.Close()

			checker := &stubChecker{pids: []string{}}
			r, out, _ := newTestRunner(tt.input, checker)
			code := r.Run(context.Background(), []string{"vacuum", "--path", path})
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 for cancelled confirmation", code)
			}
			if !strings.Contains(out.String(), "Cancelled.") {
				t.Errorf("output missing Cancelled.:\n%s", out.String())
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			stats, err := CollectStats(context.Background(), path, nil)
			if err != nil {
				t.Fatalf("CollectStats: %v", err)
			}
			if stats.AutoVacuum != 0 {
				t.Errorf("auto_vacuum = %d, want 0 after cancellation", stats.AutoVacuum)
			}
		})
	}
}

func TestVacuumReclaimsBloat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bloated.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `CREATE TABLE bloat(data BLOB);`)
	for i := 0; i < 10; i++ {
		if _, err := db.Exec(`INSERT INTO bloat(data) VALUES (zeroblob(200000))`); err != nil {
			t.Fatalf("insert bloat: %v", err)
		}
	}
	execScript(t, db, `DELETE FROM bloat;`)
	_ = db.Close()

	before, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats before: %v", err)
	}
	if before.FreelistCount <= 0 || before.FreelistPct <= 5 {
		t.Fatalf("fixture is not bloated enough: freelist=%d pct=%v", before.FreelistCount, before.FreelistPct)
	}
	if before.FileSize <= 1024*1024 {
		t.Fatalf("fixture file size = %d, want > 1 MiB", before.FileSize)
	}

	checker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--no-backup"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "Reclaimed:") {
		t.Errorf("output missing Reclaimed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "%)") {
		t.Errorf("output missing reclaimed percentage:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Elapsed time:") {
		t.Errorf("output missing elapsed time:\n%s", out.String())
	}
	if strings.Contains(out.String(), "Growth:") {
		t.Errorf("output unexpectedly reports Growth:\n%s", out.String())
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after vacuum: %v", err)
	}
	if fi.Size() >= before.FileSize {
		t.Errorf("vacuumed size %d is not smaller than before %d", fi.Size(), before.FileSize)
	}
	after, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats after: %v", err)
	}
	if after.AutoVacuum != 2 || after.JournalMode != "wal" {
		t.Errorf("auto_vacuum=%d journal_mode=%q, want 2/wal", after.AutoVacuum, after.JournalMode)
	}
	if after.FreelistCount >= before.FreelistCount {
		t.Errorf("freelist count did not shrink: before=%d after=%d", before.FreelistCount, after.FreelistCount)
	}
	if _, err := os.Stat(path + "-vacuum"); !os.IsNotExist(err) {
		t.Errorf("vacuum temp file was not cleaned up")
	}
}

func TestCopyFileMetadataAndErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.db")
	content := []byte("sqlite-content-example")
	if err := os.WriteFile(src, content, 0o640); err != nil {
		t.Fatalf("write src: %v", err)
	}
	fixed := time.Date(2025, 3, 4, 5, 6, 7, 0, time.Local)
	if err := os.Chtimes(src, fixed, fixed); err != nil {
		t.Fatalf("chtimes src: %v", err)
	}

	dst := filepath.Join(dir, "dst.db")
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("copied content = %q, want %q", got, content)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat dst: %v", err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("dst mode = %o, want 640", fi.Mode().Perm())
	}
	if !fi.ModTime().Truncate(time.Second).Equal(fixed.Truncate(time.Second)) {
		t.Errorf("dst modtime = %v, want %v", fi.ModTime(), fixed)
	}

	// Overwriting an existing larger file must truncate it.
	if err := os.WriteFile(dst, []byte("much longer existing content that must be truncated"), 0o600); err != nil {
		t.Fatalf("prepare overwrite: %v", err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile overwrite: %v", err)
	}
	got, err = os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read overwritten dst: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("overwritten content = %q, want %q", got, content)
	}

	// Missing source.
	missingOut := filepath.Join(dir, "missing-out.db")
	if err := copyFile(filepath.Join(dir, "missing-src.db"), missingOut); err == nil {
		t.Errorf("copyFile from missing source returned nil error")
	}
	if _, err := os.Stat(missingOut); !os.IsNotExist(err) {
		t.Errorf("destination created for missing source (stat err=%v)", err)
	}

	// Missing destination directory.
	if err := copyFile(src, filepath.Join(dir, "no-such-dir", "out.db")); err == nil {
		t.Errorf("copyFile into missing directory returned nil error")
	}

	// Read error (source is a directory) should clean up the partial destination.
	if runtime.GOOS != "windows" {
		srcDir := filepath.Join(dir, "srcdir")
		if err := os.Mkdir(srcDir, 0o755); err != nil {
			t.Fatalf("mkdir srcDir: %v", err)
		}
		partial := filepath.Join(dir, "partial.db")
		if err := copyFile(srcDir, partial); err == nil {
			t.Errorf("copyFile from directory returned nil error")
		}
		if _, err := os.Stat(partial); !os.IsNotExist(err) {
			t.Errorf("partial destination was not cleaned up (stat err=%v)", err)
		}
	}
}

func TestRestoreHintAndVacuumResultsRendering(t *testing.T) {
	if got, want := restoreHint("/tmp/b.db", "/tmp/db"), "\n  Restore from backup: cp /tmp/b.db /tmp/db"; got != want {
		t.Errorf("restoreHint with backup = %q, want %q", got, want)
	}
	if got, want := restoreHint("", "/tmp/db"), "\n  No backup was created (--no-backup was used)."; got != want {
		t.Errorf("restoreHint without backup = %q, want %q", got, want)
	}

	var out bytes.Buffer
	r := &Runner{Out: &out, Err: &bytes.Buffer{}, Color: false}
	r.renderVacuumResults(2048, 1024, "/tmp/db.backup.x", 1500*time.Millisecond)
	reclaimed := out.String()
	for _, want := range []string{"Reclaimed:", "1 KB (50%)", "Elapsed time: 1.50s", "Backup:   /tmp/db.backup.x", "Keep it until"} {
		if !strings.Contains(reclaimed, want) {
			t.Errorf("reclaimed output missing %q:\n%s", want, reclaimed)
		}
	}

	out.Reset()
	r.renderVacuumResults(100, 200, "", 250*time.Millisecond)
	growth := out.String()
	for _, want := range []string{"Growth:", "100 B (100%)", "Elapsed time: 250ms", "unexpected"} {
		if !strings.Contains(growth, want) {
			t.Errorf("growth output missing %q:\n%s", want, growth)
		}
	}
	for _, unwanted := range []string{"Reclaimed:", "Backup:"} {
		if strings.Contains(growth, unwanted) {
			t.Errorf("growth output unexpectedly contains %q:\n%s", unwanted, growth)
		}
	}

	var colorOut bytes.Buffer
	rc := &Runner{Out: &colorOut, Err: &bytes.Buffer{}, Color: true}
	rc.renderVacuumResults(100, 200, "", 0)
	if !strings.Contains(colorOut.String(), "\033[33m") {
		t.Errorf("growth output should be yellow when color enabled: %q", colorOut.String())
	}

	colorOut.Reset()
	rc.renderVacuumResults(200, 100, "/tmp/backup.db", 0)
	if !strings.Contains(colorOut.String(), "\033[32m") {
		t.Errorf("reclaimed output should be green when color enabled: %q", colorOut.String())
	}

	// Zero-byte before size should not produce a NaN/Inf percentage.
	out.Reset()
	r.renderVacuumResults(0, 0, "", 0)
	if strings.Contains(out.String(), "NaN") || !strings.Contains(out.String(), "Reclaimed: 0 B") {
		t.Errorf("zero-size results output unexpected:\n%s", out.String())
	}
}

func TestVacuumWithProgressCleanup(t *testing.T) {
	t.Run("canceled context leaves no temp file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.db")
		db := openTestDB(t, path)
		makeCurrentFixture(t, db)
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatalf("db.Conn: %v", err)
		}
		defer conn.Close()

		if err := os.WriteFile(path+"-vacuum", []byte("stale"), 0o600); err != nil {
			t.Fatalf("write stale temp: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out bytes.Buffer
		if err := vacuumWithProgress(ctx, conn, path, &out); err == nil {
			t.Fatal("vacuumWithProgress with canceled context returned nil error")
		}
		if _, err := os.Stat(path + "-vacuum"); !os.IsNotExist(err) {
			t.Errorf("vacuum temp file remains after failure (stat err=%v)", err)
		}
	})

	t.Run("stale non-empty directory temp path errors", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatalf("db.Conn: %v", err)
		}
		defer conn.Close()

		tempPath := path + "-vacuum"
		if err := os.Mkdir(tempPath, 0o755); err != nil {
			t.Fatalf("mkdir temp path: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tempPath, "child"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write temp child: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tempPath) })

		err = vacuumWithProgress(context.Background(), conn, path, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "remove stale vacuum temp file") {
			t.Errorf("err = %v, want stale temp removal error", err)
		}
	})
}

func TestWithRWConnErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	called := false
	err := withRWConn(context.Background(), missing, func(*sql.Conn) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("withRWConn on missing path returned nil error")
	}
	if called {
		t.Errorf("callback ran despite missing database")
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Errorf("withRWConn created missing database (stat err=%v)", statErr)
	}

	path := filepath.Join(t.TempDir(), "ok.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	sentinel := errors.New("callback failure")
	err = withRWConn(context.Background(), path, func(*sql.Conn) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Errorf("withRWConn callback error = %v, want sentinel", err)
	}
}

func TestTypedErrorSentinelsAndExitMapping(t *testing.T) {
	sentinels := []struct {
		name string
		kind error
	}{
		{"opencode running", ErrOpenCodeRunning},
		{"database busy", ErrDatabaseBusy},
		{"check unavailable", ErrCheckUnavailable},
		{"integrity failed", ErrIntegrityFailed},
		{"backup failed", ErrBackupFailed},
		{"disk space", ErrDiskSpace},
		{"database not found", ErrDatabaseNotFound},
		{"database access", ErrDatabaseAccess},
		{"database read", ErrDatabaseRead},
		{"checkpoint failed", ErrCheckpointFailed},
		{"vacuum failed", ErrVacuumFailed},
		{"lock failed", ErrLockFailed},
	}
	for _, tt := range sentinels {
		t.Run(tt.name, func(t *testing.T) {
			err := &RunError{Kind: tt.kind, Message: "boom"}
			if !errors.Is(err, tt.kind) {
				t.Errorf("errors.Is(%v, %v) = false, want true", err, tt.kind)
			}
			var runErr *RunError
			if !errors.As(err, &runErr) || runErr != err {
				t.Errorf("errors.As failed to recover *RunError")
			}
			if got := exitCodeForError(err); got != exitFailure {
				t.Errorf("exitCodeForError = %d, want %d", got, exitFailure)
			}
		})
	}

	cause := errors.New("sqlite I/O error")
	err := &RunError{Kind: ErrDatabaseRead, Err: fmt.Errorf("read rows: %w", cause)}
	if !errors.Is(err, cause) {
		t.Errorf("wrapped underlying error is not reachable via errors.Is")
	}
	if exitCodeForError(nil) != exitSuccess {
		t.Errorf("exitCodeForError(nil) != %d", exitSuccess)
	}
}

func TestTypedVacuumFailuresPreserveMessagesAndExitCodes(t *testing.T) {
	legacyDB := func(t *testing.T) (dir, path string) {
		t.Helper()
		dir = t.TempDir()
		path = filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()
		return dir, path
	}

	assertTypedExit := func(t *testing.T, run func() int, err error, kind error, errOut *bytes.Buffer) {
		t.Helper()
		if !errors.Is(err, kind) {
			t.Fatalf("error = %v, want errors.Is(%v)", err, kind)
		}
		var runErr *RunError
		if !errors.As(err, &runErr) {
			t.Fatalf("error %T does not wrap *RunError", err)
		}
		if code := exitCodeForError(err); code != exitFailure {
			t.Errorf("mapped exit code = %d, want %d", code, exitFailure)
		}
		if code := run(); code != exitFailure {
			t.Errorf("Run exit code = %d, want %d", code, exitFailure)
		}
		if errOut != nil && errOut.Len() == 0 {
			t.Errorf("stderr is empty, want preserved failure message")
		}
	}

	t.Run("opencode running", func(t *testing.T) {
		_, path := legacyDB(t)
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
			return []string{"4242", "99"}, nil
		})
		err := r.runVacuum(context.Background(), vacuumOptions{path: path, force: true})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		}, err, ErrOpenCodeRunning, errOut)
		var runErr *RunError
		errors.As(err, &runErr)
		if runErr.Path != path || strings.Join(runErr.PIDs, ",") != "4242,99" {
			t.Errorf("RunError context = %+v, want path and PIDs", runErr)
		}
		if !strings.Contains(errOut.String(), "OpenCode is running") {
			t.Errorf("stderr = %q, want existing running message", errOut.String())
		}
	})

	t.Run("database busy", func(t *testing.T) {
		_, path := legacyDB(t)
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{"12", "34"}})
		r.ensureDefaults()
		err := r.runVacuum(context.Background(), vacuumOptions{path: path, force: true})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		}, err, ErrDatabaseBusy, errOut)
		var runErr *RunError
		errors.As(err, &runErr)
		if runErr.Path != path || strings.Join(runErr.PIDs, ",") != "12,34" {
			t.Errorf("RunError context = %+v, want path and PIDs", runErr)
		}
		if !strings.Contains(errOut.String(), "Database is in use by PID(s): 12, 34.") {
			t.Errorf("stderr = %q, want busy message", errOut.String())
		}
	})

	t.Run("process check unavailable wraps checker error", func(t *testing.T) {
		_, path := legacyDB(t)
		cause := errors.New("pgrep exploded")
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
			return nil, cause
		})
		err := r.runVacuum(context.Background(), vacuumOptions{path: path, force: true})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		}, err, ErrCheckUnavailable, errOut)
		var runErr *RunError
		errors.As(err, &runErr)
		if runErr.Tool != "pgrep" || !errors.Is(err, cause) {
			t.Errorf("RunError = %+v, errors.Is(cause)=%v, want pgrep tool and wrapped cause", runErr, errors.Is(err, cause))
		}
		if !strings.Contains(errOut.String(), "pgrep exploded") {
			t.Errorf("stderr = %q, want wrapped cause message", errOut.String())
		}
	})

	t.Run("backup failure wraps underlying OS error", func(t *testing.T) {
		_, path := legacyDB(t)
		backupPath := path + ".backup.2026-07-22T123045"
		if err := os.Mkdir(backupPath, 0o755); err != nil {
			t.Fatalf("mkdir at backup path: %v", err)
		}
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		err := r.runVacuum(context.Background(), vacuumOptions{path: path, force: true})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
		}, err, ErrBackupFailed, errOut)
		var runErr *RunError
		errors.As(err, &runErr)
		var pathErr *os.PathError
		if runErr.Path != backupPath || !errors.As(err, &pathErr) {
			t.Errorf("RunError = %+v, underlying PathError reachable=%v, want backup path and wrapped OS error", runErr, errors.As(err, &pathErr))
		}
		if !strings.Contains(errOut.String(), "Failed to create backup") {
			t.Errorf("stderr = %q, want backup failure message", errOut.String())
		}
	})

	t.Run("missing database preserves os.ErrNotExist", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		err := r.runVacuum(context.Background(), vacuumOptions{path: missing, force: true})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"vacuum", "--path", missing, "--force"})
		}, err, ErrDatabaseNotFound, errOut)
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("error = %v, want errors.Is(os.ErrNotExist)", err)
		}
		if !strings.Contains(errOut.String(), "Database not found") {
			t.Errorf("stderr = %q, want missing database message", errOut.String())
		}
	})

	t.Run("disk full is classified under backup failure", func(t *testing.T) {
		inner := diskFullError("/tmp/test.db.backup.x", &os.PathError{Op: "write", Path: "/tmp/test.db.backup.x", Err: syscall.ENOSPC})
		if !errors.Is(inner, ErrDiskSpace) || !errors.Is(inner, syscall.ENOSPC) {
			t.Fatalf("diskFullError = %v, want ErrDiskSpace wrapping ENOSPC", inner)
		}
		outer := &RunError{Kind: ErrBackupFailed, Err: inner, Message: "Failed to create backup"}
		if !errors.Is(outer, ErrBackupFailed) || !errors.Is(outer, ErrDiskSpace) {
			t.Errorf("outer backup error = %v, want both ErrBackupFailed and ErrDiskSpace", outer)
		}
	})

	t.Run("analyze missing database uses typed error", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		err := r.runAnalyze(context.Background(), analyzeOptions{path: missing})
		assertTypedExit(t, func() int {
			return r.Run(context.Background(), []string{"analyze", "--path", missing})
		}, err, ErrDatabaseNotFound, errOut)
	})

	t.Run("corrupt database is typed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "corrupt.db")
		if err := os.WriteFile(path, []byte("not a sqlite database"), 0o600); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.ensureDefaults()
		err := r.runVacuum(context.Background(), vacuumOptions{path: path, force: true})
		if !errors.Is(err, ErrDatabaseRead) && !errors.Is(err, ErrCheckpointFailed) && !errors.Is(err, ErrIntegrityFailed) {
			t.Fatalf("corrupt db error = %v, want typed read/checkpoint/integrity failure", err)
		}
		if code := exitCodeForError(err); code != exitFailure {
			t.Errorf("mapped exit code = %d, want %d", code, exitFailure)
		}
		if code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"}); code != exitFailure {
			t.Errorf("Run exit code = %d, want %d", code, exitFailure)
		}
		if errOut.Len() == 0 {
			t.Errorf("stderr is empty, want preserved failure message")
		}
	})
}
