// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package sshconn

import (
	"context"
	"fmt"
	"net"
	"runtime"
)

func dialVsock(_ context.Context, cid, port uint32) (net.Conn, error) {
	return nil, fmt.Errorf("vsock/%d:%d: vsock hosts are supported on Linux only, not on %s", cid, port, runtime.GOOS)
}
