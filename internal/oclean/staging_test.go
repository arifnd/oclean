package oclean

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func fileInfoWithID(t *testing.T, path string) os.FileInfo {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open for stat %s: %v", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info
}

func makeBloatedFixtureDB(t *testing.T, path string) {
	t.Helper()
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	makeCurrentFixture(t, db)
	execScript(t, db, `
		CREATE TABLE extra_unknown(id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT);
		INSERT INTO extra_unknown(note) VALUES ('kept'), ('also kept');
		CREATE INDEX extra_unknown_note_idx ON extra_unknown(note);
		CREATE VIEW extra_view AS SELECT note FROM extra_unknown;
		CREATE TRIGGER extra_trigger AFTER INSERT ON extra_unknown BEGIN
			UPDATE extra_unknown SET note = note WHERE id = new.id;
		END;
		CREATE TABLE bloat(data BLOB);
	`)
	for i := 0; i < 10; i++ {
		if _, err := db.Exec(`INSERT INTO bloat(data) VALUES (zeroblob(200000))`); err != nil {
			t.Fatalf("insert bloat: %v", err)
		}
	}
	execScript(t, db, `DELETE FROM bloat;`)
	if _, err := db.Exec(`PRAGMA user_version = 42`); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	if _, err := db.Exec(`PRAGMA application_id = 123456`); err != nil {
		t.Fatalf("set application_id: %v", err)
	}
	_ = db.Close()
}

func TestVacuumStagedSwapPreservesFullSchemaAndRenamesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod source: %v", err)
	}
	origInfo := fileInfoWithID(t, path)
	originalBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	originalSnap, err := readLogicalSnapshot(context.Background(), path)
	if err != nil {
		t.Fatalf("snapshot source: %v", err)
	}
	beforeStats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("stats source: %v", err)
	}
	if beforeStats.FreelistPct < 50 {
		t.Fatalf("fixture reclaim %% = %v, want >= 50", beforeStats.FreelistPct)
	}

	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}

	// Check for swap cleanup artifacts immediately after the command returns,
	// before test-side SQLite reads can recreate WAL/SHM sidecars.
	if names := readDirNames(t, dir); len(names) != 2 || !slices.Contains(names, "test.db") {
		t.Errorf("directory contents = %v, want only database and backup", names)
	}
	for _, leftover := range []string{
		SwapRecoveryMarkerPath(path),
		path + "-wal",
		path + "-shm",
		LockPath(path),
	} {
		if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
			t.Errorf("leftover artifact %s (err=%v)", leftover, err)
		}
	}

	backups, _ := filepath.Glob(filepath.Join(dir, "*.backup.*"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one", backups)
	}
	backupPath := backups[0]
	backupInfo, err := os.Lstat(backupPath)
	if err != nil {
		t.Fatalf("lstat backup: %v", err)
	}
	if !os.SameFile(origInfo, backupInfo) {
		t.Errorf("backup is not the renamed original file")
	}
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if !bytes.Equal(backupBytes, originalBytes) {
		t.Errorf("renamed backup bytes differ from original source bytes")
	}
	if runtime.GOOS != "windows" && backupInfo.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %o, want capped 600", backupInfo.Mode().Perm())
	}

	mainInfo, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat main: %v", err)
	}
	if mainInfo.Size() >= beforeStats.FileSize {
		t.Errorf("vacuumed main size %d >= source size %d", mainInfo.Size(), beforeStats.FileSize)
	}
	if runtime.GOOS != "windows" && mainInfo.Mode().Perm() != 0o600 {
		t.Errorf("vacuumed main mode = %o, want capped 600", mainInfo.Mode().Perm())
	}
	if mainInfo.Mode()&os.ModeSymlink != 0 {
		t.Errorf("vacuumed main became a symlink")
	}

	stagedSnap, err := readLogicalSnapshot(context.Background(), path)
	if err != nil {
		t.Fatalf("snapshot main: %v", err)
	}
	if stagedSnap.schema != originalSnap.schema || stagedSnap.counts != originalSnap.counts ||
		stagedSnap.userVersion != originalSnap.userVersion || stagedSnap.appID != originalSnap.appID {
		t.Errorf("logical parity mismatch after swap:\noriginal=%+v\nstaged=%+v", originalSnap, stagedSnap)
	}
	if stagedSnap.userVersion != 42 || stagedSnap.appID != 123456 {
		t.Errorf("headers = user_version %d, application_id %d; want 42, 123456", stagedSnap.userVersion, stagedSnap.appID)
	}

	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("CollectStats: %v", err)
	}
	if stats.AutoVacuum != 2 || stats.JournalMode != "wal" {
		t.Errorf("after vacuum auto_vacuum=%d journal_mode=%q, want 2/wal", stats.AutoVacuum, stats.JournalMode)
	}
}

func TestVacuumNoBackupStagedFlowRemovesPreviousMain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	beforeStats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}

	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--no-backup"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "Skipping backup (--no-backup)") {
		t.Errorf("output missing no-backup notice:\n%s", out.String())
	}
	if backups, _ := filepath.Glob(filepath.Join(dir, "*.backup.*")); len(backups) != 0 {
		t.Errorf("backups = %v, want none", backups)
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Size() >= beforeStats.FileSize {
		t.Errorf("main after no-backup vacuum = %v err=%v, want smaller than %d", info, err, beforeStats.FileSize)
	}
	stats, err := CollectStats(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("stats after: %v", err)
	}
	if stats.AutoVacuum != 2 || stats.JournalMode != "wal" {
		t.Errorf("auto_vacuum=%d journal_mode=%q, want 2/wal", stats.AutoVacuum, stats.JournalMode)
	}
}

func TestVacuumRejectsSymlinkedDatabasePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated privileges on Windows")
	}
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.db")
	linkPath := filepath.Join(dir, "link.db")
	db := openTestDB(t, realPath)
	makeLegacyFixture(t, db)
	_ = db.Close()
	before, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatalf("read real: %v", err)
	}
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", linkPath, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "symlinked database path") {
		t.Errorf("stderr = %q, want symlink rejection", errOut.String())
	}
	after, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatalf("read real after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("symlink target changed after rejected vacuum")
	}
	if fi, err := os.Lstat(linkPath); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink path changed: fi=%v err=%v", fi, err)
	}
}

func TestVacuumPlantedSymlinkAtBackupPathNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require elevated privileges on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	origInfo := fileInfoWithID(t, path)
	victim := filepath.Join(dir, "victim.txt")
	victimContent := []byte("do not touch")
	if err := os.WriteFile(victim, victimContent, 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	planted := path + ".backup.2026-07-22T123045"
	if err := os.Symlink(victim, planted); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	gotVictim, err := os.ReadFile(victim)
	if err != nil || !bytes.Equal(gotVictim, victimContent) {
		t.Errorf("planted symlink target changed: content=%q err=%v", gotVictim, err)
	}
	if fi, err := os.Lstat(planted); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("planted symlink was replaced/removed: fi=%v err=%v", fi, err)
	}
	expectedBackup := planted + ".1"
	backupInfo, err := os.Lstat(expectedBackup)
	if err != nil {
		t.Fatalf("suffix backup %s missing: %v (dir=%v)", expectedBackup, err, readDirNames(t, dir))
	}
	if !os.SameFile(origInfo, backupInfo) {
		t.Errorf("suffix backup is not the renamed original file")
	}
}

func TestVacuumFreeSpaceCheckerErrorFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeLegacyFixture(t, db)
	_ = db.Close()

	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.FreeSpace = FreeSpaceCheckerFunc(func(context.Context, string) (uint64, error) {
		return 0, errors.New("disk stats unavailable")
	})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Could not verify free disk space") || !strings.Contains(errOut.String(), "disk stats unavailable") {
		t.Errorf("stderr = %q, want free-space checker error", errOut.String())
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
}

type controlledSwap struct {
	exchangeErr error
	failOnCall  int32
	failErr     error
	renames     atomic.Int32
}

func (c *controlledSwap) RenameNoReplace(oldPath, newPath string) error {
	n := c.renames.Add(1)
	if c.failOnCall > 0 && n == c.failOnCall {
		return c.failErr
	}
	return PlatformSwapHelper{}.RenameNoReplace(oldPath, newPath)
}

func (c *controlledSwap) Exchange(aPath, bPath string) error {
	if c.exchangeErr != nil {
		if c.exchangeErr == errExchangeUnsupported {
			return errExchangeUnsupported
		}
		return c.exchangeErr
	}
	return PlatformSwapHelper{}.Exchange(aPath, bPath)
}

func (c *controlledSwap) SyncDir(dir string) error {
	return PlatformSwapHelper{}.SyncDir(dir)
}

func TestVacuumTwoStepSwapFallbackSucceeds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	origInfo := fileInfoWithID(t, path)
	swap := &controlledSwap{exchangeErr: errExchangeUnsupported}

	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = swap
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "*.backup.*"))
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want one", backups)
	}
	backupInfo, err := os.Lstat(backups[0])
	if err != nil {
		t.Fatalf("lstat backup: %v", err)
	}
	if !os.SameFile(origInfo, backupInfo) {
		t.Errorf("two-step backup is not the original file")
	}
	if names := readDirNames(t, dir); len(names) != 2 {
		t.Errorf("directory contents = %v, want database and backup only", names)
	}
	if _, err := os.Lstat(SwapRecoveryMarkerPath(path)); !os.IsNotExist(err) {
		t.Errorf("recovery marker remains after successful fallback swap")
	}
}

func TestVacuumTwoStepSwapRollsBackOnSecondRenameFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	swap := &controlledSwap{
		exchangeErr: errExchangeUnsupported,
		failOnCall:  2,
		failErr:     errors.New("simulated second rename failure"),
	}

	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = swap
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Failed to rename staged database into place") {
		t.Errorf("stderr = %q, want swap failure", errOut.String())
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read main after rollback: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("main database bytes changed after rollback")
	}
	names := readDirNames(t, dir)
	if len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents after rollback = %v, want only test.db", names)
	}
}

func TestVacuumSwapExchangeFailureBeforeRenameAbortsCleanly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	swap := &controlledSwap{exchangeErr: errors.New("simulated exchange failure")}
	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = swap
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "simulated exchange failure") {
		t.Errorf("stderr = %q, want exchange failure", errOut.String())
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source after: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("source changed after failed exchange")
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
}

func TestVacuumRecoveryMarkerFailsClosedOnNextRun(t *testing.T) {
	t.Run("main still present with marker", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read source: %v", err)
		}
		backupPath := path + ".backup.2026-07-22T123045"
		marker := swapRecoveryMarker{
			Version:    swapMarkerVersion,
			Phase:      "main-moved",
			DBPath:     path,
			BackupPath: backupPath,
			StagedPath: filepath.Join(dir, ".stage", "staged.db"),
			CreatedAt:  "2026-07-22T12:30:45Z",
		}
		data, _ := json.Marshal(marker)
		markerPath := SwapRecoveryMarkerPath(path)
		if err := os.WriteFile(markerPath, data, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}

		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		stderr := errOut.String()
		for _, want := range []string{"Swap recovery required", markerPath, backupPath, "OpenCode", "cp", "rm"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr missing %q:\n%s", want, stderr)
			}
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Errorf("database changed while recovery marker present")
		}
		if _, err := os.Lstat(markerPath); err != nil {
			t.Errorf("marker was removed automatically: %v", err)
		}
	})

	t.Run("main missing with marker and backup", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		backupPath := path + ".backup.2026-07-22T123045"
		db := openTestDB(t, backupPath)
		makeLegacyFixture(t, db)
		_ = db.Close()
		marker := swapRecoveryMarker{
			Version:    swapMarkerVersion,
			Phase:      "main-moved",
			DBPath:     path,
			BackupPath: backupPath,
			CreatedAt:  "2026-07-22T12:30:45Z",
		}
		data, _ := json.Marshal(marker)
		markerPath := SwapRecoveryMarkerPath(path)
		if err := os.WriteFile(markerPath, data, 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
		r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
		code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--min-shrink-percent=0"})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut.String(), "Swap recovery required") || !strings.Contains(errOut.String(), backupPath) {
			t.Errorf("stderr = %q, want recovery message with backup path", errOut.String())
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("vacuum recreated or moved main while recovery marker present")
		}
	})
}

func TestSwapHelperNoReplaceAndBackupSuffix(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("src"), 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := os.WriteFile(dst, []byte("dst"), 0o600); err != nil {
		t.Fatalf("write dst: %v", err)
	}
	if err := (PlatformSwapHelper{}).RenameNoReplace(src, dst); err == nil {
		t.Fatal("RenameNoReplace overwrote existing destination")
	}
	if got, _ := os.ReadFile(dst); string(got) != "dst" {
		t.Errorf("dst content = %q, want unchanged dst", got)
	}
	if got, _ := os.ReadFile(src); string(got) != "src" {
		t.Errorf("src content = %q, want unchanged src", got)
	}

	dbPath := filepath.Join(dir, "test.db")
	base := dbPath + ".backup.2026-07-22T123045"
	if err := os.WriteFile(base, []byte("occupied"), 0o600); err != nil {
		t.Fatalf("write base backup: %v", err)
	}
	if err := os.Mkdir(base+".1", 0o700); err != nil {
		t.Fatalf("mkdir suffix backup: %v", err)
	}
	got, err := chooseBackupPath(dbPath, "2026-07-22T123045")
	if err != nil {
		t.Fatalf("chooseBackupPath: %v", err)
	}
	if got != base+".2" {
		t.Errorf("chooseBackupPath = %q, want %q", got, base+".2")
	}
}

func TestStagingAreaCleanupRemovesOnlyTrackedPaths(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	stage, err := createStagingArea(dbPath)
	if err != nil {
		t.Fatalf("createStagingArea: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(stage.Dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("staging dir mode = %v err=%v, want 0700", fi, err)
		}
	}
	if err := os.WriteFile(stage.DBPath, []byte("staged"), 0o600); err != nil {
		t.Fatalf("write staged: %v", err)
	}
	external := filepath.Join(stage.Dir, "unexpected.txt")
	if err := os.WriteFile(external, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write external: %v", err)
	}
	if err := stage.Cleanup(); err == nil {
		t.Fatal("Cleanup succeeded despite untracked file in staging directory")
	}
	if _, err := os.Lstat(stage.DBPath); !os.IsNotExist(err) {
		t.Errorf("tracked staged DB remains after cleanup")
	}
	if _, err := os.Lstat(external); err != nil {
		t.Errorf("untracked external file was removed: %v", err)
	}
	_ = os.Remove(external)
	if err := stage.Cleanup(); err != nil {
		t.Errorf("second Cleanup after removing external file: %v", err)
	}
}

func TestVerifyLogicalParityDetectsMismatches(t *testing.T) {
	makePair := func(t *testing.T) (string, string) {
		t.Helper()
		dir := t.TempDir()
		source := filepath.Join(dir, "source.db")
		staged := filepath.Join(dir, "staged.db")
		for _, p := range []string{source, staged} {
			db := openTestDB(t, p)
			makeLegacyFixture(t, db)
			_ = db.Close()
		}
		return source, staged
	}
	tests := []struct {
		name    string
		mutate  func(t *testing.T, staged string)
		wantErr string
	}{
		{
			name: "row count mismatch",
			mutate: func(t *testing.T, staged string) {
				db := openTestDB(t, staged)
				execScript(t, db, `INSERT INTO part VALUES ('extra');`)
				_ = db.Close()
			},
			wantErr: "row-count mismatch",
		},
		{
			name: "schema mismatch",
			mutate: func(t *testing.T, staged string) {
				db := openTestDB(t, staged)
				execScript(t, db, `CREATE TABLE extra_table(x);`)
				_ = db.Close()
			},
			wantErr: "schema mismatch",
		},
		{
			name: "user_version mismatch",
			mutate: func(t *testing.T, staged string) {
				db := openTestDB(t, staged)
				if _, err := db.Exec("PRAGMA user_version = 7"); err != nil {
					t.Fatalf("set user_version: %v", err)
				}
				_ = db.Close()
			},
			wantErr: "user_version mismatch",
		},
		{
			name: "application_id mismatch",
			mutate: func(t *testing.T, staged string) {
				db := openTestDB(t, staged)
				if _, err := db.Exec("PRAGMA application_id = 99"); err != nil {
					t.Fatalf("set application_id: %v", err)
				}
				_ = db.Close()
			},
			wantErr: "application_id mismatch",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source, staged := makePair(t)
			tt.mutate(t, staged)
			err := verifyLogicalParity(context.Background(), source, staged)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("verifyLogicalParity err = %v, want %q", err, tt.wantErr)
			}
		})
	}

	t.Run("missing source", func(t *testing.T) {
		_, staged := makePair(t)
		if err := verifyLogicalParity(context.Background(), filepath.Join(t.TempDir(), "missing.db"), staged); err == nil {
			t.Error("verifyLogicalParity with missing source returned nil error")
		}
	})
}

func TestVerifyStagedSizeCases(t *testing.T) {
	const page = int64(4096)
	if err := verifyStagedSize(100*page, page, 0); err == nil {
		t.Error("empty staged DB accepted")
	}
	if err := verifyStagedSize(100*page, page, 104*page); err != nil {
		t.Errorf("staged DB within 4-page overhead rejected: %v", err)
	}
	if err := verifyStagedSize(100*page, page, 105*page); err == nil {
		t.Error("staged DB larger than source+overhead accepted")
	}
}

func TestSwapRecoveryMarkerHelpers(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	markerPath := SwapRecoveryMarkerPath(dbPath)
	if err := checkSwapRecovery(dbPath); err != nil {
		t.Fatalf("checkSwapRecovery without marker = %v, want nil", err)
	}
	marker := swapRecoveryMarker{
		Version:    swapMarkerVersion,
		Phase:      "prepared",
		DBPath:     dbPath,
		BackupPath: dbPath + ".backup.x",
		StagedPath: filepath.Join(dir, "stage", "staged.db"),
		OldMain:    filepath.Join(dir, "stage", "old-main.db"),
		CreatedAt:  "2026-12-21T00:00:00Z",
	}
	if err := writeSwapMarker(markerPath, marker); err != nil {
		t.Fatalf("writeSwapMarker: %v", err)
	}
	fi, err := os.Lstat(markerPath)
	if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("marker mode = %v err=%v, want 0600", fi, err)
	}
	if err := writeSwapMarker(markerPath, marker); err == nil {
		t.Error("writeSwapMarker overwrote existing marker")
	}
	got, err := readSwapMarker(markerPath)
	if err != nil || got.BackupPath != marker.BackupPath || got.Version != marker.Version {
		t.Errorf("readSwapMarker = %+v, err=%v", got, err)
	}
	err = checkSwapRecovery(dbPath)
	if !errors.Is(err, ErrSwapRecovery) {
		t.Fatalf("checkSwapRecovery with marker = %v, want ErrSwapRecovery", err)
	}
	for _, want := range []string{
		"Marker phase: prepared", "Backup:", "Staged DB:", "Previous DB:",
		"Recovery steps", marker.BackupPath, markerPath, "rm",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("recovery message missing %q:\n%s", want, err.Error())
		}
	}

	msg := swapRecoveryMessage(dbPath, markerPath, &marker, nil)
	if !strings.Contains(msg, marker.OldMain) {
		t.Errorf("recovery message missing old main path: %s", msg)
	}
	noBackup := marker
	noBackup.BackupPath = ""
	noBackup.StagedPath = filepath.Join(dir, "stage", "other.db")
	msg = swapRecoveryMessage(dbPath, markerPath, &noBackup, nil)
	if !strings.Contains(msg, "(not recorded)") {
		t.Errorf("recovery message without backup missing not recorded: %s", msg)
	}
	unknownVersion := marker
	unknownVersion.Version = 999
	msg = swapRecoveryMessage(dbPath, markerPath, &unknownVersion, nil)
	if !strings.Contains(msg, "Unknown marker version 999") {
		t.Errorf("recovery message missing unknown version: %s", msg)
	}
	msg = swapRecoveryMessage(dbPath, markerPath, nil, errors.New("bad json"))
	if !strings.Contains(msg, "could not be parsed") || !strings.Contains(msg, "bad json") {
		t.Errorf("recovery parse message = %s", msg)
	}

	if err := os.Remove(markerPath); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	if err := os.WriteFile(markerPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write malformed marker: %v", err)
	}
	err = checkSwapRecovery(dbPath)
	if !errors.Is(err, ErrSwapRecovery) || !strings.Contains(err.Error(), "could not be parsed") {
		t.Errorf("malformed marker error = %v", err)
	}
	if err := os.Remove(markerPath); err != nil {
		t.Fatalf("remove malformed marker: %v", err)
	}

	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, markerPath); err != nil {
		t.Fatalf("symlink marker: %v", err)
	}
	err = checkSwapRecovery(dbPath)
	if !errors.Is(err, ErrSwapRecovery) || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("symlink marker error = %v", err)
	}
	_ = os.Remove(markerPath)
	if err := os.Mkdir(markerPath, 0o700); err != nil {
		t.Fatalf("mkdir marker: %v", err)
	}
	err = checkSwapRecovery(dbPath)
	if !errors.Is(err, ErrSwapRecovery) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory marker error = %v", err)
	}
}

func TestVacuumIntoWithProgressErrorBranches(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db := openTestDB(t, dbPath)
	makeLegacyFixture(t, db)
	_ = db.Close()

	stage, err := createStagingArea(dbPath)
	if err != nil {
		t.Fatalf("createStagingArea: %v", err)
	}
	t.Cleanup(func() { _ = stage.Cleanup() })
	if err := os.WriteFile(stage.DBPath, []byte("occupied"), 0o600); err != nil {
		t.Fatalf("write staged target: %v", err)
	}
	if err := vacuumIntoWithProgress(context.Background(), dbPath, stage.DBPath, &bytes.Buffer{}); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Errorf("vacuumInto with existing target err = %v, want already exists", err)
	}

	stage2, err := createStagingArea(dbPath)
	if err != nil {
		t.Fatalf("createStagingArea 2: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = vacuumIntoWithProgress(ctx, dbPath, stage2.DBPath, &bytes.Buffer{})
	if err == nil {
		t.Fatal("vacuumIntoWithProgress with canceled context returned nil error")
	}
	if err := stage2.Cleanup(); err != nil {
		t.Errorf("stage2 cleanup after canceled staging: %v", err)
	}
}

func TestPrepareStagedDatabaseRejectsInvalidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "staged.db")
	if err := os.WriteFile(path, []byte("not sqlite"), 0o600); err != nil {
		t.Fatalf("write invalid staged: %v", err)
	}
	if err := prepareStagedDatabase(context.Background(), path, 0o644); err == nil {
		t.Error("prepareStagedDatabase accepted invalid database file")
	}
	if got := stagedMode(0o644); got != 0o600 {
		t.Errorf("stagedMode(0644) = %o, want 600", got)
	}
	if got := stagedMode(0o400); got != 0o400 {
		t.Errorf("stagedMode(0400) = %o, want 400", got)
	}
	if got := stagedMode(0); got != 0o600 {
		t.Errorf("stagedMode(0) = %o, want default 600", got)
	}
}

func TestRemoveDBSidecarsErrorAndEmptyPath(t *testing.T) {
	if err := removeExactPath(""); err != nil {
		t.Errorf("removeExactPath(empty) = %v, want nil", err)
	}
	if err := removeDBSidecars(filepath.Join(t.TempDir(), "missing.db")); err != nil {
		t.Errorf("removeDBSidecars on missing sidecars = %v, want nil", err)
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	walDir := dbPath + "-wal"
	if err := os.Mkdir(walDir, 0o700); err != nil {
		t.Fatalf("mkdir wal dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(walDir, "child"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write wal child: %v", err)
	}
	if err := removeDBSidecars(dbPath); err == nil {
		t.Error("removeDBSidecars succeeded on non-empty -wal directory")
	}
}

type exchangeRollbackFailSwap struct {
	swaps atomic.Int32
}

func (s *exchangeRollbackFailSwap) RenameNoReplace(oldPath, newPath string) error {
	return errors.New("backup rename failed")
}

func (s *exchangeRollbackFailSwap) Exchange(aPath, bPath string) error {
	if s.swaps.Add(1) == 1 {
		return PlatformSwapHelper{}.Exchange(aPath, bPath)
	}
	return errors.New("rollback exchange failed")
}

func (s *exchangeRollbackFailSwap) SyncDir(dir string) error {
	return PlatformSwapHelper{}.SyncDir(dir)
}

type exchangeBackupFailSwap struct{}

func (exchangeBackupFailSwap) RenameNoReplace(oldPath, newPath string) error {
	return errors.New("backup rename failed")
}

func (exchangeBackupFailSwap) Exchange(aPath, bPath string) error {
	return PlatformSwapHelper{}.Exchange(aPath, bPath)
}

func (exchangeBackupFailSwap) SyncDir(dir string) error {
	return PlatformSwapHelper{}.SyncDir(dir)
}

func exchangeSupportedOnTempDir(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("a"), 0o600); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := os.WriteFile(b, []byte("b"), 0o600); err != nil {
		t.Fatalf("write b: %v", err)
	}
	return !isExchangeUnsupported(PlatformSwapHelper{}.Exchange(a, b))
}

func TestVacuumExchangeBackupRenameFailureRollsBack(t *testing.T) {
	if !exchangeSupportedOnTempDir(t) {
		t.Skip("atomic exchange unsupported on this filesystem")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}
	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = exchangeBackupFailSwap{}
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Failed to finalize backup path") {
		t.Errorf("stderr = %q, want backup rename failure", errOut.String())
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("main DB changed after exchange rollback")
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory after rollback = %v, want only test.db", names)
	}
}

func TestVacuumExchangeRollbackFailureLeavesRecoveryMarker(t *testing.T) {
	if !exchangeSupportedOnTempDir(t) {
		t.Skip("atomic exchange unsupported on this filesystem")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	swap := &exchangeRollbackFailSwap{}
	r, _, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = swap
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Swap recovery required") || !strings.Contains(errOut.String(), "Rollback also failed") {
		t.Errorf("stderr = %q, want swap recovery + rollback failure", errOut.String())
	}
	if _, err := os.Lstat(SwapRecoveryMarkerPath(path)); err != nil {
		t.Errorf("recovery marker missing after failed rollback: %v", err)
	}
}

func TestVacuumTwoStepNoBackupFallbackSucceeds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)
	origInfo := fileInfoWithID(t, path)
	swap := &controlledSwap{exchangeErr: errExchangeUnsupported}
	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.Swap = swap
	code := r.Run(context.Background(), []string{"vacuum", "--path", path, "--force", "--no-backup"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	mainInfo, err := os.Lstat(path)
	if err != nil || os.SameFile(origInfo, mainInfo) {
		t.Errorf("main was not replaced by staged DB in two-step no-backup flow (err=%v)", err)
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
	if _, err := os.Lstat(SwapRecoveryMarkerPath(path)); !os.IsNotExist(err) {
		t.Errorf("recovery marker remains")
	}
}

func TestRenameNoReplaceFallbackAndSyncDirErrors(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("src"), 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := renameNoReplaceFallback(src, dst); err != nil {
		t.Fatalf("renameNoReplaceFallback success: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "src" {
		t.Errorf("fallback move result = %q err=%v, want src", got, err)
	}
	src2 := filepath.Join(dir, "src2")
	if err := os.WriteFile(src2, []byte("src2"), 0o600); err != nil {
		t.Fatalf("write src2: %v", err)
	}
	if err := renameNoReplaceFallback(src2, dst); err == nil {
		t.Error("renameNoReplaceFallback overwrote existing destination")
	}
	if got, _ := os.ReadFile(dst); string(got) != "src" {
		t.Errorf("existing destination changed to %q", got)
	}
	if err := renameNoReplaceFallback(filepath.Join(dir, "missing"), filepath.Join(dir, "out")); err == nil {
		t.Error("renameNoReplaceFallback moved missing source without error")
	}
	if err := (PlatformSwapHelper{}).SyncDir(filepath.Join(dir, "no-such-dir")); err == nil {
		t.Error("SyncDir on missing directory returned nil error")
	}
}

func TestVerifyLogicalParityIgnoresInternalSQLiteObjects(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.db")
	staged := filepath.Join(dir, "staged.db")
	db := openTestDB(t, source)
	makeLegacyFixture(t, db)
	// Dropping the last AUTOINCREMENT table leaves an orphan sqlite_sequence
	// table behind in the source; VACUUM INTO drops it.
	execScript(t, db, `
		CREATE TABLE temp_autoinc(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT);
		INSERT INTO temp_autoinc(v) VALUES ('x');
		DROP TABLE temp_autoinc;
	`)
	_ = db.Close()

	if err := vacuumIntoWithProgress(context.Background(), source, staged, &bytes.Buffer{}); err != nil {
		t.Fatalf("VACUUM INTO: %v", err)
	}
	fi, err := os.Lstat(staged)
	if err != nil {
		t.Fatalf("lstat staged: %v", err)
	}
	if err := prepareStagedDatabase(context.Background(), staged, fi.Mode()); err != nil {
		t.Fatalf("prepareStagedDatabase: %v", err)
	}
	if err := verifyLogicalParity(context.Background(), source, staged); err != nil {
		t.Errorf("verifyLogicalParity with orphan sqlite_sequence: %v", err)
	}
}
