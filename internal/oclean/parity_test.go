package oclean

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeSchemaSQL(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{
			in:   "CREATE TABLE Foo (A INTEGER);",
			want: "create table foo (a integer)",
		},
		{
			in:   "  CREATE   TABLE\n\t\"Mixed\" (\n`Col` TEXT DEFAULT 'A  B',\n[Other Name] TEXT\n) ; ",
			want: "create table \"Mixed\" ( `Col` text default 'A  B', [Other Name] text ) ",
		},
		{
			in:   "CREATE TABLE t (v TEXT DEFAULT 'it''s   spaced', q TEXT DEFAULT `a``b`);;",
			want: "create table t (v text default 'it''s   spaced', q text default `a``b`)",
		},
		{
			in:   "CREATE TABLE t (v TEXT DEFAULT 'a]b');",
			want: "create table t (v text default 'a]b')",
		},
	}
	for _, tt := range tests {
		if got := normalizeSchemaSQL(tt.in); got != tt.want {
			t.Errorf("normalizeSchemaSQL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestVerifyLogicalParitySchemaDiffDetails(t *testing.T) {
	makeDB := func(t *testing.T, path, script string) {
		t.Helper()
		db := openTestDB(t, path)
		if script != "" {
			execScript(t, db, script)
		}
		_ = db.Close()
	}
	tests := []struct {
		name      string
		sourceSQL string
		stagedSQL string
		want      string
	}{
		{
			name:      "missing object in staged",
			sourceSQL: "CREATE TABLE expected_table(a INTEGER);",
			stagedSQL: "",
			want:      `missing table "expected_table"`,
		},
		{
			name:      "unexpected object in staged",
			sourceSQL: "",
			stagedSQL: "CREATE TABLE extra_table(a INTEGER);",
			want:      `unexpected table "extra_table"`,
		},
		{
			name:      "same object with different SQL",
			sourceSQL: "CREATE TABLE same_table(a INTEGER);",
			stagedSQL: "CREATE TABLE same_table(a TEXT);",
			want:      `table "same_table" differs`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "source.db")
			staged := filepath.Join(dir, "staged.db")
			makeDB(t, source, "CREATE TABLE base(id INTEGER);"+tt.sourceSQL)
			makeDB(t, staged, "CREATE TABLE base(id INTEGER);"+tt.stagedSQL)
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("source missing: %v", err)
			}
			err := verifyLogicalParity(context.Background(), source, staged)
			if err == nil || !strings.Contains(err.Error(), "sqlite_master schema mismatch") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("verifyLogicalParity err = %v, want %q", err, tt.want)
			}
		})
	}
}
