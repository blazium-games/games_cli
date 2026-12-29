package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Unlike the saved login, the store credential hasn't been protected by
// DPAPI. Check the ACL on the actual handle before reading any content.
func readStoreFile(path string) ([]byte, error) {
	return readLoginFileChecked(path, func(f *os.File) bool {
		current, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return false
		}
		sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return false
		}
		owner, _, err := sd.Owner()
		if err != nil || owner == nil || !owner.Equals(current.User.Sid) {
			return false
		}
		acl, _, err := sd.DACL()
		if err != nil || acl == nil || acl.AceCount == 0 {
			return false
		}
		for i := uint32(0); i < uint32(acl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if windows.GetAce(acl, i, &ace) != nil {
				return false
			}
			if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
				continue
			}
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
				return false
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.IsValid() || !(sid.Equals(current.User.Sid) || sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
				return false
			}
		}
		return true
	})
}
