//go:build !windows

package service

import (
	"os"
	"path/filepath"
)

func qualityHistoryPathPrivate(path string, file os.FileInfo) bool {
	if file.Mode().Perm()&0077 != 0 {
		return false
	}
	directory, err := os.Lstat(filepath.Dir(path))
	return err == nil && directory.IsDir() && directory.Mode().Perm()&0077 == 0
}
