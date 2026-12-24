package oclean

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakeVacuumLock struct {
	acquireErr error
	releaseErr error
	acquired   []string
	releases   int
}

func (f *fakeVacuumLock) Acquire(ctx context.Context, dbPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.acquired = append(f.acquired, dbPath)
	return f.acquireErr
}

func (f *fakeVacuumLock) Release() error {
	f.releases++
	return f.releaseErr
}

func TestFileVacuumLockLifecycle(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	lockPath := LockPath(dbPath)
	if lockPath != dbPath+".oclean.lock" {
		t.Fatalf("LockPath = %q, want %q", lockPath, dbPath+".oclean.lock")
	}

	// A stale lock file with wider permissions should be reused and tightened.
	if err := os.WriteFile(lockPath, []byte("stale"), 0o644); err != nil {
		t.Fatalf("precreate stale lock file: %v", err)
	}

	lock1 := &FileVacuumLock{}
	if err := lock1.Acquire(context.Background(), dbPath); err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	fi, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("stat lock file: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("lock file mode = %o, want 600", fi.Mode().Perm())
	}

	lock2 := &FileVacuumLock{}
	err = lock2.Acquire(context.Background(), dbPath)
	if !errors.Is(err, ErrVacuumLocked) {
		t.Fatalf("second Acquire error = %v, want ErrVacuumLocked", err)
	}
	if !strings.Contains(err.Error(), dbPath) {
		t.Errorf("second Acquire error = %q, want path context", err.Error())
	}
	// The refused instance must not remove or unlock the holder's file.
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("lock file missing after refused acquire: %v", err)
	}

	if err := lock1.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("lock file remains after Release (stat err=%v)", err)
	}
	if err := lock1.Release(); err != nil {
		t.Errorf("second Release (idempotent) returned error: %v", err)
	}

	lock3 := &FileVacuumLock{}
	if err := lock3.Acquire(context.Background(), dbPath); err != nil {
		t.Fatalf("Acquire after Release: %v", err)
	}
	if err := lock3.Release(); err != nil {
		t.Fatalf("Release lock3: %v", err)
	}
}

func TestFileVacuumLockCanceledContext(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	lock := &FileVacuumLock{}
	err := lock.Acquire(ctx, dbPath)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire error = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(LockPath(dbPath)); !os.IsNotExist(statErr) {
		t.Errorf("lock file created despite canceled context (stat err=%v)", statErr)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("Release after failed Acquire returned error: %v", err)
	}
}

func TestFileVacuumLockRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated privileges on Windows")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	victim := filepath.Join(dir, "victim.txt")
	victimContent := []byte("do not touch")
	if err := os.WriteFile(victim, victimContent, 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	lockPath := LockPath(dbPath)
	if err := os.Symlink(victim, lockPath); err != nil {
		t.Fatalf("create lock symlink: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(lockPath) })

	lock := &FileVacuumLock{}
	if err := lock.Acquire(context.Background(), dbPath); err == nil {
		_ = lock.Release()
		t.Fatal("Acquire succeeded through a symlink, want fail closed")
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if !bytes.Equal(got, victimContent) {
		t.Errorf("symlink target was modified: %q, want %q", got, victimContent)
	}
	target, err := os.Readlink(lockPath)
	if err != nil || target != victim {
		t.Errorf("lock symlink changed: target=%q err=%v, want %q", target, err, victim)
	}
}

func TestVacuumRefusesSecondInstanceWithRealLock(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db := openTestDB(t, dbPath)
	makeLegacyFixture(t, db)
	_ = db.Close()
	beforeBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}

	holder := &FileVacuumLock{}
	if err := holder.Acquire(context.Background(), dbPath); err != nil {
		t.Fatalf("holder Acquire: %v", err)
	}
	t.Cleanup(func() { _ = holder.Release() })

	fuserChecker := &stubChecker{pids: []string{}}
	r, out, errOut := newTestRunner("", fuserChecker)
	code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, out.String(), errOut.String())
	}
	stderr := errOut.String()
	for _, want := range []string{"Another oclean vacuum is already running", dbPath, "Wait for it to finish"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(out.String(), "Current size") || strings.Contains(out.String(), "✓ VACUUM complete") {
		t.Errorf("second vacuum started work despite lock:\n%s", out.String())
	}
	afterBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("database bytes changed by refused second vacuum")
	}
	if _, err := os.Stat(dbPath + "-vacuum"); !os.IsNotExist(err) {
		t.Errorf("vacuum temp file created by refused second vacuum")
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.backup.*")); len(matches) != 0 {
		t.Errorf("backup created by refused second vacuum: %v", matches)
	}

	if err := holder.Release(); err != nil {
		t.Fatalf("holder Release: %v", err)
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents after release = %v, want only test.db", names)
	}
}

func TestVacuumLockIntegration(t *testing.T) {
	t.Run("success acquires and releases", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "test.db")
		db := openTestDB(t, dbPath)
		makeCurrentFixture(t, db)
		_ = db.Close()

		fake := &fakeVacuumLock{}
		r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.VacuumLock = fake
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)\n%s", code, errOut.String(), out.String())
		}
		if len(fake.acquired) != 1 || fake.acquired[0] != dbPath {
			t.Errorf("Acquire calls = %v, want [%s]", fake.acquired, dbPath)
		}
		if fake.releases != 1 {
			t.Errorf("Release calls = %d, want 1", fake.releases)
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("cancellation releases lock", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "test.db")
		db := openTestDB(t, dbPath)
		makeLegacyFixture(t, db)
		_ = db.Close()

		fake := &fakeVacuumLock{}
		r, out, _ := newTestRunner("n\n", &stubChecker{pids: []string{}})
		r.VacuumLock = fake
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--min-shrink-percent=0"})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(out.String(), "Cancelled.") {
			t.Errorf("output missing cancellation:\n%s", out.String())
		}
		if len(fake.acquired) != 1 || fake.releases != 1 {
			t.Errorf("acquire=%v releases=%d, want one acquire and one release", fake.acquired, fake.releases)
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("acquire error fails closed", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "test.db")
		db := openTestDB(t, dbPath)
		makeLegacyFixture(t, db)
		_ = db.Close()
		beforeBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatalf("read db before: %v", err)
		}

		fake := &fakeVacuumLock{acquireErr: errors.New("lock exploded")}
		r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.VacuumLock = fake
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		stderr := errOut.String()
		for _, want := range []string{"Could not acquire vacuum lock", "lock exploded", "Aborting"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if strings.Contains(out.String(), "Current size") || strings.Contains(out.String(), "✓ VACUUM complete") {
			t.Errorf("vacuum continued after lock acquire error:\n%s", out.String())
		}
		if fake.releases != 0 {
			t.Errorf("Release calls = %d, want 0 when Acquire failed", fake.releases)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatalf("read db after: %v", err)
		}
		if !bytes.Equal(beforeBytes, afterBytes) {
			t.Errorf("database bytes changed after lock acquire error")
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("release error marks run failed", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "test.db")
		db := openTestDB(t, dbPath)
		makeLegacyFixture(t, db)
		_ = db.Close()

		fake := &fakeVacuumLock{releaseErr: errors.New("unlock failed")}
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		r.VacuumLock = fake
		code := r.Run(context.Background(), []string{"vacuum", "--path", dbPath, "--force", "--no-backup", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 when Release fails", code)
		}
		if !strings.Contains(errOut.String(), "Failed to release vacuum lock") || !strings.Contains(errOut.String(), "unlock failed") {
			t.Errorf("stderr = %q, want release failure warning", errOut.String())
		}
	})

	t.Run("nil lock manager fails closed", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "test.db")
		db := openTestDB(t, dbPath)
		makeLegacyFixture(t, db)
		_ = db.Close()

		var out, errOut bytes.Buffer
		r := &Runner{
			Out:             &out,
			Err:             &errOut,
			In:              strings.NewReader(""),
			ProcessChecker:  &stubChecker{pids: []string{}},
			OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
		}
		err := r.runVacuum(context.Background(), vacuumOptions{path: dbPath, force: true})
		if !errors.Is(err, ErrLockFailed) {
			t.Fatalf("error = %v, want ErrLockFailed", err)
		}
		if err == nil || !strings.Contains(err.Error(), "lock manager unavailable") {
			t.Errorf("error = %v, want lock manager unavailable message", err)
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})
}
