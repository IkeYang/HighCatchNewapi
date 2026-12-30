//go:build !linux

package service

import "os"

func labSharedReplay(string, os.FileInfo) bool { return false }
