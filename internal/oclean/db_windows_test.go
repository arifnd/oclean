//go:build windows

package oclean

import (
	"strings"
	"testing"
)

func TestFileDSNWindowsDrivePath(t *testing.T) {
	got, err := fileDSN(`C:\Users\test\opencode #1?.db`)
	if err != nil {
		t.Fatalf("fileDSN: %v", err)
	}
	if !strings.HasPrefix(got, "file:///C:/Users/test/opencode") {
		t.Fatalf("fileDSN = %q, want file:///C:/...", got)
	}
	if !strings.Contains(got, "%231%3F") && !strings.Contains(got, "%231?") {
		t.Fatalf("fileDSN = %q, want escaped fragment/query characters", got)
	}
}
