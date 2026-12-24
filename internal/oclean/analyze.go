package oclean

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

func (r *Runner) runAnalyze(ctx context.Context, opts analyzeOptions) error {
	start := time.Now()
	dbPath := r.effectivePath(opts.path)
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			return &RunError{
				Kind:    ErrDatabaseNotFound,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Database not found: %s", dbPath),
			}
		}
		return &RunError{
			Kind:    ErrDatabaseAccess,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Cannot access database %s: %v", dbPath, err),
		}
	}

	stats, err := CollectStats(ctx, dbPath, r.Err)
	if err != nil {
		return &RunError{
			Kind:    ErrDatabaseRead,
			Path:    dbPath,
			Err:     err,
			Message: fmt.Sprintf("Failed to read database: %v", err),
		}
	}

	if opts.json {
		if err := writeAnalyzeJSON(r.Out, stats); err != nil {
			return &RunError{
				Kind:    ErrDatabaseRead,
				Path:    dbPath,
				Err:     err,
				Message: fmt.Sprintf("Failed to write JSON report: %v", err),
			}
		}
		return nil
	}

	r.renderReport(stats, time.Since(start))
	return nil
}

func (r *Runner) renderReport(s *Stats, elapsed time.Duration) {
	fmt.Fprintln(r.Out)
	fmt.Fprintln(r.Out, r.c("bold", "OpenCode Database Health Report"))
	fmt.Fprintln(r.Out, r.hr())
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Path", s.DBPath)
	fmt.Fprintf(r.Out, "  %-14s: OpenCode %s (including child sessions)\n", "History", s.Generation)
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "File size", fmtBytes(s.FileSize))
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Page size", fmtBytes(s.PageSize))
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Page count", formatInt(s.PageCount))
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Journal mode", s.JournalMode)
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Auto-vacuum", autoVacuumLabel(s.AutoVacuum))
	foreignKeys := "OFF"
	if s.ForeignKeys != 0 {
		foreignKeys = "ON"
	}
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Foreign keys", foreignKeys)
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Elapsed time", formatDuration(elapsed))
	fmt.Fprintln(r.Out)

	// Storage breakdown.
	fmt.Fprintln(r.Out, r.c("bold", "Storage"))
	fmt.Fprintln(r.Out, r.hr())
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Live data", fmtBytes(s.LiveBytes))
	fmt.Fprintf(r.Out, "  %-14s: %s  (%.0f%% of file)\n", "Freelist", fmtBytes(s.FreelistBytes), s.FreelistPct)
	switch {
	case s.FreelistPct > 20:
		fmt.Fprintf(r.Out, "  %s\n", r.c("yellow", "↳ VACUUM would reclaim ~"+fmtBytes(s.FreelistBytes)))
		fmt.Fprintf(r.Out, "  %s\n", r.c("yellow", "↳ Estimated result:  ~"+fmtBytes(s.LiveBytes)))
	case s.FreelistPct > 5:
		fmt.Fprintf(r.Out, "  %s\n", r.c("dim", "↳ VACUUM would reclaim ~"+fmtBytes(s.FreelistBytes)))
	default:
		fmt.Fprintf(r.Out, "  %s\n", r.c("dim", "↳ Freelist is already small. VACUUM not urgently needed."))
	}
	fmt.Fprintln(r.Out)

	// Table summary.
	fmt.Fprintln(r.Out, r.c("bold", "Tables"))
	fmt.Fprintln(r.Out, r.hr())
	fmt.Fprintf(r.Out, "  %-18s %8s  %10s  %10s  %10s\n", "Table", "Rows", "Data size", "Avg row", "Max row")
	fmt.Fprintf(r.Out, "  %s %s  %s  %s  %s\n",
		strings.Repeat("─", 18), strings.Repeat("─", 8),
		strings.Repeat("─", 10), strings.Repeat("─", 10), strings.Repeat("─", 10))

	payloadSet := make(map[string]bool, len(payloadKeys))
	for _, key := range payloadKeys {
		payloadSet[key] = true
	}
	reportKeys := make([]string, 0, len(payloadKeys)+len(countKeys))
	reportKeys = append(reportKeys, payloadKeys...)
	reportKeys = append(reportKeys, countKeys...)
	for _, key := range reportKeys {
		table, mapped := s.TableName(key)
		rows, ok := s.Rows[key]
		if !ok {
			if mapped {
				fmt.Fprintf(r.Out, "  %-18s %8s\n", table, "N/A")
			}
			continue
		}
		line := fmt.Sprintf("  %-18s %8s", table, formatInt(rows))
		if payloadSet[key] {
			p := s.Payloads[key]
			for _, value := range []int64{p.DataTotal, p.DataAvg, p.DataMax} {
				line += fmt.Sprintf("  %10s", fmtBytes(value))
			}
		}
		fmt.Fprintln(r.Out, line)
	}
	fmt.Fprintln(r.Out)

	// Sessions.
	fmt.Fprintln(r.Out, r.c("bold", "Sessions"))
	fmt.Fprintln(r.Out, r.hr())
	total := "N/A"
	if rows, ok := s.Rows["session"]; ok {
		total = fmt.Sprintf("%d", rows)
	}
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Total", total)
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Oldest", s.SessionOldest)
	fmt.Fprintf(r.Out, "  %-14s: %s\n", "Newest", s.SessionNewest)
	if len(s.SessionAge) > 0 {
		fmt.Fprintln(r.Out, "  Age distribution:")
		for _, bucket := range s.SessionAge {
			n := bucket.Count
			if n > 60 {
				n = 60
			}
			if n < 0 {
				n = 0
			}
			bar := strings.Repeat("█", int(n))
			fmt.Fprintf(r.Out, "    %-12s %4d  %s\n", bucket.Bucket, bucket.Count, r.c("dim", bar))
		}
	}
	fmt.Fprintln(r.Out)

	// Largest objects.
	if len(s.LargestMessages) > 0 {
		fmt.Fprintln(r.Out, r.c("bold", "Largest Messages"))
		fmt.Fprintln(r.Out, r.hr())
		for _, msg := range s.LargestMessages {
			created := msg.Created
			if created == "" {
				created = "?"
			}
			fmt.Fprintf(r.Out, "  %10s  %s  %s  %s\n",
				fmtBytes(msg.Size), truncateRunes(msg.ID, 24), truncateRunes(msg.SessionID, 24), created)
		}
		fmt.Fprintln(r.Out)
	}
}

func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
