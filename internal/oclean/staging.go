package oclean

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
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

type stagingArea struct {
	Dir     string
	DBPath  string
	tracked []string
}

func (s *stagingArea) Track(path string) {
	if path == "" {
		return
	}
	for _, existing := range s.tracked {
		if existing == path {
			return
		}
	}
	s.tracked = append(s.tracked, path)
}

// Cleanup removes only tracked exact file paths and then the private staging
// directory. It never recursively removes directories.
func (s *stagingArea) Cleanup() error {
	var errs []error
	for i := len(s.tracked) - 1; i >= 0; i-- {
		if err := removeExactPath(s.tracked[i]); err != nil {
			errs = append(errs, err)
		}
	}
	if s.Dir != "" {
		if err := os.Remove(s.Dir); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove staging directory %q: %w", s.Dir, err))
		}
	}
	return errors.Join(errs...)
}

func removeExactPath(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func randomHex(bytesLen int) (string, error) {
	buf := make([]byte, bytesLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func createStagingArea(dbPath string) (*stagingArea, error) {
	parent := filepath.Dir(dbPath)
	base := filepath.Base(dbPath)
	dir, err := os.MkdirTemp(parent, "."+base+".oclean-stage-*")
	if err != nil {
		return nil, fmt.Errorf("create private staging directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- private staging directory must be owner-only (0700) for traversal.
		_ = os.Remove(dir)
		return nil, fmt.Errorf("set staging directory permissions: %w", err)
	}
	token, err := randomHex(12)
	if err != nil {
		_ = os.Remove(dir)
		return nil, fmt.Errorf("generate staged database name: %w", err)
	}
	sa := &stagingArea{
		Dir:    dir,
		DBPath: filepath.Join(dir, "staged-"+token+".db"),
	}
	sa.Track(sa.DBPath)
	sa.Track(sa.DBPath + "-wal")
	sa.Track(sa.DBPath + "-shm")
	sa.Track(sa.DBPath + "-journal")
	return sa, nil
}

func syncRegularFile(path string) error {
	f, err := os.Open(path) // #nosec G304 -- path is a tracked internal staged database path.
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func vacuumIntoWithProgress(ctx context.Context, sourcePath, stagedPath string, out io.Writer) error {
	if _, err := os.Lstat(stagedPath); err == nil {
		return fmt.Errorf("staged database path already exists: %s", stagedPath)
	} else if !os.IsNotExist(err) {
		return err
	}

	return withRWConn(ctx, sourcePath, func(conn *sql.Conn) error {
		pollCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(300 * time.Millisecond)
			defer ticker.Stop()

			seen := make(map[int64]struct{})
			lastLen := 0
			check := func() {
				fi, err := os.Stat(stagedPath)
				if err != nil {
					return
				}
				size := fi.Size()
				if _, ok := seen[size]; ok {
					return
				}
				seen[size] = struct{}{}
				line := fmt.Sprintf("\r    writing %s ...", fmtBytes(size))
				if l := len(line) - 1; l > lastLen {
					lastLen = l
				}
				fmt.Fprint(out, line)
			}
			check()
			for {
				select {
				case <-pollCtx.Done():
					if lastLen > 0 {
						fmt.Fprintf(out, "\r%s\r", strings.Repeat(" ", lastLen))
					}
					return
				case <-ticker.C:
					check()
				}
			}
		}()

		_, execErr := conn.ExecContext(ctx, "VACUUM INTO ?", stagedPath)
		cancel()
		wg.Wait()
		return execErr
	})
}

func stagedMode(sourceMode os.FileMode) os.FileMode {
	mode := sourceMode.Perm() & 0o600
	if mode == 0 {
		mode = 0o600
	}
	return mode
}

func prepareStagedDatabase(ctx context.Context, stagedPath string, sourceMode os.FileMode) error {
	fi, err := os.Lstat(stagedPath)
	if err != nil {
		return fmt.Errorf("stat staged database: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("staged database is not a regular file")
	}
	mode := stagedMode(sourceMode)
	if err := os.Chmod(stagedPath, mode); err != nil {
		return fmt.Errorf("set staged database permissions: %w", err)
	}

	err = withRWConn(ctx, stagedPath, func(conn *sql.Conn) error {
		autoVacuum, err := queryIntPragma(ctx, conn, "auto_vacuum")
		if err != nil {
			return fmt.Errorf("read staged auto_vacuum: %w", err)
		}
		if autoVacuum != 2 {
			if _, err := conn.ExecContext(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
				return fmt.Errorf("set staged auto_vacuum: %w", err)
			}
			if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
				return fmt.Errorf("rebuild staged database for auto_vacuum: %w", err)
			}
			autoVacuum, err = queryIntPragma(ctx, conn, "auto_vacuum")
			if err != nil {
				return fmt.Errorf("re-read staged auto_vacuum: %w", err)
			}
		}
		if autoVacuum != 2 {
			return fmt.Errorf("staged auto_vacuum = %d, want 2 (INCREMENTAL)", autoVacuum)
		}

		var journal string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&journal); err != nil {
			return fmt.Errorf("set staged journal_mode = WAL: %w", err)
		}
		if !strings.EqualFold(journal, "wal") {
			return fmt.Errorf("staged journal_mode = %q, want wal", journal)
		}
		if err := execRowsPragma(ctx, conn, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			return fmt.Errorf("checkpoint staged WAL: %w", err)
		}

		var integrity string
		if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
			return fmt.Errorf("staged integrity check: %w", err)
		}
		if !strings.EqualFold(integrity, "ok") {
			return fmt.Errorf("staged integrity_check = %q, want ok", integrity)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// A clean close normally removes WAL sidecars; explicitly clear any
	// leftovers only after the truncating checkpoint above.
	for _, sidecar := range []string{stagedPath + "-wal", stagedPath + "-shm", stagedPath + "-journal"} {
		if err := removeExactPath(sidecar); err != nil {
			return fmt.Errorf("remove staged sidecar %q: %w", sidecar, err)
		}
	}
	if err := syncRegularFile(stagedPath); err != nil {
		return fmt.Errorf("sync staged database: %w", err)
	}
	return nil
}

type schemaObject struct {
	typ     string
	name    string
	tblName string
	sql     string
}

type logicalSnapshot struct {
	schema      string
	objects     []schemaObject
	counts      string
	userVersion int64
	appID       int64
}

// normalizeSchemaSQL canonicalizes non-semantic SQL text differences that
// SQLite's VACUUM rebuild may introduce (whitespace, keyword case, trailing
// semicolon) while preserving quoted strings and identifiers.
func normalizeSchemaSQL(sqlText string) string {
	var b strings.Builder
	var quote byte
	inQuote := false
	lastSpace := true
	for i := 0; i < len(sqlText); i++ {
		c := sqlText[i]
		if inQuote {
			b.WriteByte(c)
			if quote == ']' {
				if c == ']' {
					inQuote = false
				}
				continue
			}
			if c == quote {
				if i+1 < len(sqlText) && sqlText[i+1] == quote {
					b.WriteByte(sqlText[i+1])
					i++
					continue
				}
				inQuote = false
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
			inQuote = true
			b.WriteByte(c)
			lastSpace = false
		case '[':
			quote = ']'
			inQuote = true
			b.WriteByte(c)
			lastSpace = false
		case ' ', '\t', '\n', '\r':
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		default:
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
			lastSpace = false
		}
	}
	return strings.TrimRight(strings.TrimSpace(b.String()), ";")
}

func openReadOnlyConn(ctx context.Context, dbPath string) (*sql.DB, *sql.Conn, error) {
	baseDSN, err := fileDSN(dbPath)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", baseDSN+"?mode=ro")
	if err != nil {
		return nil, nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return db, conn, nil
}

func readLogicalSnapshot(ctx context.Context, dbPath string) (*logicalSnapshot, error) {
	db, conn, err := openReadOnlyConn(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("open %q read-only: %w", dbPath, err)
	}
	defer db.Close()
	defer conn.Close()

	snap := &logicalSnapshot{}
	if snap.userVersion, err = queryIntPragma(ctx, conn, "user_version"); err != nil {
		return nil, fmt.Errorf("read user_version: %w", err)
	}
	if snap.appID, err = queryIntPragma(ctx, conn, "application_id"); err != nil {
		return nil, fmt.Errorf("read application_id: %w", err)
	}

	rows, err := conn.QueryContext(ctx, "SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY type, name")
	if err != nil {
		return nil, fmt.Errorf("read sqlite_master: %w", err)
	}
	var schema strings.Builder
	var tables []string
	for rows.Next() {
		var typ, name, tblName string
		var sqlText sql.NullString
		if err := rows.Scan(&typ, &name, &tblName, &sqlText); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan sqlite_master: %w", err)
		}
		// SQLite-internal objects (sqlite_sequence, sqlite_stat*, shadow
		// autoindexes) are managed by SQLite and may legitimately be dropped
		// or recreated by VACUUM/VACUUM INTO. User schema objects are still
		// compared in full below.
		if strings.HasPrefix(name, "sqlite_") || strings.HasPrefix(tblName, "sqlite_") {
			continue
		}
		sqlVal := "<null>"
		canonical := "<null>"
		if sqlText.Valid {
			sqlVal = sqlText.String
			canonical = normalizeSchemaSQL(sqlText.String)
		}
		fmt.Fprintf(&schema, "%s\x00%s\x00%s\x00%s\n", typ, name, tblName, canonical)
		snap.objects = append(snap.objects, schemaObject{typ: typ, name: name, tblName: tblName, sql: sqlVal})
		if typ == "table" {
			tables = append(tables, name)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("read sqlite_master rows: %w", err)
	}
	_ = rows.Close()
	sort.Strings(tables)
	snap.schema = schema.String()

	var counts strings.Builder
	for _, table := range tables {
		quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		var count int64
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoted).Scan(&count); err != nil {
			return nil, fmt.Errorf("count rows in %q: %w", table, err)
		}
		fmt.Fprintf(&counts, "%s\x00%d\n", table, count)
	}
	snap.counts = counts.String()
	return snap, nil
}

func verifyLogicalParity(ctx context.Context, sourcePath, stagedPath string) error {
	source, err := readLogicalSnapshot(ctx, sourcePath)
	if err != nil {
		return err
	}
	staged, err := readLogicalSnapshot(ctx, stagedPath)
	if err != nil {
		return err
	}
	if source.userVersion != staged.userVersion {
		return fmt.Errorf("user_version mismatch: source=%d staged=%d", source.userVersion, staged.userVersion)
	}
	if source.appID != staged.appID {
		return fmt.Errorf("application_id mismatch: source=%d staged=%d", source.appID, staged.appID)
	}
	if source.schema != staged.schema {
		sourceObjects := make(map[string]schemaObject, len(source.objects))
		for _, obj := range source.objects {
			sourceObjects[obj.typ+"\x00"+obj.name] = obj
		}
		stagedObjects := make(map[string]schemaObject, len(staged.objects))
		for _, obj := range staged.objects {
			stagedObjects[obj.typ+"\x00"+obj.name] = obj
		}
		for _, obj := range source.objects {
			key := obj.typ + "\x00" + obj.name
			other, ok := stagedObjects[key]
			if !ok {
				return fmt.Errorf("sqlite_master schema mismatch between source and staged database: missing %s %q in staged database", obj.typ, obj.name)
			}
			if obj.tblName != other.tblName || normalizeSchemaSQL(obj.sql) != normalizeSchemaSQL(other.sql) {
				return fmt.Errorf("sqlite_master schema mismatch between source and staged database: %s %q differs (source=%q, staged=%q)", obj.typ, obj.name, obj.sql, other.sql)
			}
		}
		for _, obj := range staged.objects {
			key := obj.typ + "\x00" + obj.name
			if _, ok := sourceObjects[key]; !ok {
				return fmt.Errorf("sqlite_master schema mismatch between source and staged database: unexpected %s %q in staged database", obj.typ, obj.name)
			}
		}
		return fmt.Errorf("sqlite_master schema mismatch between source and staged database")
	}
	if source.counts != staged.counts {
		return fmt.Errorf("table row-count mismatch between source and staged database")
	}
	return nil
}

func verifyStagedSize(sourceSize, sourcePageSize, stagedSize int64) error {
	if stagedSize <= 0 {
		return fmt.Errorf("staged database is empty")
	}
	// Rebuilding a non-bloated database to enable incremental auto_vacuum can
	// add a few header pages; allow that small overhead while still rejecting a
	// full-size duplicate of a bloated source.
	overhead := sourcePageSize * 4
	if overhead < 0 {
		overhead = 0
	}
	if sourceSize > 0 && stagedSize > sourceSize+overhead {
		return fmt.Errorf("staged database size %d exceeds source size %d", stagedSize, sourceSize)
	}
	return nil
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

func chooseBackupPath(dbPath, timestamp string) (string, error) {
	base := fmt.Sprintf("%s.backup.%s", dbPath, timestamp)
	candidate := base
	for i := 1; i <= 100; i++ {
		_, err := os.Lstat(candidate)
		if os.IsNotExist(err) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s.%d", base, i)
	}
	return "", fmt.Errorf("could not find an unused backup path for %s", base)
}

// restoreSidecar removes a WAL/SHM sidecar, retrying briefly on Windows where
// another handle may delay deletion.
func removeSidecarPath(path string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		err = os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if runtime.GOOS != "windows" {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

func removeDBSidecars(dbPath string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := removeSidecarPath(dbPath + suffix); err != nil {
			return fmt.Errorf("remove %s%s: %w", dbPath, suffix, err)
		}
	}
	return nil
}

func verifySwappedDatabase(ctx context.Context, dbPath string) error {
	var integrity, journal string
	var autoVacuum int64
	err := withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
			return fmt.Errorf("final integrity check: %w", err)
		}
		if !strings.EqualFold(integrity, "ok") {
			return fmt.Errorf("final integrity check failed: %s", integrity)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
			return fmt.Errorf("read final auto_vacuum: %w", err)
		}
		if autoVacuum != 2 {
			return fmt.Errorf("final auto_vacuum = %d, want 2 (INCREMENTAL)", autoVacuum)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
			return fmt.Errorf("read final journal_mode: %w", err)
		}
		if !strings.EqualFold(journal, "wal") {
			return fmt.Errorf("final journal_mode = %q, want wal", journal)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Opening in WAL mode can leave empty sidecars after close; a healthy
	// database needs only the main file until OpenCode opens it again.
	return removeDBSidecars(dbPath)
}

type stagedSwapParams struct {
	DBPath     string
	SourceMode os.FileMode
	Timestamp  string
	NoBackup   bool
	Staging    *stagingArea
	Swap       SwapHelper
}

func performStagedSwap(ctx context.Context, p stagedSwapParams) (string, error) {
	if p.Swap == nil {
		p.Swap = PlatformSwapHelper{}
	}
	markerPath := SwapRecoveryMarkerPath(p.DBPath)
	backupPath := ""
	if !p.NoBackup {
		var err error
		backupPath, err = chooseBackupPath(p.DBPath, p.Timestamp)
		if err != nil {
			return "", &RunError{Kind: ErrBackupFailed, Path: p.DBPath, Err: err, Message: fmt.Sprintf("Could not reserve backup path: %v", err)}
		}
	}
	oldMainPath := ""
	if p.NoBackup {
		oldMainPath = filepath.Join(p.Staging.Dir, "old-main.db")
		p.Staging.Track(oldMainPath)
		p.Staging.Track(oldMainPath + "-wal")
		p.Staging.Track(oldMainPath + "-shm")
	}

	marker := swapRecoveryMarker{
		Version:    swapMarkerVersion,
		Phase:      "prepared",
		DBPath:     p.DBPath,
		BackupPath: backupPath,
		StagedPath: p.Staging.DBPath,
		OldMain:    oldMainPath,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeSwapMarker(markerPath, marker); err != nil {
		return "", &RunError{Kind: ErrSwapFailed, Path: markerPath, Err: err, Message: fmt.Sprintf("Failed to write swap recovery marker: %v", err)}
	}
	abortPreRename := func(err error) (string, error) {
		_ = removeSwapMarker(markerPath, p.Swap)
		_ = p.Staging.Cleanup()
		return "", err
	}
	if err := removeDBSidecars(p.DBPath); err != nil {
		return abortPreRename(&RunError{Kind: ErrSwapFailed, Path: p.DBPath, Err: err, Message: fmt.Sprintf("Failed to remove stale WAL sidecars: %v", err)})
	}

	exchangeErr := p.Swap.Exchange(p.DBPath, p.Staging.DBPath)
	if exchangeErr == nil {
		// Atomic exchange: main is now the compacted staged DB; the old main
		// sits at the staged path.
		if !p.NoBackup {
			if err := p.Swap.RenameNoReplace(p.Staging.DBPath, backupPath); err != nil {
				rollbackErr := p.Swap.Exchange(p.DBPath, p.Staging.DBPath)
				if rollbackErr != nil {
					return "", &RunError{
						Kind: ErrSwapRecovery,
						Path: p.DBPath,
						Err:  errors.Join(err, rollbackErr),
						Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
							fmt.Sprintf("  Rollback also failed: %v\n", rollbackErr),
					}
				}
				return abortPreRename(&RunError{Kind: ErrBackupFailed, Path: backupPath, Err: err, Message: fmt.Sprintf("Failed to finalize backup path: %v", err)})
			}
			if err := os.Chmod(backupPath, stagedMode(p.SourceMode)); err != nil {
				rbRename := p.Swap.RenameNoReplace(backupPath, p.Staging.DBPath)
				var rbErr error
				if rbRename == nil {
					rbErr = p.Swap.Exchange(p.DBPath, p.Staging.DBPath)
				} else {
					rbErr = rbRename
				}
				if rbErr != nil {
					return "", &RunError{
						Kind: ErrSwapRecovery,
						Path: backupPath,
						Err:  errors.Join(err, rbErr),
						Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
							fmt.Sprintf("  Rollback also failed: %v\n", rbErr),
					}
				}
				return abortPreRename(&RunError{Kind: ErrBackupFailed, Path: backupPath, Err: err, Message: fmt.Sprintf("Failed to set backup permissions: %v", err)})
			}
		}
		if err := verifySwappedDatabase(ctx, p.DBPath); err != nil {
			return "", &RunError{
				Kind: ErrSwapRecovery,
				Path: p.DBPath,
				Err:  err,
				Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
					fmt.Sprintf("  Final verification failed: %v\n", err),
			}
		}
		if p.NoBackup {
			if err := removeExactPath(p.Staging.DBPath); err != nil {
				return "", &RunError{Kind: ErrSwapFailed, Path: p.Staging.DBPath, Err: err, Message: fmt.Sprintf("Failed to remove previous database: %v", err)}
			}
		}
		if err := removeSwapMarker(markerPath, p.Swap); err != nil {
			return "", &RunError{Kind: ErrSwapFailed, Path: markerPath, Err: err, Message: fmt.Sprintf("Failed to remove swap recovery marker: %v", err)}
		}
		if err := p.Staging.Cleanup(); err != nil {
			return backupPath, &RunError{Kind: ErrStagingFailed, Path: p.Staging.Dir, Err: err, Message: fmt.Sprintf("Failed to clean up staging artifacts: %v", err)}
		}
		return backupPath, nil
	}
	if !isExchangeUnsupported(exchangeErr) {
		return abortPreRename(&RunError{Kind: ErrSwapFailed, Path: p.DBPath, Err: exchangeErr, Message: fmt.Sprintf("Atomic swap failed: %v", exchangeErr)})
	}

	// Two-step fallback (also the primary path on Windows): rename main to
	// its preserved location, then rename the verified staged DB into place.
	preservedPath := backupPath
	if p.NoBackup {
		preservedPath = oldMainPath
	}
	if err := p.Swap.RenameNoReplace(p.DBPath, preservedPath); err != nil {
		kind := ErrSwapFailed
		message := fmt.Sprintf("Failed to move original database aside: %v", err)
		if !p.NoBackup {
			kind = ErrBackupFailed
			message = fmt.Sprintf("Failed to create backup: %v", err)
		}
		return abortPreRename(&RunError{Kind: kind, Path: preservedPath, Err: err, Message: message})
	}
	if !p.NoBackup {
		if err := os.Chmod(preservedPath, stagedMode(p.SourceMode)); err != nil {
			rollbackErr := p.Swap.RenameNoReplace(preservedPath, p.DBPath)
			if rollbackErr != nil {
				return "", &RunError{
					Kind: ErrSwapRecovery,
					Path: p.DBPath,
					Err:  errors.Join(err, rollbackErr),
					Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
						fmt.Sprintf("  Automatic rollback failed: %v\n", rollbackErr),
				}
			}
			return abortPreRename(&RunError{Kind: ErrBackupFailed, Path: preservedPath, Err: err, Message: fmt.Sprintf("Failed to set backup permissions: %v", err)})
		}
	}
	if err := p.Swap.RenameNoReplace(p.Staging.DBPath, p.DBPath); err != nil {
		rollbackErr := p.Swap.RenameNoReplace(preservedPath, p.DBPath)
		if rollbackErr != nil {
			return "", &RunError{
				Kind: ErrSwapRecovery,
				Path: p.DBPath,
				Err:  errors.Join(err, rollbackErr),
				Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
					fmt.Sprintf("  Automatic rollback failed: %v\n", rollbackErr),
			}
		}
		return abortPreRename(&RunError{Kind: ErrSwapFailed, Path: p.DBPath, Err: err, Message: fmt.Sprintf("Failed to rename staged database into place: %v", err)})
	}
	if err := verifySwappedDatabase(ctx, p.DBPath); err != nil {
		return "", &RunError{
			Kind: ErrSwapRecovery,
			Path: p.DBPath,
			Err:  err,
			Message: swapRecoveryMessage(p.DBPath, markerPath, &marker, nil) +
				fmt.Sprintf("  Final verification failed: %v\n", err),
		}
	}
	if p.NoBackup {
		if err := removeExactPath(preservedPath); err != nil {
			return "", &RunError{Kind: ErrSwapFailed, Path: preservedPath, Err: err, Message: fmt.Sprintf("Failed to remove previous database: %v", err)}
		}
	}
	if err := removeSwapMarker(markerPath, p.Swap); err != nil {
		return "", &RunError{Kind: ErrSwapFailed, Path: markerPath, Err: err, Message: fmt.Sprintf("Failed to remove swap recovery marker: %v", err)}
	}
	if err := p.Staging.Cleanup(); err != nil {
		return backupPath, &RunError{Kind: ErrStagingFailed, Path: p.Staging.Dir, Err: err, Message: fmt.Sprintf("Failed to clean up staging artifacts: %v", err)}
	}
	return backupPath, nil
}
