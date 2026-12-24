package oclean

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRegressionLegacyTimestampAndCounts ports the legacy 1.x history fixture
// check using a disposable synthetic database.
func TestRegressionLegacyTimestampAndCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Generation != "1.x" {
		t.Errorf("Generation = %q, want 1.x", stats.Generation)
	}
	if stats.Rows["session"] != 1 {
		t.Errorf("session_rows = %d, want 1", stats.Rows["session"])
	}
	if stats.Rows["part"] != 1 {
		t.Errorf("part_rows = %d, want 1", stats.Rows["part"])
	}
	if len(stats.LargestMessages) == 0 || stats.LargestMessages[0].Created != "1970-01-01 00:00:01" {
		t.Errorf("largest message = %+v, want created 1970-01-01 00:00:01", stats.LargestMessages)
	}
}

// TestRegressionCurrentBytesDatesAndChildren covers 2.x UTF-8 byte sizes,
// session ages, child sessions, and largest-message ordering.
func TestRegressionCurrentBytesDatesAndChildren(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	wantAge := []SessionAgeBucket{{Bucket: "0–7 days", Count: 1}, {Bucket: "90+ days", Count: 1}}
	if len(stats.SessionAge) != 2 || stats.SessionAge[0] != wantAge[0] || stats.SessionAge[1] != wantAge[1] {
		t.Errorf("session_age = %+v, want %+v", stats.SessionAge, wantAge)
	}
	if stats.SessionOldest != "1970-01-01 00:00:01" {
		t.Errorf("session_oldest = %q, want 1970-01-01 00:00:01", stats.SessionOldest)
	}
	if !(stats.SessionNewest > stats.SessionOldest) {
		t.Errorf("session_newest %q <= session_oldest %q", stats.SessionNewest, stats.SessionOldest)
	}
	msg := stats.Payloads["message"]
	if msg.DataTotal != 10 || msg.DataAvg != 5 || msg.DataMax != 6 {
		t.Errorf("message payload = %+v, want total 10 avg 5 max 6", msg)
	}
	if got := stats.Payloads["part"].DataTotal; got != 7 {
		t.Errorf("part payload total = %d, want 7", got)
	}
	wantMsg := MessageStat{ID: "m2", SessionID: "child", Size: 6, Created: "1970-01-01 00:00:02"}
	if len(stats.LargestMessages) == 0 || stats.LargestMessages[0] != wantMsg {
		t.Errorf("largest message = %+v, want %+v", stats.LargestMessages, wantMsg)
	}
}

// TestRegressionUpgradedReportUsesOnlyCurrentHistory mirrors the upstream
// upgraded-database report check.
func TestRegressionUpgradedReportUsesOnlyCurrentHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	makeCurrentFixture(t, db)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want empty", errOut)
	}
	if !strings.Contains(out, "OpenCode 2.x") {
		t.Errorf("report missing OpenCode 2.x:\n%s", out)
	}
	if !regexp.MustCompile(`Total\s*:\s*2\b`).MatchString(out) {
		t.Errorf("report missing Total: 2:\n%s", out)
	}
	for _, table := range []string{"session_message", "session_part", "session_v2"} {
		if !regexp.MustCompile(regexp.QuoteMeta(table) + `\s+2\b`).MatchString(out) {
			t.Errorf("report missing %s row count 2:\n%s", table, out)
		}
	}
	if strings.Contains(out, "old ") {
		t.Errorf("report contains legacy data:\n%s", out)
	}
}

// TestRegressionEmptyCurrentHistoryDoesNotReviveLegacySessions verifies an
// empty 2.x schema does not fall back to legacy rows.
func TestRegressionEmptyCurrentHistoryDoesNotReviveLegacySessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(data TEXT);
	`)

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Rows["session"] != 0 {
		t.Errorf("session_rows = %d, want 0", stats.Rows["session"])
	}
	if stats.Payloads["message"].DataAvg != 0 {
		t.Errorf("message_data_avg = %d, want 0", stats.Payloads["message"].DataAvg)
	}
	if len(stats.LargestMessages) != 0 {
		t.Errorf("largest_messages = %+v, want empty", stats.LargestMessages)
	}
}

// TestRegressionPartialUpgradeNeverMixesLegacyMessages verifies missing 2.x
// tables warn and render N/A instead of falling back to legacy message rows.
func TestRegressionPartialUpgradeNeverMixesLegacyMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `CREATE TABLE session_v2(id TEXT, time_created INTEGER)`)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(errOut, "session_message") {
		t.Errorf("stderr = %q, want session_message warning", errOut)
	}
	if !regexp.MustCompile(`session_message\s+N/A`).MatchString(out) {
		t.Errorf("report missing session_message N/A:\n%s", out)
	}
	if strings.Contains(out, "old ") {
		t.Errorf("report contains legacy data:\n%s", out)
	}
}

// TestRegressionAnalyzeReadsOnlyCommittedWALRecords verifies analysis sees
// committed WAL data, ignores uncommitted rows, leaves bytes unchanged, and
// does not disturb the writer's open transaction.
func TestRegressionAnalyzeReadsOnlyCommittedWALRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("wal #1?.db"))
	db := openTestDB(t, path)
	db.SetMaxOpenConns(1)

	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		t.Fatalf("enable WAL: %v", err)
	}
	makeCurrentFixture(t, db)

	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("writer conn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(context.Background(), "BEGIN"); err != nil {
		t.Fatalf("begin writer tx: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), "INSERT INTO session_v2 VALUES ('pending', NULL, 2000)"); err != nil {
		t.Fatalf("insert pending session: %v", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}
	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Rows["session"] != 2 {
		t.Errorf("session_rows = %d, want 2", stats.Rows["session"])
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("database file bytes changed by read-only analysis")
	}

	var writerCount int
	if err := conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM session_v2").Scan(&writerCount); err != nil {
		t.Fatalf("query writer connection: %v", err)
	}
	if writerCount != 3 {
		t.Errorf("writer connection sees %d sessions, want 3 (transaction must still be open)", writerCount)
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatalf("rollback writer tx: %v", err)
	}
	statsAfter, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats after rollback: %v", err)
	}
	if statsAfter.Rows["session"] != 2 {
		t.Errorf("session_rows after rollback = %d, want 2", statsAfter.Rows["session"])
	}
}

// TestRegressionReadOnlyConnectionCannotCreateMissingDatabase verifies
// CollectStats errors and creates nothing for a missing path.
func TestRegressionReadOnlyConnectionCannotCreateMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	if _, err := CollectStats(context.Background(), missing, nil); err == nil {
		t.Fatal("CollectStats on missing path returned nil error")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing database was created (stat err=%v)", err)
	}
}

// TestRegressionRefuseBusyDatabase verifies a busy database refusal exits
// nonzero, calls the checker once with the path, and creates no files.
func TestRegressionRefuseBusyDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	checker := &stubChecker{pids: []string{"123"}}
	r, _, errOut := newTestRunner("", checker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, errOut.String())
	}
	if len(checker.calls) != 1 || checker.calls[0] != path {
		t.Errorf("checker calls = %v, want [%s]", checker.calls, path)
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != filepath.Base(path) {
		t.Errorf("directory contents = %v, want only %s", names, filepath.Base(path))
	}
}

// TestRegressionVacuumAndBackupPreserveBothHistories verifies a full vacuum
// with backup keeps 1.x and 2.x tables intact and enables incremental vacuum + WAL.
func TestRegressionVacuumAndBackupPreserveBothHistories(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, testDBName("history #1?.db"))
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
		t.Errorf("output missing auto_vacuum set message:\n%s", out.String())
	}

	backups, err := filepath.Glob(filepath.Join(dir, "*.backup.*"))
	if err != nil {
		t.Fatalf("glob backup: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one", backups)
	}

	for _, candidate := range []string{backups[0], path} {
		if snap := snapshotDatabase(t, candidate); snap != before {
			t.Errorf("logical content of %s differs from original", candidate)
		}
		result, err := integrityCheck(context.Background(), candidate)
		if err != nil {
			t.Fatalf("integrity check %s: %v", candidate, err)
		}
		if result != "ok" {
			t.Errorf("integrity_check(%s) = %q, want ok", candidate, result)
		}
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
}

// TestRegressionHelpIsClearAndUsesOclean ensures all help screens are
// understandable and consistently use the oclean command name.
func TestRegressionHelpIsClearAndUsesOclean(t *testing.T) {
	ctx := context.Background()
	screens := []struct {
		name string
		args []string
	}{
		{"root", []string{"--help"}},
		{"analyze", []string{"analyze", "--help"}},
		{"vacuum", []string{"vacuum", "--help"}},
	}
	for _, screen := range screens {
		t.Run(screen.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader(""), Color: false}
			if code := r.Run(ctx, screen.args); code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut.String())
			}
			text := out.String()
			for _, want := range []string{"Usage:", "Examples:", "oclean", "opencode.db", "--help"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s help missing %q:\n%s", screen.name, want, text)
				}
			}
			if strings.Contains(text, "ocdbc") {
				t.Errorf("%s help still mentions ocdbc:\n%s", screen.name, text)
			}
			if errOut.Len() != 0 {
				t.Errorf("%s help wrote to stderr: %q", screen.name, errOut.String())
			}
		})
	}

	// Root help must make the safe/unsafe distinction obvious.
	var out, errOut bytes.Buffer
	r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader(""), Color: false}
	if code := r.Run(ctx, []string{"--help"}); code != 0 {
		t.Fatalf("root help exit code = %d", code)
	}
	for _, want := range []string{"read-only", "backup", "Close OpenCode", "--no-backup", "--skip-fuser"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("root help missing clarity cue %q:\n%s", want, out.String())
		}
	}
}
