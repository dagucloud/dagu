// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package desktop

import (
	"errors"
	"os/user"
	"path/filepath"
	"runtime"
)

func defaultFolder() (string, error) {
	home, err := accountHome()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "Dagu Desktop"), nil
	}
	return filepath.Join(home, ".local", "share", "dagu-desktop"), nil
}

// accountHome returns the home folder that the OS account database records
// for the user, not HOME. A Linux build without cgo reads /etc/passwd, and
// falls back to HOME for a user it does not list, such as one from LDAP.
func accountHome() (string, error) {
	current, err := user.Current()
	if err != nil {
		return "", err
	}
	if current.HomeDir == "" {
		return "", errors.New("the user account records no home folder")
	}
	return current.HomeDir, nil
}
