// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// defaultFolder uses the Local AppData known folder of the user, not the
// LOCALAPPDATA variable.
func defaultFolder() (string, error) {
	localAppData, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(localAppData, "Dagu Desktop"), nil
}
