package oclean

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestFmtBytes(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{1023, "1023 B"},
		{1024, "1 KB"},
		{1024 * 1024, "1 MB"},
		{1024 * 1024 * 1024, "1.0 GB"},
		{3 * 1024 * 1024 * 1024 / 2, "1.5 GB"},
	}
	for _, tt := range tests {
		if got := fmtBytes(tt.in); got != tt.want {
			t.Errorf("fmtBytes(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{0, "0ms"},
		{-5 * time.Millisecond, "0ms"},
		{250 * time.Millisecond, "250ms"},
		{999 * time.Millisecond, "999ms"},
		{1500 * time.Millisecond, "1.50s"},
		{59*time.Second + 500*time.Millisecond, "59.50s"},
		{90 * time.Second, "1m30s"},
		{61*time.Second + 230*time.Millisecond, "1m1.2s"},
	}
	for _, tt := range tests {
		if got := formatDuration(tt.in); got != tt.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAutoVacuumLabel(t *testing.T) {
	tests := map[int]string{
		0: "OFF (NONE)",
		1: "FULL",
		2: "INCREMENTAL",
		9: "UNKNOWN (9)",
	}
	for mode, want := range tests {
		if got := autoVacuumLabel(mode); got != want {
			t.Errorf("autoVacuumLabel(%d) = %q, want %q", mode, got, want)
		}
	}
}

func TestFormatInt(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{1234567, "1,234,567"},
		{-1234, "-1,234"},
	}
	for _, tt := range tests {
		if got := formatInt(tt.in); got != tt.want {
			t.Errorf("formatInt(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestColorToggle(t *testing.T) {
	var out, errOut bytes.Buffer
	r := &Runner{Out: &out, Err: &errOut, Color: false}
	r.ok("done")
	r.info("hello")
	r.fail("boom")

	if got := out.String(); strings.Contains(got, "\033[") {
		t.Fatalf("color disabled output contains ANSI escapes: %q", got)
	}
	if got := errOut.String(); strings.Contains(got, "\033[") {
		t.Fatalf("color disabled error contains ANSI escapes: %q", got)
	}
	if !strings.Contains(out.String(), "✓ done") {
		t.Fatalf("missing ok output: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "✗ boom") {
		t.Fatalf("missing fail output: %q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	r.Color = true
	r.ok("done")
	r.fail("boom")
	if !strings.Contains(out.String(), "\033[32m") {
		t.Fatalf("expected green ANSI in output: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "\033[31m") {
		t.Fatalf("expected red ANSI in error: %q", errOut.String())
	}
}

func TestHelp(t *testing.T) {
	ctx := context.Background()

	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader(""), Color: false}
		code := r.Run(ctx, args)
		return code, out.String(), errOut.String()
	}

	t.Run("root help", func(t *testing.T) {
		code, out, errOut := run("--help")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
		}
		for _, want := range []string{
			"oclean", "analyze", "vacuum", "version", "read-only", "backup",
			"--path", "--no-backup", "--force", "--skip-fuser", "--version",
			"Examples:", "Default database:", "opencode.db", "Close OpenCode",
			"opencode service stop",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("root help missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "ocdbc") || strings.Contains(out, "\033[") {
			t.Errorf("root help contains old name or color codes:\n%s", out)
		}
	})

	t.Run("analyze help", func(t *testing.T) {
		code, out, errOut := run("analyze", "--help")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
		}
		for _, want := range []string{"oclean analyze", "read-only", "--path", "Examples:", "oclean analyze"} {
			if !strings.Contains(out, want) {
				t.Errorf("analyze help missing %q:\n%s", want, out)
			}
		}
		if out != "" && strings.Contains(out, "ocdbc") {
			t.Errorf("analyze help contains old name:\n%s", out)
		}
	})

	t.Run("analyze and vacuum help avoid unix-only tool instructions", func(t *testing.T) {
		for _, args := range [][]string{{"analyze", "--help"}, {"vacuum", "--help"}} {
			code, out, errOut := run(args...)
			if code != 0 {
				t.Fatalf("%v exit code = %d, want 0 (stderr %q)", args, code, errOut)
			}
			lower := strings.ToLower(out)
			for _, forbidden := range []string{"install fuser", "install pgrep", "pgrep is not available", "fuser is not installed"} {
				if strings.Contains(lower, forbidden) {
					t.Errorf("%v help contains Unix-only tool instruction %q:\n%s", args, forbidden, out)
				}
			}
			if args[0] == "analyze" && (strings.Contains(lower, "fuser") || strings.Contains(lower, "pgrep")) {
				t.Errorf("analyze help mentions Unix-only process tool:\n%s", out)
			}
		}
	})

	t.Run("vacuum help", func(t *testing.T) {
		code, out, errOut := run("vacuum", "--help")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
		}
		for _, want := range []string{
			"oclean vacuum", "preview", "Default: 50", "staged", "VACUUM INTO",
			"--path", "--no-backup", "--force", "-f", "--min-shrink-percent",
			"--skip-fuser", "Examples:", "backup", "OpenCode fully closed",
			"oclean-recovery", "opencode service stop",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("vacuum help missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "ocdbc") {
			t.Errorf("vacuum help contains old name:\n%s", out)
		}
	})

	t.Run("no command prints help and exits 1", func(t *testing.T) {
		code, out, errOut := run()
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(out, "Usage:") || errOut != "" {
			t.Fatalf("unexpected output: out=%q err=%q", out, errOut)
		}
	})

	t.Run("unknown command exits 2 with hint", func(t *testing.T) {
		code, _, errOut := run("bogus")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "unknown command") || !strings.Contains(errOut, "oclean --help") {
			t.Fatalf("unexpected error: %q", errOut)
		}
	})

	t.Run("unknown flag exits 2 with hint", func(t *testing.T) {
		code, _, errOut := run("analyze", "--bogus")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "oclean analyze --help") {
			t.Fatalf("unexpected error: %q", errOut)
		}
	})
}
