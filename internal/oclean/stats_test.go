package oclean

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testDBName(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ReplaceAll(name, "?", "_")
	}
	return name
}

func openTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn, err := fileDSN(path)
	if err != nil {
		t.Fatalf("build test DSN: %v", err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func execScript(t *testing.T, db *sql.DB, script string) {
	t.Helper()
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("exec script: %v\n%s", err, script)
	}
}

func makeLegacyFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	execScript(t, db, `
		CREATE TABLE session(id TEXT PRIMARY KEY, time_created INTEGER);
		CREATE TABLE message(id TEXT, session_id TEXT, data TEXT);
		CREATE TABLE part(data TEXT);
		INSERT INTO session VALUES ('shared', 1000);
		INSERT INTO message VALUES ('old', 'shared', '{"time":{"created":1000}}');
		INSERT INTO part VALUES ('old part');
	`)
}

func makeCurrentFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT PRIMARY KEY, parent_id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
		INSERT INTO session_v2 VALUES ('shared', NULL, 1000);
		INSERT INTO session_message VALUES ('m1', 'shared', 1000, 'abcd');
		INSERT INTO session_message VALUES ('m2', 'child', 2000, '你好');
		INSERT INTO session_part VALUES ('m2', 0, '中文');
		INSERT INTO session_part VALUES ('m2', 1, '!');
	`)
	nowMs := time.Now().UnixMilli()
	if _, err := db.Exec("INSERT INTO session_v2 VALUES ('child', 'shared', ?)", nowMs); err != nil {
		t.Fatalf("insert child session: %v", err)
	}
}

func TestStatsLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)

	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Generation != "1.x" {
		t.Errorf("Generation = %q, want 1.x", stats.Generation)
	}
	if got := stats.Rows["session"]; got != 1 {
		t.Errorf("session rows = %d, want 1", got)
	}
	if got := stats.Rows["part"]; got != 1 {
		t.Errorf("part rows = %d, want 1", got)
	}
	if len(stats.LargestMessages) == 0 || stats.LargestMessages[0].Created != "1970-01-01 00:00:01" {
		t.Errorf("LargestMessages = %+v, want first created 1970-01-01 00:00:01", stats.LargestMessages)
	}
	if warn.Len() != 0 {
		t.Errorf("unexpected warnings: %q", warn.String())
	}
}

func TestStatsCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)

	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("unexpected warnings: %q", warn.String())
	}
	if stats.Generation != "2.x" {
		t.Fatalf("Generation = %q, want 2.x", stats.Generation)
	}
	wantAge := []SessionAgeBucket{{Bucket: "0–7 days", Count: 1}, {Bucket: "90+ days", Count: 1}}
	if len(stats.SessionAge) != len(wantAge) || stats.SessionAge[0] != wantAge[0] || stats.SessionAge[1] != wantAge[1] {
		t.Errorf("SessionAge = %+v, want %+v", stats.SessionAge, wantAge)
	}
	if stats.SessionOldest != "1970-01-01 00:00:01" {
		t.Errorf("SessionOldest = %q, want 1970-01-01 00:00:01", stats.SessionOldest)
	}
	if !(stats.SessionNewest > stats.SessionOldest) {
		t.Errorf("SessionNewest %q <= SessionOldest %q", stats.SessionNewest, stats.SessionOldest)
	}
	msg := stats.Payloads["message"]
	if msg.DataTotal != 10 || msg.DataAvg != 5 || msg.DataMax != 6 {
		t.Errorf("message payload = %+v, want total=10 avg=5 max=6", msg)
	}
	if part := stats.Payloads["part"]; part.DataTotal != 7 {
		t.Errorf("part payload total = %d, want 7", part.DataTotal)
	}
	wantMsg := MessageStat{ID: "m2", SessionID: "child", Size: 6, Created: "1970-01-01 00:00:02"}
	if len(stats.LargestMessages) == 0 || stats.LargestMessages[0] != wantMsg {
		t.Errorf("largest message = %+v, want %+v", stats.LargestMessages, wantMsg)
	}
}

func TestStatsUpgradedOnlyCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	makeCurrentFixture(t, db)

	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Generation != "2.x" {
		t.Fatalf("Generation = %q, want 2.x", stats.Generation)
	}
	if got := stats.Rows["session"]; got != 2 {
		t.Errorf("session rows = %d, want 2", got)
	}
	if got := stats.Rows["message"]; got != 2 {
		t.Errorf("message rows = %d, want 2", got)
	}
	if got := stats.Rows["part"]; got != 2 {
		t.Errorf("part rows = %d, want 2", got)
	}
	for _, m := range stats.LargestMessages {
		if m.ID == "old" {
			t.Errorf("legacy message leaked into 2.x report: %+v", m)
		}
	}
}

func TestStatsEmptyCurrentDoesNotReviveLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(data TEXT);
	`)

	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if got := stats.Rows["session"]; got != 0 {
		t.Errorf("session rows = %d, want 0", got)
	}
	if got := stats.Payloads["message"].DataAvg; got != 0 {
		t.Errorf("message avg = %d, want 0", got)
	}
	if len(stats.LargestMessages) != 0 {
		t.Errorf("LargestMessages = %+v, want empty", stats.LargestMessages)
	}
}

func TestStatsPartialUpgradeNeverMixesLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `CREATE TABLE session_v2(id TEXT, time_created INTEGER)`)

	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if !strings.Contains(warn.String(), "missing 2.x table 'session_message'") {
		t.Errorf("warnings = %q, want missing session_message warning", warn.String())
	}
	if _, ok := stats.Rows["message"]; ok {
		t.Errorf("legacy message count leaked into partial 2.x stats: %+v", stats.Rows)
	}
	if len(stats.LargestMessages) != 0 {
		t.Errorf("LargestMessages = %+v, want empty", stats.LargestMessages)
	}
	table, mapped := stats.TableName("message")
	if table != "session_message" || !mapped {
		t.Errorf("TableName(message) = (%q, %v), want (session_message, true)", table, mapped)
	}
}

func TestStatsWALCommittedOnly(t *testing.T) {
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
		t.Fatalf("get writer conn: %v", err)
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
	var warn bytes.Buffer
	stats, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if got := stats.Rows["session"]; got != 2 {
		t.Errorf("session rows = %d, want 2 (uncommitted row must not be visible)", got)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("database file bytes changed during read-only analysis")
	}

	// The writer transaction must still be open and pending row not committed.
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatalf("rollback writer tx: %v", err)
	}
	stats2, err := CollectStats(context.Background(), path, &warn)
	if err != nil {
		t.Fatalf("CollectStats after rollback: %v", err)
	}
	if got := stats2.Rows["session"]; got != 2 {
		t.Errorf("session rows after rollback = %d, want 2", got)
	}
}

func TestStatsMissingDatabaseNotCreated(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	_, err := CollectStats(context.Background(), missing, nil)
	if err == nil {
		t.Fatal("CollectStats on missing database returned nil error")
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("missing database was created (stat err=%v)", statErr)
	}
}
