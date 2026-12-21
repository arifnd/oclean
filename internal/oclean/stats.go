package oclean

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const dataSizeExpr = "LENGTH(CAST(data AS BLOB))"

var payloadKeys = []string{"message", "part", "event"}
var countKeys = []string{"session", "event_sequence", "project"}
var extraCountKeys = []string{"todo", "workspace"}

type historyTables struct {
	Session string
	Message string
	Part    string
}

var historyV1 = historyTables{Session: "session", Message: "message", Part: "part"}
var historyV2 = historyTables{Session: "session_v2", Message: "session_message", Part: "session_part"}

func historyTablesFor(generation string) historyTables {
	if generation == "2.x" {
		return historyV2
	}
	return historyV1
}

// PayloadStats holds size statistics for a payload table.
type PayloadStats struct {
	DataRows  int64
	DataAvg   int64
	DataMax   int64
	DataTotal int64
}

// SessionAgeBucket is one age-range bucket of sessions.
type SessionAgeBucket struct {
	Bucket string
	Count  int64
}

// MessageStat describes a large message record.
type MessageStat struct {
	ID        string
	SessionID string
	Size      int64
	Created   string
}

// Stats is a read-only snapshot of database health and history statistics.
type Stats struct {
	DBPath          string
	FileSize        int64
	Generation      string
	PageSize        int64
	PageCount       int64
	FreelistCount   int64
	AutoVacuum      int
	JournalMode     string
	ForeignKeys     int
	FreelistBytes   int64
	TotalBytes      int64
	LiveBytes       int64
	FreelistPct     float64
	Rows            map[string]int64
	Payloads        map[string]PayloadStats
	SessionAge      []SessionAgeBucket
	SessionOldest   string
	SessionNewest   string
	LargestMessages []MessageStat
}

// TableName resolves a logical history key (session, message, part) to the
// physical table name for the detected generation.
func (s *Stats) TableName(key string) (string, bool) {
	h := historyTablesFor(s.Generation)
	switch key {
	case "session":
		return h.Session, true
	case "message":
		return h.Message, true
	case "part":
		return h.Part, true
	}
	return key, false
}

// CollectStats reads a consistent, read-only snapshot of the database at
// dbPath. Warnings are written to warn when it is non-nil.
func CollectStats(ctx context.Context, dbPath string, warn io.Writer) (*Stats, error) {
	if warn == nil {
		warn = io.Discard
	}
	warnf := func(format string, args ...any) {
		fmt.Fprintf(warn, "  warning: "+format+"\n", args...)
	}

	fi, err := os.Stat(dbPath)
	if err != nil {
		return nil, fmt.Errorf("stat database %q: %w", dbPath, err)
	}

	baseDSN, err := fileDSN(dbPath)
	if err != nil {
		return nil, err
	}
	dsn := baseDSN + "?mode=ro"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database %q: %w", dbPath, err)
	}
	defer db.Close()

	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect database %q: %w", dbPath, err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return nil, fmt.Errorf("begin read transaction: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	}()

	tables, err := listTables(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	generation := "1.x"
	if tables[historyV2.Session] {
		generation = "2.x"
	}
	history := historyTablesFor(generation)

	stats := &Stats{
		DBPath:          dbPath,
		FileSize:        fi.Size(),
		Generation:      generation,
		Rows:            make(map[string]int64),
		Payloads:        make(map[string]PayloadStats),
		SessionAge:      []SessionAgeBucket{},
		LargestMessages: []MessageStat{},
	}

	if stats.PageSize, err = queryIntPragma(ctx, conn, "page_size"); err != nil {
		return nil, fmt.Errorf("read page_size: %w", err)
	}
	if stats.PageCount, err = queryIntPragma(ctx, conn, "page_count"); err != nil {
		return nil, fmt.Errorf("read page_count: %w", err)
	}
	if stats.FreelistCount, err = queryIntPragma(ctx, conn, "freelist_count"); err != nil {
		return nil, fmt.Errorf("read freelist_count: %w", err)
	}
	autoVacuum, err := queryIntPragma(ctx, conn, "auto_vacuum")
	if err != nil {
		return nil, fmt.Errorf("read auto_vacuum: %w", err)
	}
	stats.AutoVacuum = int(autoVacuum)
	if stats.JournalMode, err = queryStringPragma(ctx, conn, "journal_mode"); err != nil {
		return nil, fmt.Errorf("read journal_mode: %w", err)
	}
	foreignKeys, err := queryIntPragma(ctx, conn, "foreign_keys")
	if err != nil {
		return nil, fmt.Errorf("read foreign_keys: %w", err)
	}
	stats.ForeignKeys = int(foreignKeys)

	stats.FreelistBytes = stats.FreelistCount * stats.PageSize
	stats.TotalBytes = stats.PageCount * stats.PageSize
	stats.LiveBytes = (stats.PageCount - stats.FreelistCount) * stats.PageSize
	if stats.PageCount > 0 {
		stats.FreelistPct = float64(stats.FreelistCount) / float64(stats.PageCount) * 100
	}

	keys := make([]string, 0, len(countKeys)+len(payloadKeys)+len(extraCountKeys))
	keys = append(keys, countKeys...)
	keys = append(keys, payloadKeys...)
	keys = append(keys, extraCountKeys...)

	payloadSet := make(map[string]bool, len(payloadKeys))
	for _, k := range payloadKeys {
		payloadSet[k] = true
	}

	for _, key := range keys {
		table, mapped := history.lookup(key)
		if !tables[table] {
			if mapped {
				warnf("missing %s table '%s'", generation, table)
			}
			continue
		}

		if payloadSet[key] {
			query := fmt.Sprintf( // #nosec G201 -- identifiers come from the fixed internal schema allowlist, not user input.
				`SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(MAX(size), 0)
				 FROM (SELECT %s AS size FROM %s)`,
				dataSizeExpr, table,
			)
			var count, total, largest int64
			if err := conn.QueryRowContext(ctx, query).Scan(&count, &total, &largest); err != nil {
				warnf("could not read '%s' statistics", table)
				continue
			}
			divisor := count
			if divisor < 1 {
				divisor = 1
			}
			stats.Rows[key] = count
			stats.Payloads[key] = PayloadStats{
				DataRows:  count,
				DataAvg:   total / divisor,
				DataMax:   largest,
				DataTotal: total,
			}
			continue
		}

		var count int64
		if err := conn.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			warnf("could not read '%s' statistics", table)
			continue
		}
		stats.Rows[key] = count
	}

	// Session age buckets.
	ageQuery := fmt.Sprintf(`SELECT CASE
		 WHEN julianday('now') - julianday(datetime(time_created/1000, 'unixepoch')) < 7  THEN '0–7 days'
		 WHEN julianday('now') - julianday(datetime(time_created/1000, 'unixepoch')) < 30 THEN '7–30 days'
		 WHEN julianday('now') - julianday(datetime(time_created/1000, 'unixepoch')) < 60 THEN '30–60 days'
		 WHEN julianday('now') - julianday(datetime(time_created/1000, 'unixepoch')) < 90 THEN '60–90 days'
		 ELSE '90+ days'
	       END AS bucket,
	       COUNT(*) AS n
	FROM %s
	WHERE time_created IS NOT NULL
	GROUP BY bucket
	ORDER BY MIN(julianday('now') - julianday(datetime(time_created/1000, 'unixepoch')))`, history.Session)
	if buckets, err := collectSessionAge(ctx, conn, ageQuery); err != nil {
		warnf("session dates unavailable")
	} else {
		stats.SessionAge = buckets
	}

	// Session date range.
	stats.SessionOldest = "?"
	stats.SessionNewest = "?"
	rangeQuery := fmt.Sprintf(`SELECT datetime(MIN(time_created)/1000, 'unixepoch') AS oldest,
	       datetime(MAX(time_created)/1000, 'unixepoch') AS newest
	FROM %s WHERE time_created IS NOT NULL`, history.Session) // #nosec G201 -- identifiers come from the fixed internal schema allowlist, not user input.
	var oldest, newest sql.NullString
	if err := conn.QueryRowContext(ctx, rangeQuery).Scan(&oldest, &newest); err == nil {
		if oldest.Valid {
			stats.SessionOldest = oldest.String
		}
		if newest.Valid {
			stats.SessionNewest = newest.String
		}
	}

	// Top 5 largest messages.
	messages, err := collectLargestMessages(ctx, conn, history.Message)
	if err != nil {
		warnf("largest messages unavailable")
	} else {
		stats.LargestMessages = messages
	}

	return stats, nil
}

func (h historyTables) lookup(key string) (string, bool) {
	switch key {
	case "session":
		return h.Session, true
	case "message":
		return h.Message, true
	case "part":
		return h.Part, true
	}
	return key, false
}

func fileDSN(dbPath string) (string, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return "", fmt.Errorf("resolve database path %q: %w", dbPath, err)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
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

func collectSessionAge(ctx context.Context, conn *sql.Conn, query string) ([]SessionAgeBucket, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := []SessionAgeBucket{}
	for rows.Next() {
		var b SessionAgeBucket
		if err := rows.Scan(&b.Bucket, &b.Count); err != nil {
			return nil, err
		}
		buckets = append(buckets, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buckets, nil
}

func collectLargestMessages(ctx context.Context, conn *sql.Conn, messageTable string) ([]MessageStat, error) {
	colRows, err := conn.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", messageTable))
	if err != nil {
		return nil, err
	}
	columns := make(map[string]bool)
	for colRows.Next() {
		var cid, notNull, pk int64
		var name, typ string
		var dflt sql.NullString
		if err := colRows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			_ = colRows.Close()
			return nil, err
		}
		columns[name] = true
	}
	if err := colRows.Err(); err != nil {
		_ = colRows.Close()
		return nil, err
	}
	_ = colRows.Close()

	createdExpr := "CASE WHEN json_valid(data) THEN json_extract(data, '$.time.created') END"
	if columns["time_created"] {
		createdExpr = "time_created"
	}

	query := fmt.Sprintf( // #nosec G201 -- identifiers come from the fixed internal schema allowlist, not user input.
		`SELECT id, session_id, %s AS size,
	       datetime((%s)/1000, 'unixepoch') AS created
	FROM %s
	ORDER BY size DESC, id
	LIMIT 5`, dataSizeExpr, createdExpr, messageTable)

	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	messages := []MessageStat{}
	for rows.Next() {
		var id, sessionID, created sql.NullString
		var size sql.NullInt64
		if err := rows.Scan(&id, &sessionID, &size, &created); err != nil {
			return nil, err
		}
		m := MessageStat{
			ID:        id.String,
			SessionID: sessionID.String,
			Size:      size.Int64,
		}
		if created.Valid {
			m.Created = created.String
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return messages, nil
}
