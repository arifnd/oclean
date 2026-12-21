package oclean

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMainEntrypointWithBuffers(t *testing.T) {
	ctx := context.Background()

	t.Run("non-tty help disables color", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := Main(ctx, []string{"--help"}, strings.NewReader(""), &out, &errOut)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if errOut.Len() != 0 {
			t.Errorf("stderr = %q, want empty", errOut.String())
		}
		if !strings.Contains(out.String(), "oclean") {
			t.Errorf("help output missing oclean:\n%s", out.String())
		}
		if strings.Contains(out.String(), "\033[") {
			t.Errorf("non-TTY help contains ANSI escapes:\n%q", out.String())
		}
	})

	t.Run("no args exits 1", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := Main(ctx, nil, strings.NewReader(""), &out, &errOut)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Errorf("expected help output, got %q", out.String())
		}
	})

	t.Run("unknown command exits 2", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := Main(ctx, []string{"nope"}, strings.NewReader(""), &out, &errOut)
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut.String(), "unknown command") {
			t.Errorf("stderr = %q, want unknown command hint", errOut.String())
		}
	})

	t.Run("nil streams are handled safely", func(t *testing.T) {
		if code := Main(ctx, []string{"--help"}, nil, nil, nil); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	})
}

func TestIsTerminal(t *testing.T) {
	if isTerminal(nil) {
		t.Error("isTerminal(nil) = true, want false")
	}
	var buf bytes.Buffer
	if isTerminal(&buf) {
		t.Error("isTerminal(bytes.Buffer) = true, want false")
	}
	regular, err := os.CreateTemp(t.TempDir(), "regular-*")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	defer regular.Close()
	if isTerminal(regular) {
		t.Error("isTerminal(regular file) = true, want false")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(r) {
		t.Error("isTerminal(pipe) = true, want false")
	}

	if runtime.GOOS != "windows" {
		devNull, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatalf("open %s: %v", os.DevNull, err)
		}
		defer devNull.Close()
		if isTerminal(devNull) {
			t.Error("isTerminal(/dev/null) = true, want false")
		}
	}
}

func TestNonTTYOutputHasNoANSI(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db := openTestDB(t, path)
	makeCurrentFixture(t, db)
	_ = db.Close()

	checkOutput := func(t *testing.T, name string, args []string, codeWant int) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := Main(context.Background(), args, strings.NewReader(""), &out, &errOut)
		if code != codeWant {
			t.Fatalf("%s exit code = %d, want %d (stderr %q)", name, code, codeWant, errOut.String())
		}
		if strings.Contains(out.String(), "\033[") || strings.Contains(errOut.String(), "\033[") {
			t.Errorf("%s non-TTY output contains ANSI escapes: out=%q err=%q", name, out.String(), errOut.String())
		}
	}

	checkOutput(t, "root help", []string{"--help"}, 0)
	checkOutput(t, "analyze help", []string{"analyze", "--help"}, 0)
	checkOutput(t, "vacuum help", []string{"vacuum", "--help"}, 0)
	checkOutput(t, "analyze", []string{"analyze", "--path", path}, 0)

	var out, errOut bytes.Buffer
	r := &Runner{
		Out:             &out,
		Err:             &errOut,
		In:              strings.NewReader("n\n"),
		Color:           isTerminal(&out),
		ProcessChecker:  &stubChecker{pids: []string{}},
		OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
	}
	if code := r.Run(context.Background(), []string{"vacuum", "--path", path}); code != 0 {
		t.Fatalf("vacuum cancel exit code = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if strings.Contains(out.String(), "\033[") || strings.Contains(errOut.String(), "\033[") {
		t.Errorf("vacuum non-TTY output contains ANSI escapes: out=%q err=%q", out.String(), errOut.String())
	}
}

func TestDefaultDBPathAndEffectivePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	want := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	if got := DefaultDBPath(); got != want {
		t.Errorf("DefaultDBPath() = %q, want %q", got, want)
	}

	r := &Runner{}
	if got := r.effectivePath(""); got != want {
		t.Errorf("effectivePath(\"\") = %q, want %q", got, want)
	}
	custom := filepath.Join(home, "custom.db")
	if got := r.effectivePath(custom); got != custom {
		t.Errorf("effectivePath(custom) = %q, want %q", got, custom)
	}

	t.Run("fallback when HOME missing", func(t *testing.T) {
		t.Setenv("HOME", "")
		if runtime.GOOS == "windows" {
			t.Setenv("USERPROFILE", "")
		}
		fallback := filepath.Join("~", ".local", "share", "opencode", "opencode.db")
		if got := DefaultDBPath(); got != fallback {
			t.Errorf("DefaultDBPath() with missing HOME = %q, want %q", got, fallback)
		}
	})
}

func runCLIWithRunner(t *testing.T, r *Runner, args ...string) (int, string, string) {
	t.Helper()
	if r.Out == nil {
		r.Out = &bytes.Buffer{}
	}
	if r.Err == nil {
		r.Err = &bytes.Buffer{}
	}
	if r.In == nil {
		r.In = strings.NewReader("")
	}
	code := r.Run(context.Background(), args)
	return code, r.Out.(*bytes.Buffer).String(), r.Err.(*bytes.Buffer).String()
}

func TestVersionOutput(t *testing.T) {
	original := Version
	t.Cleanup(func() { Version = original })

	if Version != "dev" {
		t.Fatalf("default Version = %q, want %q", Version, "dev")
	}

	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader("")}
		code := r.Run(context.Background(), args)
		return code, out.String(), errOut.String()
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "flag", args: []string{"--version"}},
		{name: "command", args: []string{"version"}},
	} {
		t.Run(tc.name+" default", func(t *testing.T) {
			Version = "dev"
			code, out, errOut := run(tc.args...)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
			}
			if out != "oclean dev\n" {
				t.Errorf("stdout = %q, want %q", out, "oclean dev\n")
			}
			if errOut != "" {
				t.Errorf("stderr = %q, want empty", errOut)
			}
		})
		t.Run(tc.name+" stamped", func(t *testing.T) {
			Version = "v0.1.0"
			code, out, errOut := run(tc.args...)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, errOut)
			}
			if out != "oclean v0.1.0\n" {
				t.Errorf("stdout = %q, want %q", out, "oclean v0.1.0\n")
			}
			if errOut != "" {
				t.Errorf("stderr = %q, want empty", errOut)
			}
		})
	}

	t.Run("version rejects extra arguments", func(t *testing.T) {
		code, _, errOut := run("version", "extra")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "unexpected argument") {
			t.Errorf("stderr = %q, want unexpected argument", errOut)
		}
	})
}

func TestCLIFlagEdgeCases(t *testing.T) {
	t.Run("unknown root option", func(t *testing.T) {
		r := &Runner{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}
		code, _, errOut := runCLIWithRunner(t, r, "--bogus")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "unknown option") || !strings.Contains(errOut, "oclean --help") {
			t.Errorf("stderr = %q, want actionable option hint", errOut)
		}
	})

	t.Run("analyze missing value", func(t *testing.T) {
		r := &Runner{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}
		code, _, errOut := runCLIWithRunner(t, r, "analyze", "--path")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "flag needs an argument") || !strings.Contains(errOut, "oclean analyze --help") {
			t.Errorf("stderr = %q, want missing-value hint", errOut)
		}
	})

	t.Run("vacuum missing value", func(t *testing.T) {
		r := &Runner{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}
		code, _, errOut := runCLIWithRunner(t, r, "vacuum", "--path")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if !strings.Contains(errOut, "flag needs an argument") || !strings.Contains(errOut, "oclean vacuum --help") {
			t.Errorf("stderr = %q, want missing-value hint", errOut)
		}
	})

	t.Run("unexpected positional args", func(t *testing.T) {
		for _, cmd := range []string{"analyze", "vacuum"} {
			r := &Runner{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}
			code, _, errOut := runCLIWithRunner(t, r, cmd, "extra")
			if code != 2 {
				t.Fatalf("%s exit code = %d, want 2", cmd, code)
			}
			if !strings.Contains(errOut, `unexpected argument "extra"`) {
				t.Errorf("%s stderr = %q, want unexpected argument", cmd, errOut)
			}
		}
	})

	t.Run("analyze custom missing path reports path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		r := &Runner{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}
		code, _, errOut := runCLIWithRunner(t, r, "analyze", "--path", missing)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut, missing) {
			t.Errorf("stderr = %q, want missing path %q", errOut, missing)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("missing database was created (stat err=%v)", err)
		}
	})

	t.Run("vacuum custom missing path does not check process", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		checker := &stubChecker{pids: []string{}}
		r := &Runner{
			Out:             &bytes.Buffer{},
			Err:             &bytes.Buffer{},
			ProcessChecker:  checker,
			OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
		}
		code, _, errOut := runCLIWithRunner(t, r, "vacuum", "--path", missing, "--force")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(errOut, "Database not found") || !strings.Contains(errOut, missing) {
			t.Errorf("stderr = %q, want Database not found for path", errOut)
		}
		if len(checker.calls) != 0 {
			t.Errorf("checker called %v, want no calls for missing DB", checker.calls)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("missing database was created (stat err=%v)", err)
		}
	})

	t.Run("no-color before command suppresses ANSI", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		var out, errOut bytes.Buffer
		r := &Runner{Out: &out, Err: &errOut, Color: true}
		code, _, stderr := runCLIWithRunner(t, r, "--no-color", "analyze", "--path", missing)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if strings.Contains(stderr, "\033[") || !strings.Contains(stderr, "✗") {
			t.Errorf("stderr = %q, want uncolored failure", stderr)
		}
	})

	t.Run("no-color after command suppresses ANSI", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.db")
		var out, errOut bytes.Buffer
		r := &Runner{Out: &out, Err: &errOut, Color: true}
		code, _, stderr := runCLIWithRunner(t, r, "analyze", "--no-color", "--path", missing)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if strings.Contains(stderr, "\033[") || !strings.Contains(stderr, "✗") {
			t.Errorf("stderr = %q, want uncolored failure", stderr)
		}
	})

	t.Run("short -f skips confirmation", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeCurrentFixture(t, db)
		_ = db.Close()

		checker := &stubChecker{pids: []string{}}
		var out, errOut bytes.Buffer
		r := &Runner{
			Out:             &out,
			Err:             &errOut,
			In:              strings.NewReader(""),
			Color:           false,
			ProcessChecker:  checker,
			OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
		}
		code, stdout, stderr := runCLIWithRunner(t, r, "vacuum", "--path", path, "-f", "--no-backup", "--min-shrink-percent=0")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "VACUUM complete") || !strings.Contains(stdout, "auto_vacuum set to INCREMENTAL") {
			t.Errorf("unexpected vacuum output:\n%s", stdout)
		}
	})

	t.Run("process checker error fails safely", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "test.db")
		db := openTestDB(t, path)
		makeLegacyFixture(t, db)
		_ = db.Close()

		checker := ProcessCheckerFunc(func(context.Context, string) ([]string, error) {
			return nil, errors.New("checker exploded")
		})
		var out, errOut bytes.Buffer
		r := &Runner{
			Out:             &out,
			Err:             &errOut,
			In:              strings.NewReader(""),
			Color:           false,
			ProcessChecker:  checker,
			OpenCodeChecker: OpenCodeProcessCheckerFunc(noOpenCodeRunning),
		}
		code, _, stderr := runCLIWithRunner(t, r, "vacuum", "--path", path, "--force")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "checker exploded") || !strings.Contains(stderr, "--skip-fuser") {
			t.Errorf("stderr = %q, want checker error and guidance", stderr)
		}
		if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
			t.Errorf("directory contents = %v, want only test.db", names)
		}
	})

	t.Run("zero-value runner uses defaults", func(t *testing.T) {
		var r Runner
		if code := r.Run(context.Background(), []string{"--help"}); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	})
}

func TestFormatIntExtra(t *testing.T) {
	if got := formatInt(-12); got != "-12" {
		t.Errorf("formatInt(-12) = %q, want -12", got)
	}
	if got := formatInt(-123456); got != "-123,456" {
		t.Errorf("formatInt(-123456) = %q, want -123,456", got)
	}
}
