// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package owner

import (
	"net"
	"path/filepath"
)

func dial(dir string) (net.Conn, error) {
	return net.Dial("unix", filepath.Join(dir, socketFile))
}

func listen(dir string) (net.Listener, error) {
	return net.Listen("unix", filepath.Join(dir, socketFile))
}
