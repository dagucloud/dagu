// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
)

const (
	// ineligibleServiceFormat refuses to run the desktop service for a
	// profile whose eligibility verdict is none, with the verdict's message.
	ineligibleServiceFormat = "This profile cannot run in Dagu Desktop: %s"
	// offLoopbackFormat refuses a listener of the desktop service that is
	// not on a loopback address, by its key and value.
	offLoopbackFormat = "Dagu Desktop serves only on this computer: %s is %s"
	// initialAdminIgnored is logged when the desktop service ignores
	// auth.builtin.initial_admin.
	initialAdminIgnored = "auth.builtin.initial_admin is ignored: set up the administrator in Dagu Desktop"
)

// desktopRefusal is a profile or setting that the desktop service refuses to
// start with, worded as Spec 110 states it.
type desktopRefusal string

func (e desktopRefusal) Error() string {
	return string(e)
}

// applyDesktopService applies the service overrides of Spec 110 to cfg when
// it is the configuration of the desktop service, and leaves it unchanged
// otherwise. It refuses a profile that Dagu Desktop cannot run, and a web
// server or tunnel that would serve beyond this computer, before any
// listener opens.
func applyDesktopService(ctx context.Context, cfg *config.Config) error {
	if cfg.Desktop == nil || !cfg.Desktop.Service {
		return nil
	}
	if !isLoopbackHost(cfg.Server.Host) {
		return desktopRefusal(fmt.Sprintf(offLoopbackFormat, "host", cfg.Server.Host))
	}
	if cfg.Tunnel.Enabled {
		return desktopRefusal(fmt.Sprintf(offLoopbackFormat, "tunnel.enabled", strconv.FormatBool(cfg.Tunnel.Enabled)))
	}
	id, err := profileID(cfg)
	if err != nil {
		return err
	}
	eligibility, err := desktopProfileEligibility(ctx, cfg, id)
	if err != nil {
		return err
	}
	if eligibility.Verdict == desktopVerdictNone {
		return desktopRefusal(fmt.Sprintf(ineligibleServiceFormat, eligibility.Message))
	}

	cfg.Server.Auth.Proxy.Enabled = false
	if admin := cfg.Server.Auth.Builtin.InitialAdmin; admin.Username != "" || admin.Password != "" {
		logger.Warn(ctx, initialAdminIgnored)
		cfg.Server.Auth.Builtin.InitialAdmin = config.InitialAdmin{}
	}
	// The window reaches the service only through the socket, and binds its
	// own user there.
	cfg.Server.LocalSocket = true
	cfg.Server.LocalSocketUser = ""
	return nil
}

// isLoopbackHost reports whether host is a loopback address: an IP address in
// 127.0.0.0/8, ::1 with or without brackets, or the name localhost.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}
