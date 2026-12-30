package service

import (
	"os"
	"path/filepath"
	"syscall"
)

// The collector owns the directory. Its only reader is the lab's primary
// group. The backend cannot replace files and the collector cannot read
// the backend's private SQLite. No links or group-writable paths.
func labSharedReplay(path string, info os.FileInfo) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || !filepath.IsAbs(path) || info.Mode().Perm() != 0640 {
		return false
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0750 {
		return false
	}
	f, ok := info.Sys().(*syscall.Stat_t)
	d, dirOK := dir.Sys().(*syscall.Stat_t)
	return ok && dirOK && f.Nlink == 1 && f.Uid == d.Uid && f.Gid == d.Gid && int(f.Gid) == os.Getegid()
}
