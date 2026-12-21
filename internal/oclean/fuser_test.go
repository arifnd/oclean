package oclean

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func installFakeFuser(t *testing.T, script string) string {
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
	return fuserPath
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
			fuserPath := installFakeFuser(t, tt.script)
			pids, err := (FuserChecker{Executable: fuserPath}).Check(context.Background(), "/tmp/fake.db")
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
		t.Skip("trusted path lookup differs on Windows")
	}
	pids, err := (FuserChecker{trustedDirs: []string{t.TempDir()}}).Check(context.Background(), "/tmp/fake.db")
	if err != nil {
		t.Fatalf("Check returned error for missing fuser: %v", err)
	}
	if pids != nil {
		t.Fatalf("pids = %#v, want nil when fuser is unavailable", pids)
	}
}

func TestFuserCheckerIgnoresUntrustedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("trusted path lookup differs on Windows")
	}
	marker := filepath.Join(t.TempDir(), "ran")
	fakeDir := t.TempDir()
	fakePath := filepath.Join(fakeDir, "fuser")
	script := "#!/bin/sh\ntouch " + marker + "\nprintf '4242\\n'\n"
	if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake fuser: %v", err)
	}
	t.Setenv("PATH", fakeDir)

	pids, err := (FuserChecker{trustedDirs: []string{t.TempDir()}}).Check(context.Background(), "/tmp/fake.db")
	if err != nil {
		t.Fatalf("Check returned error: %v", err)
	}
	if pids != nil {
		t.Fatalf("pids = %#v, want nil when only an untrusted fuser exists on PATH", pids)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("untrusted fuser on PATH was executed (marker stat err=%v)", err)
	}
}

func TestFuserCheckerTimeout(t *testing.T) {
	fuserPath := installFakeFuser(t, "while :; do :; done\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	pids, err := (FuserChecker{Executable: fuserPath}).Check(ctx, "/tmp/fake.db")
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
	fuserPath := installFakeFuser(t, "printf '1\\n'\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	pids, err := (FuserChecker{Executable: fuserPath}).Check(ctx, "/tmp/fake.db")
	if pids != nil {
		t.Errorf("pids = %#v, want nil for canceled context", pids)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestVacuumAbortsWhenTrustedFuserUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("trusted path lookup differs on Windows")
	}
	marker := filepath.Join(t.TempDir(), "ran")
	fakeDir := t.TempDir()
	fakePath := filepath.Join(fakeDir, "fuser")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 0\n"
	if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake fuser: %v", err)
	}
	t.Setenv("PATH", fakeDir)

	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}

	r, _, errOut := newTestRunner("", FuserChecker{trustedDirs: []string{t.TempDir()}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, errOut.String())
	}
	if stderr := errOut.String(); !strings.Contains(stderr, "Could not verify whether the database is in use") || !strings.Contains(stderr, "--skip-fuser") {
		t.Errorf("stderr missing fuser unavailable guidance:\n%s", stderr)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("database bytes changed after failed fuser check")
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("untrusted fuser on PATH was executed (marker stat err=%v)", statErr)
	}
}
