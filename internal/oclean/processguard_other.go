//go:build !windows

package oclean

import (
	"context"
	"errors"
)

func checkWindowsOpenCodeProcesses(context.Context) ([]string, error) {
	return nil, errors.New("windows OpenCode process checker is unavailable on this platform")
}

func checkWindowsFileHolders(context.Context, string) ([]string, error) {
	return nil, errors.New("windows file-holder checker is unavailable on this platform")
}
