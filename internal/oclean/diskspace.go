package oclean

import (
	"context"
)

// FreeSpaceChecker reports available bytes for the filesystem containing dir.
type FreeSpaceChecker interface {
	AvailableBytes(ctx context.Context, dir string) (uint64, error)
}

// FreeSpaceCheckerFunc adapts a function to FreeSpaceChecker.
type FreeSpaceCheckerFunc func(ctx context.Context, dir string) (uint64, error)

// AvailableBytes implements FreeSpaceChecker.
func (f FreeSpaceCheckerFunc) AvailableBytes(ctx context.Context, dir string) (uint64, error) {
	return f(ctx, dir)
}

// OSFreeSpaceChecker uses the operating system to inspect free disk space.
type OSFreeSpaceChecker struct{}

// AvailableBytes implements FreeSpaceChecker using the platform filesystem API.
func (OSFreeSpaceChecker) AvailableBytes(ctx context.Context, dir string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return availableDiskBytes(dir)
}

const minFreeSpaceMarginBytes int64 = 64 << 20 // 64 MiB

// requiredFreeSpace returns the staged-DB estimate plus a safety margin of
// max(64 MiB, 5% of the estimate). Negative estimates are clamped to zero.
func requiredFreeSpace(estimatedNewBytes int64) uint64 {
	if estimatedNewBytes < 0 {
		estimatedNewBytes = 0
	}
	margin := minFreeSpaceMarginBytes
	if pct := estimatedNewBytes / 20; pct > margin {
		margin = pct
	}
	return uint64(estimatedNewBytes + margin)
}
