package oclean

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// defaultTrustedToolDirs lists the only directories where production process
// checks look for pgrep and fuser. PATH is intentionally ignored so a
// user-writable directory earlier on PATH cannot shadow these safety tools.
var defaultTrustedToolDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// isOpenCodeProcessName reports whether a process image name matches OpenCode,
// ignoring case and an optional .exe suffix.
func isOpenCodeProcessName(name string) bool {
	base := strings.TrimSpace(strings.ToLower(name))
	base = strings.TrimSuffix(base, ".exe")
	return base == "opencode"
}

// resolveTrustedExecutable finds name only inside dirs (or the default trusted
// system directories when dirs is nil). It never consults PATH.
func resolveTrustedExecutable(name string, dirs []string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", fmt.Errorf("%s is not available: trusted system directories are not configured on Windows", name)
	}
	if dirs == nil {
		dirs = defaultTrustedToolDirs
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", fmt.Errorf("%s is not available in trusted system directories (%s)", name, strings.Join(dirs, ", "))
}

// FuserChecker checks for processes holding a database file open using fuser.
type FuserChecker struct {
	// Executable optionally injects the fuser path for tests. When empty,
	// production resolves fuser only from trusted system directories.
	Executable string
	// trustedDirs is a test seam; nil uses the production trusted paths.
	trustedDirs []string
}

// Check reports PIDs holding dbPath open. It returns (nil, nil) when fuser is
// unavailable (including no trusted binary) or times out.
func (c FuserChecker) Check(ctx context.Context, dbPath string) ([]string, error) {
	executable := c.Executable
	if executable == "" {
		if runtime.GOOS == "windows" {
			return checkWindowsFileHolders(ctx, dbPath)
		}
		resolved, err := resolveTrustedExecutable("fuser", c.trustedDirs)
		if err != nil {
			return nil, nil
		}
		executable = resolved
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(timeoutCtx, executable, dbPath) // #nosec G204 -- executable is resolved from fixed trusted system directories or injected by tests.
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard

	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if timeoutCtx.Err() == context.DeadlineExceeded {
			return nil, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			pids := strings.Fields(stdout.String())
			if len(pids) == 0 {
				return []string{}, nil
			}
			return pids, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	pids := strings.Fields(stdout.String())
	if len(pids) == 0 {
		return []string{}, nil
	}
	return pids, nil
}

// PgrepOpenCodeChecker detects running OpenCode processes by exact process
// name (case-insensitive) using pgrep. It does not match arbitrary command
// lines that merely contain the word "opencode".
type PgrepOpenCodeChecker struct {
	// Executable optionally injects the pgrep path for tests. When empty,
	// production resolves pgrep only from trusted system directories.
	Executable string
	// trustedDirs is a test seam; nil uses the production trusted paths.
	trustedDirs []string
}

// Check returns PIDs of processes named opencode/OpenCode. It returns a
// non-nil empty slice when no matching process is running, and an error when
// detection cannot be performed (fail closed).
func (c PgrepOpenCodeChecker) Check(ctx context.Context) ([]string, error) {
	executable := c.Executable
	if executable == "" {
		if runtime.GOOS == "windows" {
			return checkWindowsOpenCodeProcesses(ctx)
		}
		resolved, err := resolveTrustedExecutable("pgrep", c.trustedDirs)
		if err != nil {
			return nil, fmt.Errorf("pgrep is not available: %w", err)
		}
		executable = resolved
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(timeoutCtx, executable, "-i", "-x", "opencode") // #nosec G204 -- executable is resolved from fixed trusted system directories or injected by tests.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pgrep is not available: %w", err)
		}
		if timeoutCtx.Err() == context.DeadlineExceeded {
			return nil, errors.New("OpenCode process check timed out")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if strings.TrimSpace(stdout.String()) == "" {
				if exitErr.ExitCode() == 1 {
					return []string{}, nil
				}
				msg := strings.TrimSpace(stderr.String())
				if msg != "" {
					return nil, fmt.Errorf("pgrep failed (exit %d): %s", exitErr.ExitCode(), msg)
				}
				return nil, fmt.Errorf("pgrep failed (exit %d)", exitErr.ExitCode())
			}
		} else {
			return nil, fmt.Errorf("run pgrep: %w", err)
		}
	}

	pids := strings.Fields(stdout.String())
	if len(pids) == 0 {
		return []string{}, nil
	}
	return pids, nil
}
