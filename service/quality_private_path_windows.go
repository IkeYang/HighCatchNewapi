//go:build windows

package service

import (
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func qualityHistoryPathPrivate(path string, file os.FileInfo) bool {
	if !file.Mode().IsRegular() || !qualityHistoryWindowsACLPrivate(path) {
		return false
	}
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	return err == nil && info.IsDir() && qualityHistoryWindowsACLPrivate(directory)
}

func qualityHistoryWindowsACLPrivate(path string) bool {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil {
		return false
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return false
	}
	processUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || processUser == nil || processUser.User.Sid == nil || !owner.Equals(processUser.User.Sid) {
		return false
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		return false
	}
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, index, &ace); err != nil || ace == nil {
			return false
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		principal := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if principal == nil || (!principal.Equals(owner) &&
			!principal.IsWellKnown(windows.WinCreatorOwnerSid) &&
			!principal.IsWellKnown(windows.WinLocalSystemSid) &&
			!principal.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
			return false
		}
	}
	return true
}
