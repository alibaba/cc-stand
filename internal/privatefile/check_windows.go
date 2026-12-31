package privatefile

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func trusted(s, user *windows.SID) bool {
	return s != nil && (s.Equals(user) || s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid))
}

// Windows synthesizes 0666 for writable files. Inspect the effective file's
// owner and DACL instead, including inherited grants. Reject unknown ACEs,
// null ACLs and any grant to principals outside this user's trusted set.
func Private(path string, _ os.FileInfo) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	return privateSD(sd, user.User.Sid)
}

func privateSD(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) bool {
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner, user) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart)), user) {
			return false
		}
	}
	return true
}

func OwnerRW(path string, info os.FileInfo) bool   { return Private(path, info) }
func Protected(path string, info os.FileInfo) bool { return Private(path, info) }

func descriptor(user *windows.SID, dir bool) (*windows.SECURITY_DESCRIPTOR, error) {
	flags := ""
	if dir {
		flags = "OICI"
	}
	grant := func(sid string) string { return "(A;" + flags + ";FA;;;" + sid + ")" }
	return windows.SecurityDescriptorFromString("D:P" + grant("SY") + grant("BA") + grant(user.String()))
}

// ProtectManaged repairs only app-owned paths, never an imported profile.
// Use the same non-following handle for owner checks and the DACL update.
// Inheritable directory grants also protect new queue and WAL files.
func ProtectManaged(path string, dir bool) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name,
		windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir || (!dir && info.NumberOfLinks != 1) {
		return os.ErrPermission
	}
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	user := token.User.Sid
	old, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := old.Owner()
	if err != nil || !trusted(owner, user) {
		return os.ErrPermission
	}
	if flags, _, err := old.Control(); err == nil && flags&windows.SE_DACL_PROTECTED != 0 && privateSD(old, user) {
		return nil
	}
	sd, err := descriptor(user, dir)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// CreateTemp sets the DACL at creation, before any credentials are written.
// Chmod(0600) alone leaves inherited access grants intact on Windows.
func CreateTemp(dir string) (*os.File, error) {
	return Create(filepath.Join(dir, ".tmp-"+rand.Text()))
}

// Create exclusively creates a new protected file.
func Create(path string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := descriptor(user.User.Sid, false)
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))

	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, &sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
