// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package agentcli

import (
	"errors"

	winreg "golang.org/x/sys/windows/registry"
)

// hostPolicy returns `HKLM\<key>\<value>` while the 64-bit view of the
// registry of the host has the value name in the key key of
// HKEY_LOCAL_MACHINE, and "" otherwise. A value that cannot be read counts
// as present.
func hostPolicy(key, value string) (string, error) {
	k, err := winreg.OpenKey(winreg.LOCAL_MACHINE, key, winreg.QUERY_VALUE|winreg.WOW64_64KEY)
	if errors.Is(err, winreg.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = k.Close() }()
	if _, _, err := k.GetStringValue(value); errors.Is(err, winreg.ErrNotExist) {
		return "", nil
	}
	return `HKLM\` + key + `\` + value, nil
}
