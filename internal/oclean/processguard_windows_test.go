//go:build windows

package oclean

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWindowsDummyOpenCodeProcessHelper(t *testing.T) {
	if os.Getenv("OCLEAN_WINDOWS_DUMMY_HELPER") != "1" {
		return
	}
	if ready := os.Getenv("OCLEAN_WINDOWS_DUMMY_READY"); ready != "" {
		_ = os.WriteFile(ready, []byte("ready"), 0o600)
	}
	time.Sleep(10 * time.Minute)
}

func copyExecutableForTest(t *testing.T, srcPath, dstPath string) {
	t.Helper()
	src, err := os.Open(srcPath)
	if err != nil {
		t.Fatalf("open test executable: %v", err)
	}
	defer src.Close()
	dst, err := os.Create(dstPath)
	if err != nil {
		t.Fatalf("create dummy executable: %v", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		t.Fatalf("copy dummy executable: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close dummy executable: %v", err)
	}
}

func TestWindowsVacuumAbortsWhenOpenCodeProcessRunning(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db := openTestDB(t, dbPath)
	makeLegacyFixture(t, db)
	_ = db.Close()

	beforeBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}

	helperDir := t.TempDir()
	dummyPath := filepath.Join(helperDir, "opencode.exe")
	copyExecutableForTest(t, testBinary, dummyPath)
	readyPath := filepath.Join(helperDir, "ready")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, dummyPath, "-test.run=^TestWindowsDummyOpenCodeProcessHelper$")
	cmd.Env = append(os.Environ(),
		"OCLEAN_WINDOWS_DUMMY_HELPER=1",
		"OCLEAN_WINDOWS_DUMMY_READY="+readyPath,
	)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dummy opencode.exe: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dummy opencode.exe did not become ready")
		}
		time.Sleep(25 * time.Millisecond)
	}

	wantPID := strconv.Itoa(cmd.Process.Pid)
	var pids []string
	for {
		pids, err = (PgrepOpenCodeChecker{}).Check(context.Background())
		if err != nil {
			t.Fatalf("native Windows OpenCode checker: %v", err)
		}
		if slices.Contains(pids, wantPID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("native checker pids = %v, want dummy pid %s", pids, wantPID)
		}
		time.Sleep(50 * time.Millisecond)
	}

	r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
	r.OpenCodeChecker = PgrepOpenCodeChecker{}
	code := r.Run(context.Background(), []string{
		"vacuum", "--path", dbPath, "--force", "--min-shrink-percent=0",
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, out.String(), errOut.String())
	}
	stderr := errOut.String()
	for _, want := range []string{"OpenCode is running", wantPID, "cannot be skipped"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(out.String(), "Current size") || strings.Contains(out.String(), "VACUUM complete") {
		t.Errorf("vacuum continued after Windows process guard abort:\n%s", out.String())
	}
	afterBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Error("database bytes changed after Windows process guard abort")
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents = %v, want only test.db", names)
	}
}

func TestWindowsFileHoldersDetectsCurrentProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	defer f.Close()

	pids, err := checkWindowsFileHolders(context.Background(), path)
	if err != nil {
		t.Fatalf("checkWindowsFileHolders: %v", err)
	}
	want := strconv.Itoa(os.Getpid())
	if !slices.Contains(pids, want) {
		t.Fatalf("pids = %v, want current pid %s", pids, want)
	}
}

func TestWindowsFileHoldersNoOpenHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idle.db")
	if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	pids, err := checkWindowsFileHolders(context.Background(), path)
	if err != nil {
		t.Fatalf("checkWindowsFileHolders: %v", err)
	}
	if len(pids) != 0 {
		t.Fatalf("pids = %v, want none for closed file", pids)
	}
}

func TestWindowsFileHoldersPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := checkWindowsFileHolders(ctx, "unused.db")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestWindowsOpenCodeProcessCheckPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := checkWindowsOpenCodeProcesses(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
