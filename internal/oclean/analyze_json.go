package oclean

import (
	"encoding/json"
	"io"
	"sort"
)

const analyzeJSONSchemaVersion = 1

type analyzeJSONDocument struct {
	SchemaVersion  int                  `json:"schema_version"`
	Path           string               `json:"path"`
	Generation     string               `json:"generation"`
	FileSizeBytes  int64                `json:"file_size_bytes"`
	PageSizeBytes  int64                `json:"page_size_bytes"`
	PageCount      int64                `json:"page_count"`
	FreelistCount  int64                `json:"freelist_count"`
	FreelistBytes  int64                `json:"freelist_bytes"`
	LiveBytes      int64                `json:"live_bytes"`
	TotalBytes     int64                `json:"total_bytes"`
	FreelistPct    float64              `json:"freelist_percent"`
	AutoVacuum     int                  `json:"auto_vacuum"`
	JournalMode    string               `json:"journal_mode"`
	ForeignKeys    bool                 `json:"foreign_keys"`
	Tables         []analyzeJSONTable   `json:"tables"`
	Sessions       analyzeJSONSessions  `json:"sessions"`
	LargestMessage []analyzeJSONMessage `json:"largest_messages"`
}

type analyzeJSONTable struct {
	Name    string              `json:"name"`
	Rows    int64               `json:"rows"`
	Payload *analyzeJSONPayload `json:"payload,omitempty"`
}

type analyzeJSONPayload struct {
	Rows       int64 `json:"rows"`
	AvgBytes   int64 `json:"avg_bytes"`
	MaxBytes   int64 `json:"max_bytes"`
	TotalBytes int64 `json:"total_bytes"`
}

type analyzeJSONSessions struct {
	Total      *int64                 `json:"total"`
	Oldest     string                 `json:"oldest"`
	Newest     string                 `json:"newest"`
	AgeBuckets []analyzeJSONAgeBucket `json:"age_buckets"`
}

type analyzeJSONAgeBucket struct {
	Bucket string `json:"bucket"`
	Count  int64  `json:"count"`
}

type analyzeJSONMessage struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	SizeBytes int64  `json:"size_bytes"`
	Created   string `json:"created"`
}

func buildAnalyzeJSON(stats *Stats) analyzeJSONDocument {
	doc := analyzeJSONDocument{
		SchemaVersion:  analyzeJSONSchemaVersion,
		Path:           stats.DBPath,
		Generation:     stats.Generation,
		FileSizeBytes:  stats.FileSize,
		PageSizeBytes:  stats.PageSize,
		PageCount:      stats.PageCount,
		FreelistCount:  stats.FreelistCount,
		FreelistBytes:  stats.FreelistBytes,
		LiveBytes:      stats.LiveBytes,
		TotalBytes:     stats.TotalBytes,
		FreelistPct:    stats.FreelistPct,
		AutoVacuum:     stats.AutoVacuum,
		JournalMode:    stats.JournalMode,
		ForeignKeys:    stats.ForeignKeys != 0,
		Tables:         make([]analyzeJSONTable, 0, len(stats.Rows)),
		LargestMessage: make([]analyzeJSONMessage, 0, len(stats.LargestMessages)),
	}

	keys := make([]string, 0, len(stats.Rows))
	for key := range stats.Rows {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		table := analyzeJSONTable{
			Name: key,
			Rows: stats.Rows[key],
		}
		if mapped, ok := stats.TableName(key); ok {
			table.Name = mapped
		}
		if payload, ok := stats.Payloads[key]; ok {
			table.Payload = &analyzeJSONPayload{
				Rows:       payload.DataRows,
				AvgBytes:   payload.DataAvg,
				MaxBytes:   payload.DataMax,
				TotalBytes: payload.DataTotal,
			}
		}
		doc.Tables = append(doc.Tables, table)
	}
	sort.Slice(doc.Tables, func(i, j int) bool {
		return doc.Tables[i].Name < doc.Tables[j].Name
	})

	if total, ok := stats.Rows["session"]; ok {
		doc.Sessions.Total = &total
	}
	doc.Sessions.Oldest = stats.SessionOldest
	doc.Sessions.Newest = stats.SessionNewest
	doc.Sessions.AgeBuckets = make([]analyzeJSONAgeBucket, 0, len(stats.SessionAge))
	for _, bucket := range stats.SessionAge {
		doc.Sessions.AgeBuckets = append(doc.Sessions.AgeBuckets, analyzeJSONAgeBucket(bucket))
	}

	for _, msg := range stats.LargestMessages {
		doc.LargestMessage = append(doc.LargestMessage, analyzeJSONMessage{
			ID:        msg.ID,
			SessionID: msg.SessionID,
			SizeBytes: msg.Size,
			Created:   msg.Created,
		})
	}
	return doc
}

func writeAnalyzeJSON(out io.Writer, stats *Stats) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(buildAnalyzeJSON(stats))
}
