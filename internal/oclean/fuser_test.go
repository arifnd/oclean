package oclean

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func installFakeFuser(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake fuser uses a POSIX shell script")
	}
	dir := t.TempDir()
	fuserPath := filepath.Join(dir, "fuser")
	content := "#!/bin/sh\n" + script
	if err := os.WriteFile(fuserPath, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake fuser: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestFuserCheckerParsesPIDsAndExitCodes(t *testing.T) {
	tests := []struct {
		name    string
		script  string
		want    []string
		wantNil bool
	}{
		{
			name:   "multiple pids across lines",
			script: "printf '123 456\\n789\\n'\n",
			want:   []string{"123", "456", "789"},
		},
		{
			name:   "tabs and spaces",
			script: "printf '  10\\t20  30  \\n'\n",
			want:   []string{"10", "20", "30"},
		},
		{
			name:   "exit 1 with no output means not in use",
			script: "exit 1\n",
			want:   []string{},
		},
		{
			name:   "nonzero exit with output still parses pids",
			script: "printf '42\\n'\nexit 2\n",
			want:   []string{"42"},
		},
		{
			name:   "success with no output",
			script: "exit 0\n",
			want:   []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeFuser(t, tt.script)
			pids, err := (FuserChecker{}).Check(context.Background(), "/tmp/fake.db")
			if err != nil {
				t.Fatalf("Check returned error: %v", err)
			}
			if tt.wantNil && pids != nil {
				t.Fatalf("pids = %#v, want nil", pids)
			}
			if pids == nil {
				t.Fatalf("pids = nil, want non-nil slice %#v", tt.want)
			}
			if !slices.Equal(pids, tt.want) {
				t.Errorf("pids = %#v, want %#v", pids, tt.want)
			}
		})
	}
}

func TestFuserCheckerMissingBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH lookup behavior differs on Windows")
	}
	t.Setenv("PATH", t.TempDir())
	pids, err := (FuserChecker{}).Check(context.Background(), "/tmp/fake.db")
	if err != nil {
		t.Fatalf("Check returned error for missing fuser: %v", err)
	}
	if pids != nil {
		t.Fatalf("pids = %#v, want nil when fuser is unavailable", pids)
	}
}

func TestFuserCheckerTimeout(t *testing.T) {
	installFakeFuser(t, "while :; do :; done\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	pids, err := (FuserChecker{}).Check(ctx, "/tmp/fake.db")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Check returned error on timeout: %v", err)
	}
	if pids != nil {
		t.Fatalf("pids = %#v, want nil on timeout", pids)
	}
	if elapsed > 2*time.Second {
		t.Errorf("timeout check took %s, expected prompt return", elapsed)
	}
}

func TestFuserCheckerCanceledContext(t *testing.T) {
	installFakeFuser(t, "printf '1\\n'\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	pids, err := (FuserChecker{}).Check(ctx, "/tmp/fake.db")
	if pids != nil {
		t.Errorf("pids = %#v, want nil for canceled context", pids)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
