package oclean

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newLegacyFixtureDir(t *testing.T) (dir, dbPath string, beforeBytes []byte) {
	t.Helper()
	dir = t.TempDir()
	dbPath = filepath.Join(dir, "test.db")
	db := openTestDB(t, dbPath)
	makeLegacyFixture(t, db)
	_ = db.Close()
	beforeBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}
	return dir, dbPath, beforeBytes
}

func assertVacuumDidNotModifyDB(t *testing.T, dir, dbPath string, beforeBytes []byte) {
	t.Helper()
	afterBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("database bytes changed after recheck abort")
	}
	if _, err := os.Stat(dbPath + "-vacuum"); !os.IsNotExist(err) {
		t.Errorf("vacuum temp file exists after recheck abort (stat err=%v)", err)
	}
	stats, err := CollectStats(context.Background(), dbPath, nil)
	if err != nil {
		t.Fatalf("CollectStats after abort: %v", err)
	}
	if stats.AutoVacuum != 0 {
		t.Errorf("auto_vacuum = %d, want 0 after recheck abort", stats.AutoVacuum)
	}
	_ = dir
}

func TestVacuumPreVacuumRecheckOpenCodeStarts(t *testing.T) {
	dir, dbPath, beforeBytes := newLegacyFixtureDir(t)
	fuserChecker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", fuserChecker)

	guardCalls := 0
	r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
		guardCalls++
		if guardCalls == 1 {
			return []string{}, nil
		}
		return []string{"555", "777"}, nil
	})

	code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, out.String(), errOut.String())
	}
	stderr := errOut.String()
	for _, want := range []string{
		"OpenCode is running", "555, 777", "final safety recheck before VACUUM",
		"VACUUM was not started and the database was not modified",
		"cannot be skipped with --force or --skip-fuser",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if guardCalls != 2 {
		t.Errorf("OpenCode guard calls = %d, want 2", guardCalls)
	}
	if len(fuserChecker.calls) != 1 {
		t.Errorf("fuser calls = %v, want only initial call before OpenCode recheck abort", fuserChecker.calls)
	}
	if strings.Contains(out.String(), "Enabling auto_vacuum") || strings.Contains(out.String(), "✓ VACUUM complete") {
		t.Errorf("destructive VACUUM step ran after recheck abort:\n%s", out.String())
	}
	if backups, err := filepath.Glob(filepath.Join(dir, "*.backup.*")); err != nil || len(backups) != 0 {
		t.Errorf("unexpected backups before staging = %v (err=%v)", backups, err)
	}
	if strings.Contains(out.String(), "Staged database created") || strings.Contains(out.String(), "✓ VACUUM complete") {
		t.Errorf("staging/swap ran after recheck abort:\n%s", out.String())
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
}

func TestVacuumPreVacuumRecheckOpenCodeErrorFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		second  []string
		err     error
		wantErr string
	}{
		{
			name:    "checker error",
			err:     errors.New("pgrep exploded"),
			wantErr: "pgrep exploded",
		},
		{
			name:    "nil result unavailable",
			second:  nil,
			err:     nil,
			wantErr: "process check unavailable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, dbPath, beforeBytes := newLegacyFixtureDir(t)
			fuserChecker := &stubChecker{pids: []string{}}
			r, out, errOut := newTestRunner("", fuserChecker)

			guardCalls := 0
			r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
				guardCalls++
				if guardCalls == 1 {
					return []string{}, nil
				}
				return tt.second, tt.err
			})

			code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			stderr := errOut.String()
			for _, want := range []string{
				"Safety recheck failed before VACUUM",
				tt.wantErr,
				"VACUUM was not started and the database was not modified",
				"cannot be skipped with --force or --skip-fuser",
			} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
			if strings.Contains(stderr, "Backup already created") {
				t.Errorf("stderr unexpectedly mentions backup with --no-backup:\n%s", stderr)
			}
			if guardCalls != 2 {
				t.Errorf("OpenCode guard calls = %d, want 2", guardCalls)
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			if strings.Contains(out.String(), "Enabling auto_vacuum") || strings.Contains(out.String(), "✓ VACUUM complete") {
				t.Errorf("destructive VACUUM step ran after recheck abort:\n%s", out.String())
			}
			assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
		})
	}
}

func TestVacuumPreVacuumRecheckOpenCodeFlagsCannotBypass(t *testing.T) {
	flagCases := []struct {
		name string
		args []string
	}{
		{"force", []string{"--force"}},
		{"skip-fuser", []string{"--skip-fuser"}},
		{"force and skip-fuser", []string{"--force", "--skip-fuser"}},
	}
	for _, tc := range flagCases {
		t.Run(tc.name, func(t *testing.T) {
			dir, dbPath, beforeBytes := newLegacyFixtureDir(t)
			fuserChecker := &stubChecker{pids: []string{}}
			r, out, errOut := newTestRunner("y\n", fuserChecker)

			guardCalls := 0
			r.OpenCodeChecker = OpenCodeProcessCheckerFunc(func(context.Context) ([]string, error) {
				guardCalls++
				if guardCalls == 1 {
					return []string{}, nil
				}
				return []string{"909"}, nil
			})

			args := append([]string{"vacuum", "--path", dbPath, "--min-shrink-percent=0"}, tc.args...)
			code := r.Run(context.Background(), args)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			stderr := errOut.String()
			for _, want := range []string{"OpenCode is running", "909", "VACUUM was not started"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
			if strings.Contains(out.String(), "Enabling auto_vacuum") || strings.Contains(out.String(), "✓ VACUUM complete") {
				t.Errorf("destructive VACUUM step ran despite recheck abort:\n%s", out.String())
			}
			if backups, _ := filepath.Glob(filepath.Join(dir, "*.backup.*")); len(backups) != 0 {
				t.Errorf("backups = %v, want no backup before staging", backups)
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
		})
	}
}

func TestVacuumPreVacuumRecheckFuserOpenHandleAppears(t *testing.T) {
	dir, dbPath, beforeBytes := newLegacyFixtureDir(t)

	fuserCalls := 0
	fuserChecker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
		fuserCalls++
		if fuserCalls == 1 {
			return []string{}, nil
		}
		return []string{"888"}, nil
	})
	r, out, errOut := newTestRunner("", fuserChecker)

	code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, out.String(), errOut.String())
	}
	stderr := errOut.String()
	for _, want := range []string{
		"Database is in use by PID(s): 888",
		"opencode service stop",
		"final safety recheck before VACUUM",
		"VACUUM was not started and the database was not modified",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if fuserCalls != 2 {
		t.Errorf("fuser calls = %d, want 2", fuserCalls)
	}
	if strings.Contains(out.String(), "Enabling auto_vacuum") || strings.Contains(out.String(), "✓ VACUUM complete") {
		t.Errorf("destructive VACUUM step ran after fuser recheck abort:\n%s", out.String())
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
}

func TestVacuumPreVacuumRecheckFuserErrorFailsClosed(t *testing.T) {
	dir, dbPath, beforeBytes := newLegacyFixtureDir(t)

	fuserCalls := 0
	fuserChecker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
		fuserCalls++
		if fuserCalls == 1 {
			return []string{}, nil
		}
		return nil, errors.New("fuser exploded")
	})
	r, out, errOut := newTestRunner("", fuserChecker)

	code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	stderr := errOut.String()
	for _, want := range []string{
		"Safety recheck failed before VACUUM",
		"fuser exploded",
		"VACUUM was not started and the database was not modified",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if fuserCalls != 2 {
		t.Errorf("fuser calls = %d, want 2", fuserCalls)
	}
	if strings.Contains(out.String(), "Enabling auto_vacuum") || strings.Contains(out.String(), "✓ VACUUM complete") {
		t.Errorf("destructive VACUUM step ran after fuser recheck error:\n%s", out.String())
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
}

func TestVacuumPreVacuumRecheckFuserUnavailableAtRecheck(t *testing.T) {
	t.Run("fails closed without skip-fuser", func(t *testing.T) {
		dir, dbPath, beforeBytes := newLegacyFixtureDir(t)
		fuserCalls := 0
		fuserChecker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
			fuserCalls++
			if fuserCalls == 1 {
				return []string{}, nil
			}
			return nil, nil
		})
		r, out, errOut := newTestRunner("", fuserChecker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		stderr := errOut.String()
		for _, want := range []string{"Safety recheck failed before VACUUM", "fuser is not installed", "VACUUM was not started"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if fuserCalls != 2 {
			t.Errorf("fuser calls = %d, want 2", fuserCalls)
		}
		if strings.Contains(out.String(), "Enabling auto_vacuum") {
			t.Errorf("destructive VACUUM step ran after fuser recheck abort:\n%s", out.String())
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
		assertVacuumDidNotModifyDB(t, dir, dbPath, beforeBytes)
	})

	t.Run("skip-fuser still warns and proceeds", func(t *testing.T) {
		dir, dbPath, _ := newLegacyFixtureDir(t)
		fuserCalls := 0
		fuserChecker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
			fuserCalls++
			if fuserCalls == 1 {
				return []string{}, nil
			}
			return nil, nil
		})
		r, out, errOut := newTestRunner("", fuserChecker)
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--skip-fuser", "--no-backup", "--min-shrink-percent=0"})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
		}
		if !strings.Contains(out.String(), "Could not verify DB is unused during final recheck") {
			t.Errorf("output missing recheck skip-fuser warning:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "auto_vacuum set to INCREMENTAL") {
			t.Errorf("vacuum did not complete with --skip-fuser:\n%s", out.String())
		}
		if fuserCalls != 2 {
			t.Errorf("fuser calls = %d, want 2", fuserCalls)
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})
}
