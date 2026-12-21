package oclean

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const swapMarkerVersion = 1

// SwapRecoveryMarkerPath returns the sidecar marker path used to detect an
// incomplete staged swap on the next run.
func SwapRecoveryMarkerPath(dbPath string) string {
	return dbPath + ".oclean-recovery"
}

type swapRecoveryMarker struct {
	Version    int    `json:"version"`
	Phase      string `json:"phase"`
	DBPath     string `json:"db_path"`
	BackupPath string `json:"backup_path,omitempty"`
	StagedPath string `json:"staged_path,omitempty"`
	OldMain    string `json:"old_main_path,omitempty"`
	CreatedAt  string `json:"created_at"`
}

func writeSwapMarker(path string, marker swapRecoveryMarker) error {
	data, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- path is the recovery marker derived from the CLI-selected database path.
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cleanup = false
	return platformSyncDir(filepath.Dir(path))
}

func readSwapMarker(path string) (*swapRecoveryMarker, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("recovery marker is a symlink")
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("recovery marker is not a regular file")
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path is the recovery marker derived from the CLI-selected database path.
	if err != nil {
		return nil, err
	}
	var marker swapRecoveryMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		return nil, err
	}
	return &marker, nil
}

func removeSwapMarker(path string, swap SwapHelper) error {
	if err := removeExactPath(path); err != nil {
		return err
	}
	return swap.SyncDir(filepath.Dir(path))
}

func firstExistingPath(paths ...string) string {
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return path
		}
	}
	return ""
}

func swapRecoveryMessage(dbPath, markerPath string, marker *swapRecoveryMarker, parseErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Swap recovery required: incomplete swap marker found at %s.\n", markerPath)
	b.WriteString("  Refusing to run vacuum until recovery is complete. Do not start OpenCode.\n")
	if parseErr != nil {
		fmt.Fprintf(&b, "  The marker could not be parsed: %v\n", parseErr)
		b.WriteString("  Inspect the database and backup paths manually before removing the marker.\n")
		return b.String()
	}
	if marker.Version != swapMarkerVersion {
		fmt.Fprintf(&b, "  Unknown marker version %d.\n", marker.Version)
	}
	fmt.Fprintf(&b, "  Marker phase: %s\n", marker.Phase)
	fmt.Fprintf(&b, "  Database:     %s\n", dbPath)
	if marker.BackupPath != "" {
		fmt.Fprintf(&b, "  Backup:       %s\n", marker.BackupPath)
	} else {
		b.WriteString("  Backup:       (not recorded)\n")
	}
	if marker.StagedPath != "" {
		fmt.Fprintf(&b, "  Staged DB:    %s\n", marker.StagedPath)
	}
	if marker.OldMain != "" {
		fmt.Fprintf(&b, "  Previous DB:  %s\n", marker.OldMain)
	}
	b.WriteString("  Recovery steps (with OpenCode fully closed):\n")
	b.WriteString("  1. Check that the current database opens cleanly, or restore the preserved database:\n")
	restoreSource := firstExistingPath(marker.BackupPath, marker.OldMain, marker.StagedPath)
	if restoreSource == "" {
		// None of the recorded files currently exists; still show the most
		// likely recorded source so the operator knows what to look for.
		for _, candidate := range []string{marker.BackupPath, marker.OldMain, marker.StagedPath} {
			if candidate != "" {
				restoreSource = candidate
				break
			}
		}
	}
	if restoreSource != "" {
		fmt.Fprintf(&b, "       cp %q %q\n", restoreSource, dbPath)
	} else {
		b.WriteString("       (no recorded backup path; inspect the database manually)\n")
	}
	b.WriteString("  2. After verifying the database, remove the marker:\n")
	fmt.Fprintf(&b, "       rm %q\n", markerPath)
	return b.String()
}

func checkSwapRecovery(dbPath string) error {
	markerPath := SwapRecoveryMarkerPath(dbPath)
	marker, err := readSwapMarker(markerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return &RunError{
			Kind:    ErrSwapRecovery,
			Path:    dbPath,
			Err:     err,
			Message: swapRecoveryMessage(dbPath, markerPath, nil, err),
		}
	}
	return &RunError{
		Kind:    ErrSwapRecovery,
		Path:    dbPath,
		Message: swapRecoveryMessage(dbPath, markerPath, marker, nil),
	}
}
