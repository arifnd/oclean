package oclean

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEstimateVacuumPageBasedAndThreshold(t *testing.T) {
	const page = int64(4096)
	tests := []struct {
		name      string
		stats     *Stats
		threshold float64
		wantBytes int64
		wantPct   float64
		wantNew   int64
		wantMeets bool
		wantSize  int64
	}{
		{
			name: "above threshold uses page-based percent",
			stats: &Stats{
				FileSize:      100*page - 123,
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 60,
			},
			threshold: 50,
			wantBytes: 60 * page,
			wantPct:   60,
			wantNew:   40 * page,
			wantMeets: true,
			wantSize:  100*page - 123,
		},
		{
			name: "below threshold",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 3,
				FileSize:      100 * page,
			},
			threshold: 50,
			wantBytes: 3 * page,
			wantPct:   3,
			wantNew:   97 * page,
			wantMeets: false,
			wantSize:  100 * page,
		},
		{
			name: "exact threshold passes",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 50,
				FileSize:      100 * page,
			},
			threshold: 50,
			wantBytes: 50 * page,
			wantPct:   50,
			wantNew:   50 * page,
			wantMeets: true,
			wantSize:  100 * page,
		},
		{
			name: "override zero allows any reclaim",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 0,
				FileSize:      100 * page,
			},
			threshold: 0,
			wantBytes: 0,
			wantPct:   0,
			wantNew:   100 * page,
			wantMeets: true,
			wantSize:  100 * page,
		},
		{
			name: "lower threshold passes below default",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 30,
				FileSize:      100 * page,
			},
			threshold: 25,
			wantBytes: 30 * page,
			wantPct:   30,
			wantNew:   70 * page,
			wantMeets: true,
			wantSize:  100 * page,
		},
		{
			name: "zero-size database",
			stats: &Stats{
				FileSize:      0,
				PageSize:      page,
				PageCount:     0,
				FreelistCount: 0,
			},
			threshold: 50,
			wantBytes: 0,
			wantPct:   0,
			wantNew:   0,
			wantMeets: false,
			wantSize:  0,
		},
		{
			name: "zero-size database with zero threshold",
			stats: &Stats{
				PageSize:      page,
				PageCount:     0,
				FreelistCount: 0,
			},
			threshold: 0,
			wantBytes: 0,
			wantPct:   0,
			wantNew:   0,
			wantMeets: true,
			wantSize:  0,
		},
		{
			name: "NaN threshold fails closed",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 90,
				FileSize:      100 * page,
			},
			threshold: math.NaN(),
			wantBytes: 90 * page,
			wantPct:   90,
			wantNew:   10 * page,
			wantMeets: false,
			wantSize:  100 * page,
		},
		{
			name: "Inf threshold fails closed",
			stats: &Stats{
				PageSize:      page,
				PageCount:     100,
				FreelistCount: 90,
				FileSize:      100 * page,
			},
			threshold: math.Inf(1),
			wantBytes: 90 * page,
			wantPct:   90,
			wantNew:   10 * page,
			wantMeets: false,
			wantSize:  100 * page,
		},
		{
			name:      "nil stats",
			stats:     nil,
			threshold: 50,
			wantMeets: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			est := EstimateVacuum(tt.stats, tt.threshold)
			if est.ReclaimBytes != tt.wantBytes || est.ReclaimPercent != tt.wantPct ||
				est.EstimatedNewSize != tt.wantNew || est.MeetsThreshold != tt.wantMeets ||
				est.CurrentSize != tt.wantSize {
				t.Errorf("EstimateVacuum = %+v, want bytes=%d pct=%v new=%d meets=%v size=%d",
					est, tt.wantBytes, tt.wantPct, tt.wantNew, tt.wantMeets, tt.wantSize)
			}
			preview := formatVacuumPreview(est)
			if !strings.Contains(preview, "Vacuum preview") ||
				!strings.Contains(preview, "Estimated reclaim") ||
				!strings.Contains(preview, "%") {
				t.Errorf("preview missing expected lines:\n%s", preview)
			}
		})
	}
}

func TestVacuumMinShrinkPercentFlagValidation(t *testing.T) {
	invalid := []string{"-1", "-0.1", "101", "NaN", "Inf", "-Inf", "+Inf", "abc"}
	for _, value := range invalid {
		t.Run(value, func(t *testing.T) {
			var out, errOut bytes.Buffer
			r := &Runner{Out: &out, Err: &errOut, In: strings.NewReader("")}
			code := r.Run(context.Background(), []string{"vacuum", "--min-shrink-percent=" + value})
			if code != exitUsage {
				t.Fatalf("exit code = %d, want %d (stderr %q)", code, exitUsage, errOut.String())
			}
			if !strings.Contains(errOut.String(), "min-shrink-percent") {
				t.Errorf("stderr = %q, want min-shrink-percent validation error", errOut.String())
			}
		})
	}

	valid := []struct {
		arg  string
		want float64
	}{
		{"", 50},
		{"0", 0},
		{"50", 50},
		{"100", 100},
		{"12.5", 12.5},
	}
	for _, tc := range valid {
		t.Run("valid_"+tc.arg, func(t *testing.T) {
			var out, errOut bytes.Buffer
			r := &Runner{Out: &out, Err: &errOut}
			args := []string{}
			if tc.arg != "" {
				args = append(args, "--min-shrink-percent="+tc.arg)
			}
			opts, code, done := r.parseVacuum(args, false)
			if done || code != exitSuccess {
				t.Fatalf("parseVacuum done=%v code=%d err=%q", done, code, errOut.String())
			}
			if opts.minShrinkPercent != tc.want {
				t.Errorf("minShrinkPercent = %v, want %v", opts.minShrinkPercent, tc.want)
			}
		})
	}
}

func TestVacuumGateSkipsBelowThresholdWithoutArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "without force", args: []string{"vacuum"}},
		{name: "force does not bypass", args: []string{"vacuum", "--force"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			db := openTestDB(t, path)
			makeCurrentFixture(t, db)
			_ = db.Close()
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read source: %v", err)
			}

			realArgs := append(append([]string{}, tc.args...), "--path", path)
			r, out, errOut := newTestRunner("", &stubChecker{pids: []string{}})
			code := r.Run(context.Background(), realArgs)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
			}
			stdout := out.String()
			for _, want := range []string{
				"Vacuum preview", "Estimated reclaim", "below the 50% threshold",
				"Skipping vacuum; database left untouched", "--min-shrink-percent=<value>",
			} {
				if !strings.Contains(stdout, want) {
					t.Errorf("output missing %q:\n%s", want, stdout)
				}
			}
			if strings.Contains(stdout, "Proceed with VACUUM?") || strings.Contains(stdout, "Cancelled.") {
				t.Errorf("below-threshold run prompted/cancelled:\n%s", stdout)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("database bytes changed by below-threshold skip")
			}
			if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
				t.Errorf("directory contents = %v, want only test.db", names)
			}
			for _, leftover := range []string{LockPath(path), SwapRecoveryMarkerPath(path), path + "-wal", path + "-shm"} {
				if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
					t.Errorf("leftover artifact %s after skip", leftover)
				}
			}
		})
	}
}

func TestVacuumThresholdMetShowsPreviewAndPromptPercentage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	makeBloatedFixtureDB(t, path)

	r, out, errOut := newTestRunner("n\n", &stubChecker{pids: []string{}})
	code := r.Run(context.Background(), []string{"vacuum", "--path", path})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)\noutput:\n%s", code, errOut.String(), out.String())
	}
	stdout := out.String()
	for _, want := range []string{
		"Vacuum preview", "Current size", "Live data", "Freelist",
		"Estimated new DB", "Estimated reclaim", "Reclaim ~", "%",
		"Proceed with VACUUM?", "Cancelled.",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output missing %q:\n%s", want, stdout)
		}
	}
	if names := readDirNames(t, dir); len(names) != 1 || names[0] != "test.db" {
		t.Errorf("directory contents after cancel = %v, want only test.db", names)
	}
}

func TestRequiredFreeSpaceMarginAndFormatting(t *testing.T) {
	const mib = int64(1 << 20)
	if got, want := requiredFreeSpace(0), uint64(64*mib); got != want {
		t.Errorf("requiredFreeSpace(0) = %d, want %d", got, want)
	}
	if got, want := requiredFreeSpace(-100), uint64(64*mib); got != want {
		t.Errorf("requiredFreeSpace(-100) = %d, want %d", got, want)
	}
	if got, want := requiredFreeSpace(100*mib), uint64(164*mib); got != want {
		t.Errorf("requiredFreeSpace(100MiB) = %d, want %d", got, want)
	}
	large := int64(2) << 30 // 2 GiB; 5% = 102.4 MiB > 64 MiB
	wantLarge := uint64(large + large/20)
	if got := requiredFreeSpace(large); got != wantLarge {
		t.Errorf("requiredFreeSpace(2GiB) = %d, want %d", got, wantLarge)
	}

	cases := map[uint64]string{
		0:          "0 B",
		1024:       "1 KB",
		1 << 20:    "1 MB",
		1 << 30:    "1.0 GB",
		1 << 60:    "1.0 EB",
		^uint64(0): "16.0 EB",
	}
	for in, want := range cases {
		if got := fmtBytesUint(in); got != want {
			t.Errorf("fmtBytesUint(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestOSFreeSpaceChecker(t *testing.T) {
	dir := t.TempDir()
	avail, err := (OSFreeSpaceChecker{}).AvailableBytes(context.Background(), dir)
	if err != nil {
		t.Skipf("free-space API unavailable in this environment: %v", err)
	}
	if avail == 0 {
		t.Errorf("AvailableBytes(%q) = 0, want > 0", dir)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (OSFreeSpaceChecker{}).AvailableBytes(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled AvailableBytes err = %v, want context.Canceled", err)
	}
}
