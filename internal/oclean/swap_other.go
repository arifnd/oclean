//go:build !linux && !darwin && !windows

package oclean

func platformRenameNoReplace(oldPath, newPath string) error {
	return renameNoReplaceFallback(oldPath, newPath)
}

func platformExchange(aPath, bPath string) error {
	return errExchangeUnsupported
}
