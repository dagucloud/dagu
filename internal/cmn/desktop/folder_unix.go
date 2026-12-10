// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package desktop

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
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
// for the user, never HOME.
func accountHome() (string, error) {
	uid := strconv.Itoa(os.Getuid())
	if account, err := user.LookupId(uid); err == nil && account.HomeDir != "" {
		return account.HomeDir, nil
	}
	// A build without cgo reads only /etc/passwd. getent asks every account
	// source the system uses, such as LDAP. Its path is fixed, so the PATH
	// of the caller does not decide whether the account is found.
	getent := "/usr/bin/getent"
	if !fileutil.IsFile(getent) {
		getent = "/bin/getent"
	}
	out, err := exec.Command(getent, "passwd", uid).Output() //nolint:gosec // a system tool and the ID of the running user
	if err != nil {
		return "", fmt.Errorf("find the home folder of user %s: %w", uid, err)
	}
	line, _, _ := bytes.Cut(out, []byte("\n"))
	fields := strings.Split(strings.TrimSpace(string(line)), ":")
	if len(fields) < 7 || fields[5] == "" {
		return "", fmt.Errorf("find the home folder of user %s: getent gave %q", uid, line)
	}
	return fields[5], nil
}
