package oclean

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func normalizeTrailingSpaces(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.Join(lines, "\n")
}

func TestRenderReportGoldenSnapshot(t *testing.T) {
	stats := &Stats{
		DBPath:        "/tmp/oclean-demo.db",
		Generation:    "2.x",
		FileSize:      4 * 1024 * 1024,
		PageSize:      4096,
		PageCount:     1024,
		FreelistCount: 614,
		FreelistPct:   59.9609375,
		FreelistBytes: 614 * 4096,
		LiveBytes:     410 * 4096,
		JournalMode:   "wal",
		AutoVacuum:    2,
		ForeignKeys:   1,
		Rows:          map[string]int64{"message": 2, "part": 2, "event": 1, "session": 2, "event_sequence": 4, "project": 5},
		Payloads: map[string]PayloadStats{
			"message": {DataRows: 2, DataTotal: 1024, DataAvg: 512, DataMax: 1000},
			"part":    {DataRows: 2, DataTotal: 2048, DataAvg: 1024, DataMax: 1600},
			"event":   {DataRows: 1, DataTotal: 0, DataAvg: 0, DataMax: 0},
		},
		SessionAge: []SessionAgeBucket{
			{Bucket: "0–7 days", Count: 65},
			{Bucket: "7–30 days", Count: 2},
			{Bucket: "30–60 days", Count: 0},
			{Bucket: "60–90 days", Count: 0},
			{Bucket: "90+ days", Count: 1},
		},
		SessionOldest: "2025-01-02 03:04:05",
		SessionNewest: "2026-12-20 10:11:12",
		LargestMessages: []MessageStat{
			{
				ID:        "abcdefghijklmnopqrstuvwxyz1234",
				SessionID: "session-abcdefghijklmnopqrstuvwxyz",
				Size:      1024,
				Created:   "2026-01-02 03:04:05",
			},
			{
				ID:        "second-message",
				SessionID: "second-session",
				Size:      512,
				Created:   "",
			},
		},
	}

	var out bytes.Buffer
	r := &Runner{Out: &out, Err: &bytes.Buffer{}, Color: false}
	r.renderReport(stats, 125*time.Millisecond)

	expected := `
OpenCode Database Health Report
──────────────────────────────────────────────────────────
  Path          : /tmp/oclean-demo.db
  History       : OpenCode 2.x (including child sessions)
  File size     : 4 MB
  Page size     : 4 KB
  Page count    : 1,024
  Journal mode  : wal
  Auto-vacuum   : INCREMENTAL
  Foreign keys  : ON
  Elapsed time  : 125ms

Storage
──────────────────────────────────────────────────────────
  Live data     : 2 MB
  Freelist      : 2 MB  (60% of file)
  ↳ VACUUM would reclaim ~2 MB
  ↳ Estimated result:  ~2 MB

Tables
──────────────────────────────────────────────────────────
  Table                  Rows   Data size     Avg row     Max row
  ────────────────── ────────  ──────────  ──────────  ──────────
  session_message           2        1 KB       512 B      1000 B
  session_part              2        2 KB        1 KB        2 KB
  event                     1         0 B         0 B         0 B
  session_v2                2
  event_sequence            4
  project                   5

Sessions
──────────────────────────────────────────────────────────
  Total         : 2
  Oldest        : 2025-01-02 03:04:05
  Newest        : 2026-12-20 10:11:12
  Age distribution:
    0–7 days       65  ████████████████████████████████████████████████████████████
    7–30 days       2  ██
    30–60 days      0
    60–90 days      0
    90+ days        1  █

Largest Messages
──────────────────────────────────────────────────────────
        1 KB  abcdefghijklmnopqrstuvwx  session-abcdefghijklmnop  2026-01-02 03:04:05
       512 B  second-message  second-session  ?

`
	if normalizeTrailingSpaces(out.String()) != normalizeTrailingSpaces(expected) {
		t.Errorf("report mismatch\n--- got ---\n%s\n--- want ---\n%s", out.String(), expected)
	}
}

func TestRenderReportMissingHistoryAndSkippedTables(t *testing.T) {
	stats := &Stats{
		DBPath:          "/tmp/minimal.db",
		Generation:      "2.x",
		PageSize:        4096,
		PageCount:       10,
		JournalMode:     "delete",
		AutoVacuum:      0,
		Rows:            map[string]int64{"message": 1},
		Payloads:        map[string]PayloadStats{"message": {DataRows: 1, DataTotal: 4, DataAvg: 4, DataMax: 4}},
		SessionAge:      []SessionAgeBucket{},
		SessionOldest:   "?",
		SessionNewest:   "?",
		LargestMessages: []MessageStat{},
	}
	var out bytes.Buffer
	r := &Runner{Out: &out, Err: &bytes.Buffer{}, Color: false}
	r.renderReport(stats, 0)
	report := out.String()

	if !strings.Contains(report, "Total         : N/A") {
		t.Errorf("missing Total N/A:\n%s", report)
	}
	if !strings.Contains(report, "  session_v2") || !strings.Contains(report, "N/A") {
		t.Errorf("missing session_v2 N/A row:\n%s", report)
	}
	if !strings.Contains(report, "  session_message") || !strings.Contains(report, "  session_part") {
		t.Errorf("missing payload table lines:\n%s", report)
	}
	for _, skipped := range []string{"event", "event_sequence", "project", "todo", "workspace"} {
		if strings.Contains(report, skipped) {
			t.Errorf("absent table %q should not be rendered:\n%s", skipped, report)
		}
	}
	if strings.Contains(report, "Largest Messages") {
		t.Errorf("empty largest messages section should be omitted:\n%s", report)
	}
	if !strings.Contains(report, "Freelist is already small") {
		t.Errorf("small freelist hint missing:\n%s", report)
	}
}

func TestRenderReportColorAndBarCap(t *testing.T) {
	stats := &Stats{
		DBPath:        "/tmp/color.db",
		Generation:    "1.x",
		PageSize:      4096,
		PageCount:     100,
		FreelistCount: 50,
		FreelistPct:   50,
		FreelistBytes: 50 * 4096,
		LiveBytes:     50 * 4096,
		JournalMode:   "wal",
		AutoVacuum:    0,
		Rows:          map[string]int64{"session": 70, "message": 0, "part": 0},
		Payloads:      map[string]PayloadStats{"message": {}, "part": {}},
		SessionAge:    []SessionAgeBucket{{Bucket: "0–7 days", Count: 70}},
		SessionOldest: "2026-01-01 00:00:00",
		SessionNewest: "2026-01-02 00:00:00",
	}
	var out bytes.Buffer
	r := &Runner{Out: &out, Err: &bytes.Buffer{}, Color: true}
	r.renderReport(stats, 2*time.Second)
	report := out.String()

	for _, code := range []string{"\033[1m", "\033[33m", "\033[2m", "\033[0m"} {
		if !strings.Contains(report, code) {
			t.Errorf("colored report missing ANSI code %q:\n%q", code, report)
		}
	}
	bar70 := strings.Repeat("█", 70)
	bar60 := strings.Repeat("█", 60)
	bar61 := strings.Repeat("█", 61)
	if strings.Contains(report, bar70) || strings.Contains(report, bar61) {
		t.Errorf("bar was not capped at 60:\n%s", report)
	}
	if !strings.Contains(report, bar60) {
		t.Errorf("bar cap of 60 missing:\n%s", report)
	}
}

func TestAnalyzeDirectoryAndCorruptPaths(t *testing.T) {
	t.Run("directory path", func(t *testing.T) {
		parent := t.TempDir()
		dirPath := filepath.Join(parent, "dbdir")
		if err := os.Mkdir(dirPath, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		code, out, errOut := runAnalyzeForTest(t, "--path", dirPath)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if errOut == "" || !strings.Contains(errOut, "Failed to read database") {
			t.Errorf("stderr = %q, want database read failure", errOut)
		}
		if out != "" {
			t.Errorf("stdout = %q, want empty on read failure", out)
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "dbdir" {
			t.Errorf("unexpected files created: %v", entries)
		}
	})

	t.Run("corrupt file path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "corrupt.db")
		content := []byte("this is definitely not a sqlite database")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}
		code, _, errOut := runAnalyzeForTest(t, "--path", path)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut, "Failed to read database") {
			t.Errorf("stderr = %q, want database read failure", errOut)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read file after: %v", err)
		}
		if !bytes.Equal(after, content) {
			t.Errorf("corrupt file was modified by analyze")
		}
	})
}
