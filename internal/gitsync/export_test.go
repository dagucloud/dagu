// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import "io"

func SafeReadFileWithinBaseForTest(baseDir, targetPath string) ([]byte, error) {
	return safeReadFileWithinBase(baseDir, targetPath)
}

func SafeWriteFileWithinBaseForTest(baseDir, targetPath string, content []byte) error {
	return safeWriteFileWithinBase(baseDir, targetPath, content, 0600)
}

func SafeWriteStreamWithinBaseForTest(baseDir, targetPath string, content io.Reader) error {
	return safeWriteStreamWithinBase(baseDir, targetPath, content, 0600)
}

// SetSSHConfigForTest makes host aliases resolve through hostNames, a map
// from alias to HostName, until the returned func restores the user's
// ssh_config.
func SetSSHConfigForTest(hostNames map[string]string) (restore func()) {
	previous := sshConfig
	sshConfig = fakeSSHConfig(hostNames)
	return func() { sshConfig = previous }
}

type fakeSSHConfig map[string]string

func (c fakeSSHConfig) Get(alias, key string) string {
	if key != "Hostname" {
		return ""
	}
	return c[alias]
}
