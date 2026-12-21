package oclean

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ProcessChecker reports which process IDs currently have the database open.
type ProcessChecker interface {
	Check(ctx context.Context, dbPath string) ([]string, error)
}

// ProcessCheckerFunc adapts a function to ProcessChecker.
type ProcessCheckerFunc func(ctx context.Context, dbPath string) ([]string, error)

// Check implements ProcessChecker.
func (f ProcessCheckerFunc) Check(ctx context.Context, dbPath string) ([]string, error) {
	return f(ctx, dbPath)
}

// OpenCodeProcessChecker reports PIDs of running OpenCode processes.
type OpenCodeProcessChecker interface {
	Check(ctx context.Context) ([]string, error)
}

// OpenCodeProcessCheckerFunc adapts a function to OpenCodeProcessChecker.
type OpenCodeProcessCheckerFunc func(ctx context.Context) ([]string, error)

// Check implements OpenCodeProcessChecker.
func (f OpenCodeProcessCheckerFunc) Check(ctx context.Context) ([]string, error) {
	return f(ctx)
}

// Runner holds all dependencies of the command-line app so it can be tested
// without touching process globals.
type Runner struct {
	Out             io.Writer
	Err             io.Writer
	In              io.Reader
	Color           bool
	Now             func() time.Time
	ProcessChecker  ProcessChecker
	OpenCodeChecker OpenCodeProcessChecker
	VacuumLock      VacuumLock
}

type analyzeOptions struct {
	path string
}

type vacuumOptions struct {
	path      string
	noBackup  bool
	force     bool
	skipFuser bool
}

// DefaultDBPath returns the default OpenCode database path.
func DefaultDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join("~", ".local", "share", "opencode", "opencode.db")
	}
	return filepath.Join(home, ".local", "share", "opencode", "opencode.db")
}

const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
)

// exitCodeForError is the single command exit-code mapping point.
func exitCodeForError(err error) int {
	if err == nil {
		return exitSuccess
	}
	return exitFailure
}

// Main runs oclean with the given arguments and streams. It returns the
// process exit code.
func Main(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	r := &Runner{
		Out:             out,
		Err:             errOut,
		In:              in,
		Color:           isTerminal(out),
		Now:             time.Now,
		ProcessChecker:  FuserChecker{},
		OpenCodeChecker: PgrepOpenCodeChecker{},
		VacuumLock:      &FileVacuumLock{},
	}
	return r.Run(ctx, args)
}

func (r *Runner) ensureDefaults() {
	if r.Out == nil {
		r.Out = io.Discard
	}
	if r.Err == nil {
		r.Err = io.Discard
	}
	if r.In == nil {
		r.In = strings.NewReader("")
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.ProcessChecker == nil {
		r.ProcessChecker = FuserChecker{}
	}
	if r.OpenCodeChecker == nil {
		r.OpenCodeChecker = PgrepOpenCodeChecker{}
	}
	if r.VacuumLock == nil {
		r.VacuumLock = &FileVacuumLock{}
	}
}

// Run executes the CLI and returns the exit code:
// 0 success/help, 1 operational failure, 2 invalid arguments.
func (r *Runner) Run(ctx context.Context, args []string) int {
	r.ensureDefaults()

	noColor := false
	rootHelp := false
	var command string
	var rest []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-color":
			noColor = true
		case arg == "-h" || arg == "--help":
			rootHelp = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(r.Err, "oclean: unknown option %q\nRun 'oclean --help' for usage.\n", arg)
			return exitUsage
		default:
			command = arg
			rest = args[i+1:]
			i = len(args)
		}
	}

	if rootHelp {
		r.printRootHelp()
		return exitSuccess
	}
	if command == "" {
		r.printRootHelp()
		return exitFailure
	}

	switch command {
	case "analyze":
		opts, code, done := r.parseAnalyze(rest, noColor)
		if done {
			return code
		}
		return r.reportCommandResult(r.runAnalyze(ctx, opts))
	case "vacuum":
		opts, code, done := r.parseVacuum(rest, noColor)
		if done {
			return code
		}
		return r.reportCommandResult(r.runVacuum(ctx, opts))
	default:
		fmt.Fprintf(r.Err, "oclean: unknown command %q\nRun 'oclean --help' for usage.\n", command)
		return exitUsage
	}
}

func (r *Runner) reportCommandResult(err error) int {
	if err != nil {
		r.fail(err.Error())
	}
	return exitCodeForError(err)
}

func (r *Runner) parseAnalyze(args []string, rootNoColor bool) (analyzeOptions, int, bool) {
	var opts analyzeOptions
	var help bool
	var noColor bool

	fs := flag.NewFlagSet("oclean analyze", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.path, "path", "", "path to opencode.db")
	fs.BoolVar(&noColor, "no-color", false, "disable colored output")
	fs.BoolVar(&help, "help", false, "show help")
	fs.BoolVar(&help, "h", false, "show help")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(r.Err, "oclean analyze: %v\nRun 'oclean analyze --help' for usage.\n", err)
		return opts, exitUsage, true
	}
	if help {
		r.Color = r.Color && !rootNoColor && !noColor
		r.printAnalyzeHelp()
		return opts, exitSuccess, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(r.Err, "oclean analyze: unexpected argument %q\nRun 'oclean analyze --help' for usage.\n", fs.Arg(0))
		return opts, exitUsage, true
	}
	r.Color = r.Color && !rootNoColor && !noColor
	return opts, exitSuccess, false
}

func (r *Runner) parseVacuum(args []string, rootNoColor bool) (vacuumOptions, int, bool) {
	var opts vacuumOptions
	var help bool
	var noColor bool

	fs := flag.NewFlagSet("oclean vacuum", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.path, "path", "", "path to opencode.db")
	fs.BoolVar(&opts.noBackup, "no-backup", false, "skip backup before VACUUM")
	fs.BoolVar(&opts.force, "force", false, "skip confirmation prompt")
	fs.BoolVar(&opts.force, "f", false, "skip confirmation prompt")
	fs.BoolVar(&opts.skipFuser, "skip-fuser", false, "proceed even if fuser is not installed")
	fs.BoolVar(&noColor, "no-color", false, "disable colored output")
	fs.BoolVar(&help, "help", false, "show help")
	fs.BoolVar(&help, "h", false, "show help")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(r.Err, "oclean vacuum: %v\nRun 'oclean vacuum --help' for usage.\n", err)
		return opts, exitUsage, true
	}
	if help {
		r.Color = r.Color && !rootNoColor && !noColor
		r.printVacuumHelp()
		return opts, exitSuccess, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(r.Err, "oclean vacuum: unexpected argument %q\nRun 'oclean vacuum --help' for usage.\n", fs.Arg(0))
		return opts, exitUsage, true
	}
	r.Color = r.Color && !rootNoColor && !noColor
	return opts, exitSuccess, false
}

func (r *Runner) printRootHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean — safely inspect and shrink OpenCode's SQLite database

Usage:
  oclean [--no-color] <command> [options]
  oclean --help

Commands:
  analyze    Inspect the database and show a health report (read-only, safe).
  vacuum     Reclaim wasted space by rebuilding the database (creates a backup first).

Options:
  --no-color   Disable colored output.
  -h, --help   Show this help.

Examples:
  oclean analyze
  oclean analyze --path /tmp/my.db
  oclean vacuum
  oclean vacuum --force
  oclean vacuum --skip-fuser --force
  oclean vacuum --no-backup --force

Default database:
  %s

Safety:
  Close OpenCode before running 'vacuum'. 'vacuum' aborts if OpenCode is running
  or has the database open. 'analyze' never modifies the database.
  Run 'oclean <command> --help' for command-specific options.
`, defaultPath)
}

func (r *Runner) printAnalyzeHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean analyze — inspect the OpenCode database (read-only, safe)

Usage:
  oclean analyze [--path <file>] [--no-color]

Options:
  --path <file>   Path to opencode.db (default: %s)
  --no-color      Disable colored output.
  -h, --help      Show this help.

Examples:
  oclean analyze
  oclean analyze --path /tmp/my.db

This command only reads the database and never changes it.
`, defaultPath)
}

func (r *Runner) printVacuumHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean vacuum — safely reclaim unused space in the OpenCode database

Usage:
  oclean vacuum [options]

Options:
  --path <file>    Path to opencode.db (default: %s)
  --no-backup      Skip the safety backup before vacuuming (risky; backup is recommended).
  --force, -f      Skip the confirmation prompt.
  --skip-fuser     Continue even if 'fuser' is not installed (does not bypass the running-OpenCode check).
  --no-color       Disable colored output.
  -h, --help       Show this help.

Examples:
  oclean vacuum
  oclean vacuum --force
  oclean vacuum --path /tmp/my.db
  oclean vacuum --skip-fuser --force
  oclean vacuum --no-backup --force

Safety:
  Close OpenCode completely before running 'vacuum'. The command aborts with a
  warning if an OpenCode process is running or has the database open; this guard
  cannot be skipped with --force or --skip-fuser. It also takes a single-instance
  lock so two vacuum runs cannot overlap. It flushes WAL, verifies integrity,
  makes a backup, then rebuilds the database.
`, defaultPath)
}

func (r *Runner) effectivePath(path string) string {
	if path == "" {
		return DefaultDBPath()
	}
	return path
}
