//go:build windows

package oclean

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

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
