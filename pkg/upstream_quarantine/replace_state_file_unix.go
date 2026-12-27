//go:build !windows

package upstreamquarantine

import "os"

func replaceStateFile(source, destination string) error {
	return os.Rename(source, destination)
}
