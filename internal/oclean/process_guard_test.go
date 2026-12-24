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

func installFakePgrep(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake pgrep uses a POSIX shell script")
	}
	dir := t.TempDir()
	pgrepPath := filepath.Join(dir, "pgrep")
	content := "#!/bin/sh\n" + script
	if err := os.WriteFile(pgrepPath, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake pgrep: %v", err)
	}
	return pgrepPath
}

func TestIsOpenCodeProcessName(t *testing.T) {
	tests := map[string]bool{
		"opencode":       true,
		"OpenCode":       true,
		"opencode.exe":   true,
		"OPENCODE.EXE":   true,
		"opencode-agent": false,
		"my-opencode":    false,
		"node":           false,
		"":               false,
	}
	for name, want := range tests {
		if got := isOpenCodeProcessName(name); got != want {
			t.Errorf("isOpenCodeProcessName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestVacuumAbortsWhenOpenCodeRunning(t *testing.T) {
	flagCases := []struct {
		name string
		args []string
	}{
		{"default", nil},
		{"force does not bypass", []string{"--force"}},
		{"skip-fuser does not bypass", []string{"--skip-fuser"}},
		{"force and skip-fuser do not bypass", []string{"--force", "--skip-fuser"}},
	}

	for _, tc := range flagCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			db := openTestDB(t, path)
			makeLegacyFixture(t, db)
			_ = db.Close()
			beforeBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read db before: %v", err)
			}

			fuserChecker := &stubChecker{pids: []string{"777"}}
			r, out, errOut := newTestRunner("y\n", fuserChecker)
			guardCalls := 0
			r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
				guardCalls++
				return []string{"4242", "99"}, nil
			})

			args := append([]string{"vacuum", "--path", path}, tc.args...)
			code := r.Run(context.Background(), args)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, out.String(), errOut.String())
			}
			stderr := errOut.String()
			for _, want := range []string{"OpenCode is running", "4242, 99", "Close OpenCode", "cannot be skipped", "--force", "--skip-fuser"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
			if guardCalls != 1 {
				t.Errorf("OpenCode guard calls = %d, want 1", guardCalls)
			}
			if len(fuserChecker.calls) != 0 {
				t.Errorf("fuser checker called %v, want no calls after process guard abort", fuserChecker.calls)
			}
			if strings.Contains(out.String(), "Proceed with VACUUM") ||
				strings.Contains(out.String(), "Current size") ||
				strings.Contains(out.String(), "VACUUM complete") {
				t.Errorf("vacuum continued after process guard abort:\n%s", out.String())
			}

			afterBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read db after: %v", err)
			}
			if !bytes.Equal(beforeBytes, afterBytes) {
				t.Errorf("database bytes changed after process guard abort")
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			if matches, _ := filepath.Glob(filepath.Join(dir, "*.backup.*")); len(matches) != 0 {
				t.Errorf("unexpected backup files: %v", matches)
			}
			if _, err := os.Stat(path + "-vacuum"); !os.IsNotExist(err) {
				t.Errorf("unexpected vacuum temp file (stat err=%v)", err)
			}
		})
	}
}

func TestVacuumProceedsWhenOpenCodeNotRunning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)
	_ = db.Close()

	fuserChecker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", fuserChecker)
	guardCalls := 0
	r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
		guardCalls++
		return []string{}, nil
	})

	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--no-backup", "--min-shrink-percent=0"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	if guardCalls != 2 {
		t.Errorf("OpenCode guard calls = %d, want 2 (initial + pre-VACUUM recheck)", guardCalls)
	}
	if len(fuserChecker.calls) != 2 {
		t.Errorf("fuser checker calls = %v, want 2 (initial + pre-VACUUM recheck)", fuserChecker.calls)
	}
	if !strings.Contains(out.String(), "Final safety recheck passed") {
		t.Errorf("normal flow missing recheck output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "auto_vacuum set to INCREMENTAL") {
		t.Errorf("normal vacuum flow did not complete:\n%s", out.String())
	}
	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.AutoVacuum != 2 || stats.JournalMode != "wal" {
		t.Errorf("auto_vacuum=%d journal_mode=%q, want 2/wal", stats.AutoVacuum, stats.JournalMode)
	}
}

func TestVacuumFailsClosedWhenProcessCheckErrors(t *testing.T) {
	tests := []struct {
		name    string
		result  []string
		err     error
		wantErr string
	}{
		{
			name:    "checker error",
			err:     errors.New("pgrep exploded"),
			wantErr: "pgrep exploded",
		},
		{
			name:    "nil result treated as unavailable",
			result:  nil,
			err:     nil,
			wantErr: "process check unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			db := openTestDB(t, path)
			makeLegacyFixture(t, db)
			_ = db.Close()
			beforeBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read db before: %v", err)
			}

			fuserChecker := &stubChecker{pids: []string{}}
			r, _, errOut := newTestRunner("", fuserChecker)
			r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
				return tt.result, tt.err
			})

			code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--skip-fuser"})
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			stderr := errOut.String()
			for _, want := range []string{"Could not verify whether OpenCode is running", tt.wantErr, "Aborting", "cannot be skipped"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
			if len(fuserChecker.calls) != 0 {
				t.Errorf("fuser checker called %v, want no calls after failed process check", fuserChecker.calls)
			}
			afterBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read db after: %v", err)
			}
			if !bytes.Equal(beforeBytes, afterBytes) {
				t.Errorf("database bytes changed after failed process check")
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
		})
	}
}

func TestAnalyzeAllowedWhileOpenCodeRunning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	var out, errOut bytes.Buffer
	guardCalls := 0
	r := &Runner{
		Out:   &out,
		Err:   &errOut,
		In:    strings.NewReader(""),
		Color: false,
		OpenCodeChecker: OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
			guardCalls++
			return []string{"4242"}, nil
		}),
	}
	code := r.Run(context.Background(), []string{"analyze", "--path", path})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if guardCalls != 0 {
		t.Errorf("analyze called OpenCode process guard %d times, want 0", guardCalls)
	}
	if !strings.Contains(out.String(), "OpenCode Database Health Report") {
		t.Errorf("analyze report missing:\n%s", out.String())
	}
}

func TestHelpMentionsRunningOpenCodeGuard(t *testing.T) {
	var out, errOut bytes.Buffer
	r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader(""), Color: false}
	if code := r.Run(context.Background(), []string{"vacuum", "--help"}); code != 0 {
		t.Fatalf("vacuum help exit code = %d", code)
	}
	help := out.String()
	for _, want := range []string{"OpenCode process is running", "--force", "--skip-fuser", "cannot be skipped", "--min-shrink-percent", "VACUUM INTO"} {
		if !strings.Contains(help, want) {
			t.Errorf("vacuum help missing %q:\n%s", want, help)
		}
	}

	out.Reset()
	if code := r.Run(context.Background(), []string{"--help"}); code != 0 {
		t.Fatalf("root help exit code = %d", code)
	}
	if !strings.Contains(out.String(), "aborts if OpenCode is running") {
		t.Errorf("root help missing running-OpenCode guard note:\n%s", out.String())
	}
}

func TestPgrepOpenCodeChecker(t *testing.T) {
	t.Run("matches exact name case-insensitively and parses pids", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, `if [ "$1" = "-i" ] && [ "$2" = "-x" ] && [ "$3" = "opencode" ]; then
	printf '4242 99\n'
else
	exit 9
fi
`)
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if !slices.Equal(pids, []string{"4242", "99"}) {
			t.Errorf("pids = %#v, want [4242 99]", pids)
		}
	})

	t.Run("exit 1 with no output means no process", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "exit 1\n")
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if pids == nil || len(pids) != 0 {
			t.Errorf("pids = %#v, want non-nil empty slice", pids)
		}
	})

	t.Run("success with no output means no process", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "exit 0\n")
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if pids == nil || len(pids) != 0 {
			t.Errorf("pids = %#v, want non-nil empty slice", pids)
		}
	})

	t.Run("exit 1 with output still returns pids", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "printf '55\\n'\nexit 1\n")
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if !slices.Equal(pids, []string{"55"}) {
			t.Errorf("pids = %#v, want [55]", pids)
		}
	})

	t.Run("nonzero exit with stderr is an error", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "printf 'boom\\n' >&2\nexit 2\n")
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err == nil || !strings.Contains(err.Error(), "pgrep failed (exit 2): boom") {
			t.Errorf("err = %v, want pgrep failure with stderr", err)
		}
		if pids != nil {
			t.Errorf("pids = %#v, want nil on error", pids)
		}
	})

	t.Run("nonzero exit without stderr is an error", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "exit 2\n")
		_, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(context.Background())
		if err == nil || !strings.Contains(err.Error(), "pgrep failed (exit 2)") {
			t.Errorf("err = %v, want pgrep failure", err)
		}
	})

	t.Run("missing pgrep fails closed", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("trusted path lookup differs on Windows")
		}
		pids, err := (PgrepOpenCodeChecker{trustedDirs: []string{t.TempDir()}}).Check(context.Background())
		if err == nil || !strings.Contains(err.Error(), "pgrep is not available") {
			t.Errorf("err = %v, want pgrep unavailable error", err)
		}
		if pids != nil {
			t.Errorf("pids = %#v, want nil", pids)
		}
	})

	t.Run("timeout fails closed", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "while :; do :; done\n")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(ctx)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Errorf("err = %v, want timeout error", err)
		}
		if pids != nil {
			t.Errorf("pids = %#v, want nil", pids)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("timeout check took %s, expected prompt return", elapsed)
		}
	})

	t.Run("canceled context fails closed", func(t *testing.T) {
		pgrepPath := installFakePgrep(t, "printf '1\\n'\n")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		pids, err := (PgrepOpenCodeChecker{Executable: pgrepPath}).Check(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if pids != nil {
			t.Errorf("pids = %#v, want nil", pids)
		}
	})
}

func TestPgrepOpenCodeCheckerIgnoresUntrustedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("trusted path lookup differs on Windows")
	}
	marker := filepath.Join(t.TempDir(), "ran")
	fakeDir := t.TempDir()
	fakePath := filepath.Join(fakeDir, "pgrep")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
	if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pgrep: %v", err)
	}
	t.Setenv("PATH", fakeDir)

	pids, err := (PgrepOpenCodeChecker{trustedDirs: []string{t.TempDir()}}).Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "pgrep is not available") {
		t.Errorf("err = %v, want pgrep unavailable error", err)
	}
	if pids != nil {
		t.Errorf("pids = %#v, want nil", pids)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("untrusted pgrep on PATH was executed (marker stat err=%v)", statErr)
	}
}

func TestVacuumAbortsWhenTrustedPgrepUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("trusted path lookup differs on Windows")
	}
	flagCases := []struct {
		name string
		args []string
	}{
		{"default", nil},
		{"force does not bypass", []string{"--force"}},
		{"skip-fuser does not bypass", []string{"--skip-fuser"}},
	}

	for _, tc := range flagCases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			fakeDir := t.TempDir()
			fakePath := filepath.Join(fakeDir, "pgrep")
			script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
			if err := os.WriteFile(fakePath, []byte(script), 0o755); err != nil {
				t.Fatalf("write fake pgrep: %v", err)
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

			fuserChecker := &stubChecker{pids: []string{}}
			r, _, errOut := newTestRunner("", fuserChecker)
			r.OpenCodeChecker = PgrepOpenCodeChecker{trustedDirs: []string{t.TempDir()}}

			args := append([]string{"vacuum", "--path", path}, tc.args...)
			code := r.Run(context.Background(), args)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (stderr %q)", code, errOut.String())
			}
			stderr := errOut.String()
			for _, want := range []string{"Could not verify whether OpenCode is running", "pgrep is not available", "Aborting", "cannot be skipped"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
			if len(fuserChecker.calls) != 0 {
				t.Errorf("fuser checker called %v, want no calls after failed process check", fuserChecker.calls)
			}
			afterBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read db after: %v", err)
			}
			if !bytes.Equal(beforeBytes, afterBytes) {
				t.Errorf("database bytes changed after failed process check")
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
				t.Fatalf("untrusted pgrep on PATH was executed (marker stat err=%v)", statErr)
			}
		})
	}
}
