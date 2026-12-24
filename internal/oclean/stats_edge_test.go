package oclean

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStatsAllTablesAndPayloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "all-tables.db")
	db := openTestDB(t, path)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT PRIMARY KEY, parent_id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
		CREATE TABLE event(id TEXT, data TEXT);
		CREATE TABLE event_sequence(seq INTEGER);
		CREATE TABLE project(id TEXT);
		CREATE TABLE todo(id TEXT);
		CREATE TABLE workspace(id TEXT);
		INSERT INTO session_v2 VALUES ('s1', NULL, 1000);
		INSERT INTO session_v2 VALUES ('s2', 's1', 2000);
		INSERT INTO session_message VALUES ('m1', 's1', 1000, 'abcd');
		INSERT INTO session_message VALUES ('m2', 's2', 2000, '你好');
		INSERT INTO session_part VALUES ('m2', 0, '中文');
		INSERT INTO session_part VALUES ('m2', 1, '!');
		INSERT INTO event VALUES ('e1', 'hello');
		INSERT INTO event VALUES ('e2', '世界');
		INSERT INTO event_sequence VALUES (1);
		INSERT INTO event_sequence VALUES (2);
		INSERT INTO project VALUES ('p1');
		INSERT INTO project VALUES ('p2');
		INSERT INTO project VALUES ('p3');
		INSERT INTO todo VALUES ('t1');
		INSERT INTO workspace VALUES ('w1');
		INSERT INTO workspace VALUES ('w2');
	`)
	_ = db.Close()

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
	wantRows := map[string]int64{
		"session":        2,
		"event_sequence": 2,
		"project":        3,
		"message":        2,
		"part":           2,
		"event":          2,
		"todo":           1,
		"workspace":      2,
	}
	for key, want := range wantRows {
		if got := stats.Rows[key]; got != want {
			t.Errorf("Rows[%q] = %d, want %d", key, got, want)
		}
	}
	if got := stats.Payloads["event"]; got.DataRows != 2 || got.DataTotal != 11 || got.DataAvg != 5 || got.DataMax != 6 {
		t.Errorf("event payload = %+v, want rows=2 total=11 avg=5 max=6", got)
	}
	if got := stats.Payloads["message"]; got.DataTotal != 10 || got.DataAvg != 5 || got.DataMax != 6 {
		t.Errorf("message payload = %+v, want total=10 avg=5 max=6", got)
	}
	if got := stats.Payloads["part"]; got.DataTotal != 7 || got.DataAvg != 3 || got.DataMax != 6 {
		t.Errorf("part payload = %+v, want total=7 avg=3 max=6", got)
	}

	if table, mapped := stats.TableName("event"); table != "event" || mapped {
		t.Errorf("TableName(event) = (%q, %v), want (event, false)", table, mapped)
	}
	if table, mapped := stats.TableName("todo"); table != "todo" || mapped {
		t.Errorf("TableName(todo) = (%q, %v), want (todo, false)", table, mapped)
	}
	if table, mapped := stats.TableName("session"); table != "session_v2" || !mapped {
		t.Errorf("TableName(session) = (%q, %v), want (session_v2, true)", table, mapped)
	}
}

func TestStatsFreelistAccounting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "freelist.db")
	db := openTestDB(t, path)
	execScript(t, db, `CREATE TABLE bloat(data BLOB);`)
	for i := 0; i < 10; i++ {
		if _, err := db.Exec(`INSERT INTO bloat(data) VALUES (zeroblob(200000))`); err != nil {
			t.Fatalf("insert bloat: %v", err)
		}
	}
	execScript(t, db, `DELETE FROM bloat;`)
	_ = db.Close()

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.PageSize <= 0 || stats.PageCount <= 0 {
		t.Fatalf("invalid page stats: size=%d count=%d", stats.PageSize, stats.PageCount)
	}
	if stats.FreelistCount <= 0 {
		t.Fatalf("FreelistCount = %d, want > 0 after deleting bloat", stats.FreelistCount)
	}
	if want := stats.FreelistCount * stats.PageSize; stats.FreelistBytes != want {
		t.Errorf("FreelistBytes = %d, want %d", stats.FreelistBytes, want)
	}
	if want := stats.PageCount * stats.PageSize; stats.TotalBytes != want {
		t.Errorf("TotalBytes = %d, want %d", stats.TotalBytes, want)
	}
	if want := (stats.PageCount - stats.FreelistCount) * stats.PageSize; stats.LiveBytes != want {
		t.Errorf("LiveBytes = %d, want %d", stats.LiveBytes, want)
	}
	if stats.LiveBytes+stats.FreelistBytes != stats.TotalBytes {
		t.Errorf("live %d + freelist %d != total %d", stats.LiveBytes, stats.FreelistBytes, stats.TotalBytes)
	}
	wantPct := float64(stats.FreelistCount) / float64(stats.PageCount) * 100
	if diff := stats.FreelistPct - wantPct; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("FreelistPct = %v, want %v", stats.FreelistPct, wantPct)
	}
	if stats.FileSize <= 0 {
		t.Errorf("FileSize = %d, want > 0", stats.FileSize)
	}
}

func TestStatsAgeBucketsAndNullTimestamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ages.db")
	db := openTestDB(t, path)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT PRIMARY KEY, parent_id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
	`)
	now := time.Now().UTC()
	insertSession := func(id string, age time.Duration) {
		t.Helper()
		ts := now.Add(-age).UnixMilli()
		if _, err := db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?)`, id, ts); err != nil {
			t.Fatalf("insert session %s: %v", id, err)
		}
	}
	insertSession("recent", 24*time.Hour)
	insertSession("week", 10*24*time.Hour)
	insertSession("month", 45*24*time.Hour)
	insertSession("two-months", 75*24*time.Hour)
	insertSession("old", 200*24*time.Hour)
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES ('unknown', NULL, NULL)`); err != nil {
		t.Fatalf("insert null-time session: %v", err)
	}
	_ = db.Close()

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	want := []SessionAgeBucket{
		{Bucket: "0–7 days", Count: 1},
		{Bucket: "7–30 days", Count: 1},
		{Bucket: "30–60 days", Count: 1},
		{Bucket: "60–90 days", Count: 1},
		{Bucket: "90+ days", Count: 1},
	}
	if len(stats.SessionAge) != len(want) {
		t.Fatalf("SessionAge = %+v, want %+v", stats.SessionAge, want)
	}
	for i := range want {
		if stats.SessionAge[i] != want[i] {
			t.Errorf("SessionAge[%d] = %+v, want %+v", i, stats.SessionAge[i], want[i])
		}
	}
	if stats.Rows["session"] != 6 {
		t.Errorf("session rows = %d, want 6 (including NULL time)", stats.Rows["session"])
	}
	if stats.SessionOldest == "?" || stats.SessionNewest == "?" {
		t.Errorf("oldest/newest = %q/%q, want dates", stats.SessionOldest, stats.SessionNewest)
	}
	if !(stats.SessionNewest > stats.SessionOldest) {
		t.Errorf("newest %q not after oldest %q", stats.SessionNewest, stats.SessionOldest)
	}
}

func TestStatsEmptySessionDates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-dates.db")
	db := openTestDB(t, path)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT PRIMARY KEY, parent_id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
		INSERT INTO session_v2 VALUES ('s1', NULL, NULL);
	`)
	_ = db.Close()

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if len(stats.SessionAge) != 0 {
		t.Errorf("SessionAge = %+v, want empty", stats.SessionAge)
	}
	if stats.SessionOldest != "?" || stats.SessionNewest != "?" {
		t.Errorf("oldest/newest = %q/%q, want ?/?", stats.SessionOldest, stats.SessionNewest)
	}
}

func TestStatsJSONCreatedFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "json-dates.db")
	db := openTestDB(t, path)
	execScript(t, db, `
		CREATE TABLE session(id TEXT PRIMARY KEY, time_created INTEGER);
		CREATE TABLE message(id TEXT, session_id TEXT, data TEXT);
		CREATE TABLE part(data TEXT);
		INSERT INTO session VALUES ('s', 1000);
		INSERT INTO message VALUES ('m1', 's', '{"time":{"created":2000}}');
		INSERT INTO message VALUES ('m2', 's', 'not json');
		INSERT INTO message VALUES ('m3', 's', '{"time":{}}');
		INSERT INTO message VALUES ('m4', 's', '{"time":{"created":1000}}');
		INSERT INTO part VALUES ('p');
	`)
	_ = db.Close()

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.Generation != "1.x" {
		t.Fatalf("Generation = %q, want 1.x", stats.Generation)
	}
	if len(stats.LargestMessages) != 4 {
		t.Fatalf("LargestMessages = %+v, want 4 rows", stats.LargestMessages)
	}
	if stats.LargestMessages[0].ID != "m1" || stats.LargestMessages[0].Created != "1970-01-01 00:00:02" {
		t.Errorf("LargestMessages[0] = %+v, want m1 created at 2s", stats.LargestMessages[0])
	}
	byID := make(map[string]MessageStat)
	for _, m := range stats.LargestMessages {
		byID[m.ID] = m
	}
	if got := byID["m2"]; got.Created != "" {
		t.Errorf("m2 created = %q, want empty for invalid JSON", got.Created)
	}
	if got := byID["m3"]; got.Created != "" {
		t.Errorf("m3 created = %q, want empty for missing time.created", got.Created)
	}
	if got := byID["m4"]; got.Created != "1970-01-01 00:00:01" {
		t.Errorf("m4 created = %q, want 1970-01-01 00:00:01", got.Created)
	}
}

func TestStatsLargestOrderingLimitAndNullSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "largest.db")
	db := openTestDB(t, path)
	execScript(t, db, `
		CREATE TABLE session(id TEXT PRIMARY KEY, time_created INTEGER);
		CREATE TABLE message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE part(data TEXT);
		INSERT INTO session VALUES ('s1', 1000);
		INSERT INTO message VALUES ('z', 's1', 1000, '0123456789');
		INSERT INTO message VALUES ('a', NULL, 1000, '1234');
		INSERT INTO message VALUES ('b', 's1', 1000, '1234');
		INSERT INTO message VALUES ('c', 's1', 1000, '1234');
		INSERT INTO message VALUES ('d', 's1', 1000, '1234');
		INSERT INTO message VALUES ('e', 's1', 1000, '1234');
		INSERT INTO message VALUES ('f', 's1', 1000, '1234');
		INSERT INTO part VALUES ('p');
	`)
	_ = db.Close()

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if len(stats.LargestMessages) != 5 {
		t.Fatalf("LargestMessages has %d rows, want 5", len(stats.LargestMessages))
	}
	wantIDs := []string{"z", "a", "b", "c", "d"}
	for i, want := range wantIDs {
		if got := stats.LargestMessages[i].ID; got != want {
			t.Errorf("LargestMessages[%d].ID = %q, want %q", i, got, want)
		}
	}
	if stats.LargestMessages[0].Size != 10 {
		t.Errorf("largest size = %d, want 10", stats.LargestMessages[0].Size)
	}
	if stats.LargestMessages[1].SessionID != "" {
		t.Errorf("NULL session_id scanned as %q, want empty", stats.LargestMessages[1].SessionID)
	}
	if stats.LargestMessages[2].SessionID != "s1" {
		t.Errorf("session id = %q, want s1", stats.LargestMessages[2].SessionID)
	}
}

func TestStatsWarningPaths(t *testing.T) {
	t.Run("missing 2.x part table", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing-part.db")
		db := openTestDB(t, path)
		execScript(t, db, `
			CREATE TABLE session_v2(id TEXT PRIMARY KEY, time_created INTEGER);
			CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		`)
		_ = db.Close()

		var warn bytes.Buffer
		stats, err := CollectStats(context.Background(), path, &warn)
		if err != nil {
			t.Fatalf("CollectStats: %v", err)
		}
		if !strings.Contains(warn.String(), "missing 2.x table 'session_part'") {
			t.Errorf("warnings = %q, want missing session_part", warn.String())
		}
		if _, ok := stats.Rows["part"]; ok {
			t.Errorf("part row count unexpectedly present: %v", stats.Rows)
		}
	})

	t.Run("malformed payload table", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "malformed-message.db")
		db := openTestDB(t, path)
		execScript(t, db, `
			CREATE TABLE session_v2(id TEXT PRIMARY KEY, time_created INTEGER);
			CREATE TABLE session_message(id TEXT);
			CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
		`)
		_ = db.Close()

		var warn bytes.Buffer
		stats, err := CollectStats(context.Background(), path, &warn)
		if err != nil {
			t.Fatalf("CollectStats: %v", err)
		}
		warnings := warn.String()
		if !strings.Contains(warnings, "could not read 'session_message' statistics") {
			t.Errorf("warnings = %q, want payload read warning", warnings)
		}
		if !strings.Contains(warnings, "largest messages unavailable") {
			t.Errorf("warnings = %q, want largest messages warning", warnings)
		}
		if _, ok := stats.Rows["message"]; ok {
			t.Errorf("message row count should be absent after query failure: %v", stats.Rows)
		}
		if len(stats.LargestMessages) != 0 {
			t.Errorf("LargestMessages = %+v, want empty", stats.LargestMessages)
		}
	})

	t.Run("session table without time_created", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "no-session-time.db")
		db := openTestDB(t, path)
		execScript(t, db, `
			CREATE TABLE session_v2(id TEXT PRIMARY KEY);
			CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
			CREATE TABLE session_part(message_id TEXT, ordinal INTEGER, data TEXT);
		`)
		_ = db.Close()

		var warn bytes.Buffer
		stats, err := CollectStats(context.Background(), path, &warn)
		if err != nil {
			t.Fatalf("CollectStats: %v", err)
		}
		if !strings.Contains(warn.String(), "session dates unavailable") {
			t.Errorf("warnings = %q, want session dates warning", warn.String())
		}
		if len(stats.SessionAge) != 0 {
			t.Errorf("SessionAge = %+v, want empty", stats.SessionAge)
		}
		if stats.SessionOldest != "?" || stats.SessionNewest != "?" {
			t.Errorf("oldest/newest = %q/%q, want ?/?", stats.SessionOldest, stats.SessionNewest)
		}
	})
}

func TestStatsMissingAndCanceledErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	_, err := CollectStats(context.Background(), missing, nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database error = %v, want wrapped os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("missing database was created (stat err=%v)", statErr)
	}

	path := filepath.Join(t.TempDir(), "cancel.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = CollectStats(ctx, path, nil)
	if err == nil {
		t.Fatal("CollectStats with canceled context returned nil error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want wrapped context.Canceled", err)
	}
}

func TestFileDSNRelativeAndAbsolute(t *testing.T) {
	dsn, err := fileDSN("relative-test.db")
	if err != nil {
		t.Fatalf("fileDSN relative: %v", err)
	}
	if !strings.HasPrefix(dsn, "file:///") || !strings.HasSuffix(dsn, "/relative-test.db") {
		t.Errorf("fileDSN(relative-test.db) = %q, want absolute file URI", dsn)
	}
	absPath := filepath.Join(t.TempDir(), testDBName("space #1?.db"))
	dsn, err = fileDSN(absPath)
	if err != nil {
		t.Fatalf("fileDSN absolute: %v", err)
	}
	if !strings.HasPrefix(dsn, "file:///") {
		t.Errorf("fileDSN(abs) = %q, want file URI", dsn)
	}
	escapedChars := []string{"%20", "%23"}
	if runtime.GOOS != "windows" {
		escapedChars = append(escapedChars, "%3F")
	}
	for _, escaped := range escapedChars {
		if !strings.Contains(dsn, escaped) {
			t.Errorf("fileDSN(abs) = %q, want escaped %s", dsn, escaped)
		}
	}
}
