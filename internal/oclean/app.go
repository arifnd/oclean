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

// Version is the build version reported by --version and the version command.
// Release builds override it with -ldflags "-X oclean/internal/oclean.Version=...".
var Version = "dev"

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
	FreeSpace       FreeSpaceChecker
	Swap            SwapHelper
}

type analyzeOptions struct {
	path string
	json bool
}

type vacuumOptions struct {
	path             string
	noBackup         bool
	force            bool
	skipFuser        bool
	minShrinkPercent float64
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
	if r.FreeSpace == nil {
		r.FreeSpace = OSFreeSpaceChecker{}
	}
	if r.Swap == nil {
		r.Swap = PlatformSwapHelper{}
	}
}

// Run executes the CLI and returns the exit code:
// 0 success/help, 1 operational failure, 2 invalid arguments.
func (r *Runner) Run(ctx context.Context, args []string) int {
	r.ensureDefaults()

	noColor := false
	rootHelp := false
	rootVersion := false
	var command string
	var rest []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-color":
			noColor = true
		case arg == "-h" || arg == "--help":
			rootHelp = true
		case arg == "--version":
			rootVersion = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(r.Err, "oclean: unknown option %q\nRun 'oclean --help' for usage.\n", arg)
			return exitUsage
		default:
			command = arg
			rest = args[i+1:]
			i = len(args)
		}
	}

	if rootVersion {
		r.printVersion()
		return exitSuccess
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
	case "version":
		if len(rest) > 0 {
			fmt.Fprintf(r.Err, "oclean version: unexpected argument %q\nRun 'oclean --help' for usage.\n", rest[0])
			return exitUsage
		}
		r.printVersion()
		return exitSuccess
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
	fs.BoolVar(&opts.json, "json", false, "emit JSON report")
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
	fs.Float64Var(&opts.minShrinkPercent, "min-shrink-percent", 50, "minimum estimated reclaim percentage (0-100)")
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
	if !(opts.minShrinkPercent >= 0 && opts.minShrinkPercent <= 100) {
		fmt.Fprintf(r.Err, "oclean vacuum: invalid --min-shrink-percent %v: must be a number between 0 and 100\nRun 'oclean vacuum --help' for usage.\n", opts.minShrinkPercent)
		return opts, exitUsage, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(r.Err, "oclean vacuum: unexpected argument %q\nRun 'oclean vacuum --help' for usage.\n", fs.Arg(0))
		return opts, exitUsage, true
	}
	r.Color = r.Color && !rootNoColor && !noColor
	return opts, exitSuccess, false
}

func (r *Runner) printVersion() {
	fmt.Fprintf(r.Out, "oclean %s\n", Version)
}

func (r *Runner) printRootHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean — safely inspect and shrink OpenCode's SQLite database

Usage:
  oclean [--no-color] <command> [options]
  oclean --version
  oclean --help

Commands:
  analyze    Inspect the database and show a health report (read-only, safe).
  vacuum     Preview reclaimable space, then rebuild via a staged swapped database.
  version    Show the build version.

Options:
  --no-color   Disable colored output.
  --version    Show the build version.
  -h, --help   Show this help.

How vacuum works:
  Shows an estimated reclaim percentage first. Below 50%% (default) it skips
  without touching the database; override with --min-shrink-percent=<0-100>.
  It builds a compacted staged database with VACUUM INTO, verifies integrity
  and full schema/data parity, then swaps it in with a safe rename. The old
  database becomes the timestamped backup unless --no-backup is used.
  --force only skips the confirmation prompt and does not bypass the threshold.

Examples:
  oclean analyze
  oclean analyze --path /tmp/my.db
  oclean vacuum
  oclean vacuum --min-shrink-percent=25 --force
  oclean vacuum --skip-fuser --force
  oclean vacuum --no-backup --force

Default database:
  %s

Safety:
  Close OpenCode before running 'vacuum'. 'vacuum' aborts if OpenCode is running
  or has the database open; --force and --skip-fuser do not bypass these guards.
  If the desktop app is already closed but OpenCode still holds the database,
  stop its background service: opencode service stop
  'analyze' never modifies the database. Restore a backup only while OpenCode
  is fully closed. Run 'oclean <command> --help' for command-specific options.
`, defaultPath)
}

func (r *Runner) printAnalyzeHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean analyze — inspect the OpenCode database (read-only, safe)

Usage:
  oclean analyze [--path <file>] [--no-color] [--json]

Options:
  --path <file>   Path to opencode.db (default: %s)
  --json          Emit a machine-readable JSON report to stdout. Warnings
                  and errors still go to stderr.
  --no-color      Disable colored output.
  -h, --help      Show this help.

Examples:
  oclean analyze
  oclean analyze --path /tmp/my.db
  oclean analyze --json --path /tmp/my.db

This command only reads the database and never changes it. It is safe to run
while OpenCode is running. Use 'oclean vacuum' to preview and reclaim space.
`, defaultPath)
}

func (r *Runner) printVacuumHelp() {
	defaultPath := DefaultDBPath()
	fmt.Fprintf(r.Out, `oclean vacuum — preview shrink, stage a compacted DB, then swap it safely

Usage:
  oclean vacuum [options]

Options:
  --path <file>             Path to opencode.db (default: %s)
  --min-shrink-percent <0-100>
                            Skip without changes if estimated reclaim is below
                            this percentage. Default: 50 (0 allows any reclaim).
  --no-backup               Do not keep the renamed original as a backup. The
                            old database is removed after final verification;
                            this is irreversible.
  --force, -f               Skip the confirmation prompt. Does not bypass the
                            minimum-shrink threshold or any safety check.
  --skip-fuser              Continue even if the open-handle tool is unavailable
                            (Unix: fuser). Does not bypass the running-OpenCode
                            check.
  --no-color                Disable colored output.
  -h, --help                Show this help.

Examples:
  oclean vacuum
  oclean vacuum --path /tmp/my.db
  oclean vacuum --min-shrink-percent=25
  oclean vacuum --min-shrink-percent=0 --force
  oclean vacuum --skip-fuser --force
  oclean vacuum --no-backup --force

How it works:
  1. Previews current size, live data, freelist, estimated new DB size, and
     estimated reclaim bytes/percentage.
  2. Skips without changes when estimated reclaim is below the threshold
     (unless --min-shrink-percent overrides it).
  3. After confirmation: checkpoints WAL, checks integrity, checks free space,
     and builds a compacted database with VACUUM INTO in a private staging dir.
  4. Verifies integrity, WAL mode, auto_vacuum=INCREMENTAL, size, and full
     logical parity (all tables, schema objects, user_version/application_id).
  5. Safely renames the verified staged DB into place; the old main DB becomes
     the timestamped backup (<db>.backup.<timestamp>) unless --no-backup is set.

Safety:
  Close OpenCode completely before running 'vacuum'. The command aborts if an
  OpenCode process is running, the database is open, a symlinked database path
  is used, or space is insufficient; --force and --skip-fuser never bypass
  these guards (the running-OpenCode check cannot be skipped with either).
  If the desktop app is already closed but OpenCode still holds the database,
  stop its background service: opencode service stop
  A single-instance lock prevents overlapping vacuum runs.
  If a crash leaves an incomplete swap, the next run fails closed on the
  recovery marker (<db>.oclean-recovery) and prints recovery steps.
  Restore a backup only with OpenCode fully closed, then verify before use.
`, defaultPath)
}

func (r *Runner) effectivePath(path string) string {
	if path == "" {
		return DefaultDBPath()
	}
	return path
}
