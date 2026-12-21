package oclean

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

var colorCodes = map[string]string{
	"reset":  "\033[0m",
	"bold":   "\033[1m",
	"dim":    "\033[2m",
	"red":    "\033[31m",
	"green":  "\033[32m",
	"yellow": "\033[33m",
	"cyan":   "\033[36m",
}

func (r *Runner) c(name, text string) string {
	if !r.Color {
		return text
	}
	return colorCodes[name] + text + colorCodes["reset"]
}

func (r *Runner) hr() string {
	return r.c("dim", strings.Repeat("─", 58))
}

func (r *Runner) fail(msg string) {
	fmt.Fprintf(r.Err, "\n%s %s\n", r.c("red", "✗"), msg)
}

func (r *Runner) ok(msg string) {
	fmt.Fprintf(r.Out, "  %s %s\n", r.c("green", "✓"), msg)
}

func (r *Runner) info(msg string) {
	fmt.Fprintf(r.Out, "  %s\n", msg)
}

// fmtBytesUint formats an unsigned byte count without risking int64 overflow.
func fmtBytesUint(n uint64) string {
	switch {
	case n >= 1<<60:
		return fmt.Sprintf("%.1f EB", float64(n)/float64(1<<60))
	case n >= 1<<50:
		return fmt.Sprintf("%.1f PB", float64(n)/float64(1<<50))
	case n >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(n)/float64(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// fmtBytes formats a byte count in a human-readable form.
func fmtBytes(n int64) string {
	switch {
	case n >= 1024*1024*1024:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1024*1024*1024))
	case n >= 1024*1024:
		return fmt.Sprintf("%.0f MB", float64(n)/float64(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.0f KB", float64(n)/float64(1024))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func autoVacuumLabel(mode int) string {
	switch mode {
	case 0:
		return "OFF (NONE)"
	case 1:
		return "FULL"
	case 2:
		return "INCREMENTAL"
	default:
		return fmt.Sprintf("UNKNOWN (%d)", mode)
	}
}

// formatInt formats an integer with comma thousands separators.
func formatInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	lead := len(s) % 3
	if lead > 0 {
		b.WriteString(s[:lead])
		if len(s) > lead {
			b.WriteByte(',')
		}
	}
	for i := lead; i < len(s); i += 3 {
		if i > lead {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// formatDuration renders an elapsed duration in a compact human-readable form.
func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return d.Round(100 * time.Millisecond).String()
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return false
	}
	return isTerminalFD(f.Fd())
}
