package oclean

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func runAnalyzeForTest(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader(""), Color: false}
	code := r.Run(context.Background(), append([]string{"analyze"}, args...))
	return code, out.String(), errOut.String()
}

func TestAnalyzeUpgradedReportUsesOnlyCurrentHistory(t *testing.T) {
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
		t.Fatalf("unexpected stderr: %q", errOut)
	}
	if !strings.Contains(out, "OpenCode 2.x") {
		t.Errorf("report missing OpenCode 2.x:\n%s", out)
	}
	if !regexp.MustCompile(`Total\s*:\s*2\b`).MatchString(out) {
		t.Errorf("report missing Total: 2:\n%s", out)
	}
	for _, table := range []string{"session_message", "session_part", "session_v2"} {
		re := regexp.MustCompile(regexp.QuoteMeta(table) + `\s+2\b`)
		if !re.MatchString(out) {
			t.Errorf("report missing row count for %s:\n%s", table, out)
		}
	}
	if strings.Contains(out, "old ") {
		t.Errorf("report contains legacy data:\n%s", out)
	}
	if !strings.Contains(out, "Elapsed time  : ") {
		t.Errorf("report missing elapsed time:\n%s", out)
	}
}

func TestAnalyzePartialUpgradeShowsNA(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `CREATE TABLE session_v2(id TEXT, time_created INTEGER)`)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
	}
	if !strings.Contains(errOut, "session_message") {
		t.Errorf("stderr missing session_message warning: %q", errOut)
	}
	if !regexp.MustCompile(`session_message\s+N/A`).MatchString(out) {
		t.Errorf("report missing N/A for session_message:\n%s", out)
	}
	if strings.Contains(out, "old ") {
		t.Errorf("report contains legacy data:\n%s", out)
	}
}

func TestAnalyzeEmptyHistoryOmitsLargestMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `
		CREATE TABLE session_v2(id TEXT, time_created INTEGER);
		CREATE TABLE session_message(id TEXT, session_id TEXT, time_created INTEGER, data TEXT);
		CREATE TABLE session_part(data TEXT);
	`)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
	}
	if strings.Contains(out, "Largest Messages") {
		t.Errorf("empty history should omit Largest Messages:\n%s", out)
	}
	if !strings.Contains(out, "Total         : 0") {
		t.Errorf("report should show Total: 0:\n%s", out)
	}
}

func TestAnalyzeFreelistThresholdMessages(t *testing.T) {
	base := &Stats{
		DBPath:          "/tmp/test.db",
		Generation:      "2.x",
		PageSize:        4096,
		PageCount:       100,
		FreelistCount:   25,
		FreelistPct:     25,
		FreelistBytes:   25 * 4096,
		LiveBytes:       75 * 4096,
		JournalMode:     "wal",
		SessionOldest:   "?",
		SessionNewest:   "?",
		Rows:            map[string]int64{},
		Payloads:        map[string]PayloadStats{},
		LargestMessages: []MessageStat{},
	}

	render := func(s *Stats) string {
		var out bytes.Buffer
		r := &Runner{Out: &out, Err: &bytes.Buffer{}, Color: false}
		r.renderReport(s, 125*time.Millisecond)
		return out.String()
	}

	s := *base
	out := render(&s)
	if !strings.Contains(out, "VACUUM would reclaim") || !strings.Contains(out, "Estimated result") {
		t.Errorf("high freelist report missing reclaim estimate:\n%s", out)
	}

	s = *base
	s.FreelistPct = 10
	s.FreelistCount = 10
	s.FreelistBytes = 10 * 4096
	s.LiveBytes = 90 * 4096
	out = render(&s)
	if !strings.Contains(out, "VACUUM would reclaim") || strings.Contains(out, "Estimated result") {
		t.Errorf("medium freelist report mismatch:\n%s", out)
	}

	s = *base
	s.FreelistPct = 1
	s.FreelistCount = 1
	s.FreelistBytes = 4096
	s.LiveBytes = 99 * 4096
	out = render(&s)
	if !strings.Contains(out, "Freelist is already small") {
		t.Errorf("low freelist report missing small-freelist hint:\n%s", out)
	}
}

func TestAnalyzeMissingDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	code, _, errOut := runAnalyzeForTest(t, "--path", missing)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut, "Database not found") {
		t.Errorf("stderr = %q, want Database not found", errOut)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing database was created (stat err=%v)", err)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("abcdef", 4); got != "abcd" {
		t.Errorf("truncateRunes(abcdef, 4) = %q, want abcd", got)
	}
	if got := truncateRunes("abc", 4); got != "abc" {
		t.Errorf("truncateRunes(abc, 4) = %q, want abc", got)
	}
}
