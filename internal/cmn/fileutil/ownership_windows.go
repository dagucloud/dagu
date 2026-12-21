// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// fileDeleteChild is the right to delete any entry of a folder.
	fileDeleteChild = 0x40
	// folderWriteRights are the rights that let an account add, delete, or
	// rename entries of a folder, or change who may.
	folderWriteRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | fileDeleteChild |
		windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL
)

// folderSecurity is the owner and access list of a folder, as the process
// sees them.
type folderSecurity struct {
	dir  string
	user *windows.SID
	sd   *windows.SECURITY_DESCRIPTOR
}

// CheckPrivate fails unless dir is a folder that the user owns and whose
// access list, protected from inheritance, grants access only to the user.
func CheckPrivate(dir string) error {
	security, err := readFolderSecurity(dir)
	if err != nil {
		return err
	}
	control, _, err := security.sd.Control()
	if err != nil {
		return err
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return fmt.Errorf("%s inherits access from its parent", dir)
	}
	return security.forEachGrant(func(sid *windows.SID, _ *windows.ACCESS_ALLOWED_ACE) error {
		if !sid.Equals(security.user) {
			return fmt.Errorf("%s grants access to %s", dir, sid)
		}
		return nil
	})
}

// CheckOnlyOwnerWrites fails unless dir is a folder that the user owns and
// that no other non-administrative account can write.
func CheckOnlyOwnerWrites(dir string) error {
	security, err := readFolderSecurity(dir)
	if err != nil {
		return err
	}
	return security.forEachGrant(func(sid *windows.SID, ace *windows.ACCESS_ALLOWED_ACE) error {
		// An entry that only folders and files created later inherit grants
		// nothing on dir.
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&folderWriteRights == 0 {
			return nil
		}
		if !sid.Equals(security.user) && !isAdministrative(sid) {
			return fmt.Errorf("%s lets %s write it", dir, sid)
		}
		return nil
	})
}

// readFolderSecurity reads the security of dir, a folder and not a link or
// junction to one, and fails unless the user owns it.
func readFolderSecurity(dir string) (*folderSecurity, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Type() != fs.ModeDir {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.GetNamedSecurityInfo(longPath(dir), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, &os.PathError{Op: "read security", Path: dir, Err: err}
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	// An elevated administrator may give what it creates to the
	// Administrators group.
	if !owner.Equals(token.User.Sid) && !isAdministrative(owner) {
		return nil, fmt.Errorf("%s belongs to %s", dir, owner)
	}
	return &folderSecurity{dir: dir, user: token.User.Sid, sd: sd}, nil
}

// forEachGrant calls fn with each entry of the access list that grants
// access, and fails at the first error of fn. A missing access list grants
// everyone access.
func (s *folderSecurity) forEachGrant(fn func(*windows.SID, *windows.ACCESS_ALLOWED_ACE) error) error {
	dacl, _, err := s.sd.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return fmt.Errorf("%s has no access list", s.dir)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return errors.New(s.dir + " has an access entry of an unknown kind")
		}
		// The SID of an ACCESS_ALLOWED_ACE starts at SidStart.
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)) //nolint:gosec // See above.
		if err := fn(sid, ace); err != nil {
			return err
		}
	}
	return nil
}

// isAdministrative reports whether sid is SYSTEM or the Administrators
// group, which can take over any file.
func isAdministrative(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
}
