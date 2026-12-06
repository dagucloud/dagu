// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

const (
	// ineligibleServiceFormat refuses to run the desktop service for a
	// profile whose eligibility verdict is none, with the verdict's message.
	ineligibleServiceFormat = "This profile cannot run in Dagu Desktop: %s"
	// initialAdminIgnored is the warning of the desktop service that ignores
	// auth.builtin.initial_admin.
	initialAdminIgnored = "auth.builtin.initial_admin is ignored: set up the administrator in Dagu Desktop"
)

// applyDesktopService applies the service overrides of Spec 110 to cfg when
// it is the configuration of the desktop service, and leaves it unchanged
// otherwise. It refuses a profile that Dagu Desktop cannot run, and a web
// server or tunnel that would serve beyond this computer, and creates
// nothing. The warnings it adds to cfg are for the caller to log.
// prepareDesktopCoordinator sets the coordinator.
func applyDesktopService(ctx context.Context, cfg *config.Config) error {
	if !isDesktopService(cfg) {
		return nil
	}
	host, ok := loopbackIP(cfg.Server.Host)
	if !ok {
		return desktopServiceError(fmt.Sprintf(desktopLoopbackFormat, "host", cfg.Server.Host))
	}
	if cfg.Tunnel.Enabled {
		return desktopServiceError(fmt.Sprintf(desktopLoopbackFormat, "tunnel.enabled", strconv.FormatBool(cfg.Tunnel.Enabled)))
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
		return desktopServiceError(fmt.Sprintf(ineligibleServiceFormat, eligibility.Message))
	}

	// The literal address binds loopback whatever a resolver says of a name.
	cfg.Server.Host = host
	cfg.Server.Auth.Proxy.Enabled = false
	if admin := cfg.Server.Auth.Builtin.InitialAdmin; admin.Username != "" || admin.Password != "" {
		cfg.Warnings = append(cfg.Warnings, initialAdminIgnored)
		cfg.Server.Auth.Builtin.InitialAdmin = config.InitialAdmin{}
	}
	// The window reaches the service only through the socket, and binds its
	// own user there.
	cfg.Server.LocalSocket = true
	cfg.Server.LocalSocketUser = ""
	return nil
}
