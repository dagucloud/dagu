// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// The Desktop folder may be written by the user, SYSTEM, and the
// Administrators group, as the Local AppData folder passes on, and by no
// other account, which could replace the runtime folder.
func TestOpenRuntimeFolderDesktopFolderAccess(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	require.NoError(t, err)
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	require.NoError(t, err)
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	require.NoError(t, err)
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	require.NoError(t, err)

	folder := useFolder(t)
	grantOnly(t, folder, user.User.Sid, system, administrators)
	_, err = OpenRuntimeFolder()
	require.NoError(t, err)

	folder = useFolder(t)
	grantOnly(t, folder, user.User.Sid, everyone)
	_, err = OpenRuntimeFolder()
	require.EqualError(t, err, "Runtime folder "+filepath.Join(folder, "run")+" must be private to this account")
}

// grantOnly gives dir an access list, protected from inheritance, that
// grants full access to each of sids.
func grantOnly(t *testing.T, dir string, sids ...*windows.SID) {
	t.Helper()
	// The entries hold the SIDs as raw addresses, which the collector does
	// not trace.
	var pinner runtime.Pinner
	defer pinner.Unpin()
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(sids))
	for _, sid := range sids {
		pinner.Pin(sid)
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	require.NoError(t, err)
	require.NoError(t, windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
}
