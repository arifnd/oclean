package oclean

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type stubChecker struct {
	pids  []string
	calls []string
}

func (s *stubChecker) Check(_ context.Context, dbPath string) ([]string, error) {
	s.calls = append(s.calls, dbPath)
	return s.pids, nil
}

func noOpenCodeRunning(context.Context) ([]string, error) {
	return []string{}, nil
}

func newTestRunner(in string, checker ProcessChecker) (*Runner, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	r := &Runner{
		Out:             &out,
		Err:             &errOut,
		In:              strings.NewReader(in),
		Color:           false,
		Now:             func() time.Time { return time.Date(2026, 7, 22, 12, 30, 45, 0, time.Local) },
		ProcessChecker:  checker,
		OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
	}
	return r, &out, &errOut
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// snapshotDatabase returns a deterministic logical snapshot of schema and rows.
func snapshotDatabase(t *testing.T, path string) string {
	t.Helper()
	dsn, err := fileDSN(path)
	if err != nil {
		t.Fatalf("file DSN: %v", err)
	}
	db, err := sql.Open("sqlite", dsn+"?mode=ro")
	if err != nil {
		t.Fatalf("open snapshot db: %v", err)
	}
	defer db.Close()

	schemaRows, err := db.Query("SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name")
	if err != nil {
		t.Fatalf("query schema: %v", err)
	}
	var lines []string
	var tables []string
	for schemaRows.Next() {
		var typ, name, sqlText string
		if err := schemaRows.Scan(&typ, &name, &sqlText); err != nil {
			t.Fatalf("scan schema: %v", err)
		}
		lines = append(lines, fmt.Sprintf("SCHEMA|%s|%s|%s", typ, name, sqlText))
		if typ == "table" {
			tables = append(tables, name)
		}
	}
	if err := schemaRows.Err(); err != nil {
		t.Fatalf("schema rows: %v", err)
	}
	schemaRows.Close()
	sort.Strings(tables)

	for _, table := range tables {
		rows, err := db.Query(fmt.Sprintf("SELECT * FROM %q", table))
		if err != nil {
			t.Fatalf("query table %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns for %s: %v", table, err)
		}
		var rowLines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			parts := make([]string, len(vals))
			for i, v := range vals {
				parts[i] = fmt.Sprintf("%v", v)
			}
			rowLines = append(rowLines, strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows %s: %v", table, err)
		}
		rows.Close()
		sort.Strings(rowLines)
		for _, line := range rowLines {
			lines = append(lines, fmt.Sprintf("ROW|%s|%s", table, line))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestVacuumRefusesBusyDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	checker := &stubChecker{pids: []string{"123"}}
	r, _, errOut := newTestRunner("", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "Database is in use by PID(s): 123") ||
		!strings.Contains(errOut.String(), "opencode service stop") {
		t.Errorf("stderr = %q, want busy message and service stop hint", errOut.String())
	}
	if len(checker.calls) != 1 || checker.calls[0] != path {
		t.Errorf("checker calls = %v, want [%s]", checker.calls, path)
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
}

func TestVacuumPreservesHistoriesAndBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	makeCurrentFixture(t, db)
	_ = db.Close()
	before := snapshotDatabase(t, path)

	checker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "auto_vacuum set to INCREMENTAL") {
		t.Errorf("output missing auto_vacuum message:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "journal_mode = wal") {
		t.Errorf("output missing journal_mode = wal:\n%s", out.String())
	}

	backups, err := filepath.Glob(filepath.Join(dir, "*.backup.*"))
	if err != nil {
		t.Fatalf("glob backup: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one", backups)
	}
	if snap := snapshotDatabase(t, backups[0]); snap != before {
		t.Errorf("backup logical content differs from original")
	}
	if snap := snapshotDatabase(t, path); snap != before {
		t.Errorf("vacuumed database logical content differs from original")
	}

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats after vacuum: %v", err)
	}
	if stats.AutoVacuum != 2 {
		t.Errorf("auto_vacuum = %d, want 2", stats.AutoVacuum)
	}
	if stats.JournalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", stats.JournalMode)
	}
	if stats.Generation != "2.x" || stats.Rows["session"] != 2 || stats.Rows["message"] != 2 || stats.Rows["part"] != 2 {
		t.Errorf("unexpected post-vacuum stats: generation=%s rows=%v", stats.Generation, stats.Rows)
	}
	if _, err := os.Stat(path + "-vacuum"); !os.IsNotExist(err) {
		t.Errorf("vacuum temp file was not cleaned up")
	}
}

func TestVacuumNoBackupSkipsBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)
	_ = db.Close()

	checker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--no-backup", "--min-shrink-percent=0"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Skipping backup (--no-backup)") {
		t.Errorf("output missing skip-backup message:\n%s", out.String())
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "*.backup.*"))
	if len(backups) != 0 {
		t.Errorf("backups = %v, want none with --no-backup", backups)
	}
	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats after vacuum: %v", err)
	}
	if stats.AutoVacuum != 2 || stats.JournalMode != "wal" {
		t.Errorf("auto_vacuum=%d journal_mode=%q, want 2/wal", stats.AutoVacuum, stats.JournalMode)
	}
}

func TestVacuumCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	checker := &stubChecker{pids: []string{}}
	r, out, _ := newTestRunner("n\n", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--min-shrink-percent=0"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 for cancelled confirmation", code)
	}
	if !strings.Contains(out.String(), "Cancelled.") {
		t.Errorf("output missing cancellation message:\n%s", out.String())
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.AutoVacuum != 0 {
		t.Errorf("auto_vacuum changed after cancellation: %d", stats.AutoVacuum)
	}
}

func TestVacuumSkipFuserBehavior(t *testing.T) {
	t.Run("refuses when fuser unavailable", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()

		checker := &stubChecker{pids: nil}
		r, _, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "fuser is not installed") {
			t.Errorf("stderr missing fuser guidance: %q", errOut.String())
		}
		if names := readDirNames(t, dir); len(names) != 1 {
			t.Errorf("unexpected files after refusal: %v", names)
		}
	})

	t.Run("proceeds with skip-fuser", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeCurrentFixture(t, db)
		_ = db.Close()

		checker := &stubChecker{pids: nil}
		r, out, errOut := newTestRunner("", checker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--skip-fuser", "--min-shrink-percent=0", "--no-backup"})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut.String())
		}
		if !strings.Contains(out.String(), "Proceeding because --skip-fuser was given") {
			t.Errorf("output missing skip-fuser notice:\n%s", out.String())
		}
		for _, name := range readDirNames(t, dir) {
			if strings.Contains(name, "oclean-stage") || strings.HasSuffix(name, "-vacuum") {
				t.Errorf("unexpected leftover artifact %q in %v", name, readDirNames(t, dir))
			}
		}
	})
}
