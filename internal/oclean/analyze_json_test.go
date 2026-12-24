package oclean

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

type analyzeJSONTestDoc struct {
	SchemaVersion int     `json:"schema_version"`
	Path          string  `json:"path"`
	Generation    string  `json:"generation"`
	PageSizeBytes int64   `json:"page_size_bytes"`
	PageCount     int64   `json:"page_count"`
	FreelistCount int64   `json:"freelist_count"`
	FreelistBytes int64   `json:"freelist_bytes"`
	LiveBytes     int64   `json:"live_bytes"`
	TotalBytes    int64   `json:"total_bytes"`
	FreelistPct   float64 `json:"freelist_percent"`
	AutoVacuum    int     `json:"auto_vacuum"`
	JournalMode   string  `json:"journal_mode"`
	ForeignKeys   bool    `json:"foreign_keys"`
	Tables        []struct {
		Name    string `json:"name"`
		Rows    int64  `json:"rows"`
		Payload *struct {
			Rows       int64 `json:"rows"`
			AvgBytes   int64 `json:"avg_bytes"`
			MaxBytes   int64 `json:"max_bytes"`
			TotalBytes int64 `json:"total_bytes"`
		} `json:"payload"`
	} `json:"tables"`
	Sessions struct {
		Total      *int64 `json:"total"`
		Oldest     string `json:"oldest"`
		Newest     string `json:"newest"`
		AgeBuckets []struct {
			Bucket string `json:"bucket"`
			Count  int64  `json:"count"`
		} `json:"age_buckets"`
	} `json:"sessions"`
	LargestMessages []struct {
		ID        string `json:"id"`
		SessionID string `json:"session_id"`
		SizeBytes int64  `json:"size_bytes"`
		Created   string `json:"created"`
	} `json:"largest_messages"`
}

func TestAnalyzeJSONValidAndComplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), testDBName("history #1?.db"))
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--json", "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
	}
	if errOut != "" {
		t.Fatalf("unexpected stderr: %q", errOut)
	}
	if strings.Contains(out, "\033[") {
		t.Fatalf("JSON output contains ANSI escapes: %q", out)
	}

	var doc analyzeJSONTestDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if doc.SchemaVersion != analyzeJSONSchemaVersion {
		t.Errorf("schema_version = %d, want %d", doc.SchemaVersion, analyzeJSONSchemaVersion)
	}
	if doc.Path != path || doc.Generation != "2.x" {
		t.Errorf("path/generation = %q/%q, want %q/2.x", doc.Path, doc.Generation, path)
	}
	if doc.PageSizeBytes <= 0 || doc.PageCount <= 0 || doc.TotalBytes != doc.PageSizeBytes*doc.PageCount {
		t.Errorf("page stats inconsistent: %+v", doc)
	}
	if doc.FreelistBytes != doc.FreelistCount*doc.PageSizeBytes || doc.LiveBytes+doc.FreelistBytes != doc.TotalBytes {
		t.Errorf("storage stats inconsistent: %+v", doc)
	}
	if doc.JournalMode == "" {
		t.Error("journal_mode is empty")
	}
	if doc.Sessions.Total == nil || *doc.Sessions.Total != 2 {
		t.Errorf("sessions.total = %v, want 2", doc.Sessions.Total)
	}
	if len(doc.Sessions.AgeBuckets) != 2 {
		t.Errorf("age_buckets len = %d, want 2", len(doc.Sessions.AgeBuckets))
	}
	if len(doc.LargestMessages) != 2 {
		t.Errorf("largest_messages len = %d, want 2", len(doc.LargestMessages))
	}
	for _, msg := range doc.LargestMessages {
		if msg.ID == "" || msg.SizeBytes < 0 {
			t.Errorf("invalid largest message: %+v", msg)
		}
	}

	payloadFound := false
	for _, table := range doc.Tables {
		if table.Name != "session_message" {
			continue
		}
		payloadFound = true
		if table.Rows != 2 || table.Payload == nil {
			t.Fatalf("session_message table = %+v", table)
		}
		if table.Payload.Rows != 2 || table.Payload.TotalBytes != 10 || table.Payload.AvgBytes != 5 || table.Payload.MaxBytes != 6 {
			t.Errorf("session_message payload = %+v, want rows=2 total=10 avg=5 max=6", table.Payload)
		}
	}
	if !payloadFound {
		t.Errorf("session_message missing from tables: %+v", doc.Tables)
	}
}

func TestAnalyzeJSONWarningsStayOnStderr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	execScript(t, db, `CREATE TABLE session_v2(id TEXT, time_created INTEGER)`)
	_ = db.Close()

	code, out, errOut := runAnalyzeForTest(t, "--json", "--no-color", "--path", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
	}
	if !strings.Contains(errOut, "session_message") {
		t.Errorf("stderr missing warning: %q", errOut)
	}
	if strings.Contains(out, "warning") {
		t.Errorf("JSON stdout contains warning text: %q", out)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, out)
	}
	if doc["path"] != path {
		t.Errorf("path = %v, want %q", doc["path"], path)
	}
}

func TestAnalyzeJSONRejectedByVacuum(t *testing.T) {
	code, _, errOut := runCLIWithRunner(t, &Runner{}, "vacuum", "--json")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut, "vacuum --help") {
		t.Errorf("stderr missing usage hint: %q", errOut)
	}
}
