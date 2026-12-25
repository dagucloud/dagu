// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"fmt"
	"math"
	"net"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// checkVsock refuses a host written vsock/ with no context ID, and a vsock
// target behind a bastion. A bastion may itself be a vsock host.
func checkVsock(cfg *Config) error {
	_, vsock, err := ir.ParseVsockHost(cfg.Host)
	if err != nil {
		return err
	}
	if cfg.Bastion == nil {
		return nil
	}
	if vsock {
		return ir.ErrVsockBastion
	}
	if _, _, err := ir.ParseVsockHost(cfg.Bastion.Host); err != nil {
		return fmt.Errorf("bastion: %w", err)
	}
	return nil
}

// dialTransport connects to addr, a host:port: over AF_VSOCK when the host is
// vsock/<CID>, and over TCP otherwise.
func dialTransport(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	host, portText, splitErr := net.SplitHostPort(addr)
	cid, vsock, err := ir.ParseVsockHost(host)
	if splitErr != nil || !vsock {
		dialer := net.Dialer{Timeout: timeout}
		return dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portText, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid port: %w", addr, err)
	}
	if port == 0 || port == math.MaxUint32 {
		return nil, fmt.Errorf("%s: invalid port %d: must be between 1 and %d", addr, port, uint32(math.MaxUint32-1))
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return dialVsock(ctx, cid, uint32(port))
}
