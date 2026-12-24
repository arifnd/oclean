package oclean

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

func fileDSN(dbPath string) (string, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return "", fmt.Errorf("resolve database path %q: %w", dbPath, err)
	}
	slashPath := filepath.ToSlash(abs)
	if filepath.VolumeName(abs) != "" && !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := url.URL{Scheme: "file", Path: slashPath}
	return u.String(), nil
}

func listTables(ctx context.Context, conn *sql.Conn) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tables := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tables, nil
}

func queryIntPragma(ctx context.Context, conn *sql.Conn, name string) (int64, error) {
	var v int64
	if err := conn.QueryRowContext(ctx, "PRAGMA "+name).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

func queryStringPragma(ctx context.Context, conn *sql.Conn, name string) (string, error) {
	var v string
	if err := conn.QueryRowContext(ctx, "PRAGMA "+name).Scan(&v); err != nil {
		return "", err
	}
	return v, nil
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

func withRWConn(ctx context.Context, dbPath string, fn func(*sql.Conn) error) error {
	baseDSN, err := fileDSN(dbPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", baseDSN+"?mode=rw")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		return err
	}
	return fn(conn)
}

func execRowsPragma(ctx context.Context, conn *sql.Conn, statement string) error {
	rows, err := conn.QueryContext(ctx, statement)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func checkpointWAL(ctx context.Context, dbPath string) error {
	return withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		return execRowsPragma(ctx, conn, "PRAGMA wal_checkpoint(TRUNCATE)")
	})
}

func integrityCheck(ctx context.Context, dbPath string) (string, error) {
	var result string
	err := withRWConn(ctx, dbPath, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result)
	})
	return result, err
}
