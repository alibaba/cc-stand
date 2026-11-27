//go:build windows

package dingconfig

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func atomicReplaceFile(source, target string) error {
	return atomicReplaceWithSecurity(windowsAtomicSecurityBackend{}, source, target)
}

type windowsAtomicSecurityBackend struct{}

func (windowsAtomicSecurityBackend) targetExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (windowsAtomicSecurityBackend) securePrivate(path string) error {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	sids := []*windows.SID{tokenUser.User.Sid}
	if !windows.EqualSid(tokenUser.User.Sid, systemSID) {
		sids = append(sids, systemSID)
	}
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(sids))
	for _, sid := range sids {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
}

func (windowsAtomicSecurityBackend) securityDescriptor(path string) (string, error) {
	descriptor, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return "", err
	}
	return descriptor.String(), nil
}

func (windowsAtomicSecurityBackend) replaceExisting(source, target string, flags uint32) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// Flags must remain zero. In particular, 0x2 is
	// REPLACEFILE_IGNORE_MERGE_ERRORS, not write-through; using it would turn an
	// ACL merge failure into a successful but potentially broadened replace.
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	replaceFile := kernel32.NewProc("ReplaceFileW")
	result, _, callErr := replaceFile.Call(
		uintptr(unsafe.Pointer(to)),
		uintptr(unsafe.Pointer(from)),
		0,
		uintptr(flags),
		0,
		0,
	)
	if result == 0 {
		if callErr != nil && !errors.Is(callErr, windows.ERROR_SUCCESS) {
			return callErr
		}
		return windows.GetLastError()
	}
	return nil
}

func (windowsAtomicSecurityBackend) moveNew(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
