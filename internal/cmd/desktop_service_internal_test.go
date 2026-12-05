// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
)

// TestApplyDesktopServiceListeners shows the desktop service refusing a web
// server or a tunnel that would serve beyond this computer, and another
// process left as its configuration says.
func TestApplyDesktopServiceListeners(t *testing.T) {
	service := &config.DesktopMode{Service: true}
	tests := []struct {
		name    string
		desktop *config.DesktopMode
		host    string
		tunnel  bool
		wantErr string
	}{
		{name: "AllAddresses", desktop: service, host: "0.0.0.0", wantErr: "Dagu Desktop serves only on this computer: host is 0.0.0.0"},
		{name: "EmptyHost", desktop: service, host: "", wantErr: "Dagu Desktop serves only on this computer: host is "},
		{name: "Name", desktop: service, host: "dagu.example.com", wantErr: "Dagu Desktop serves only on this computer: host is dagu.example.com"},
		{name: "Tunnel", desktop: service, host: "127.0.0.1", tunnel: true, wantErr: "Dagu Desktop serves only on this computer: tunnel.enabled is true"},
		{name: "DesktopModeOnly", desktop: &config.DesktopMode{}, host: "0.0.0.0", tunnel: true},
		{name: "OtherProcess", host: "0.0.0.0", tunnel: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Desktop: tt.desktop}
			cfg.Server.Host = tt.host
			cfg.Tunnel.Enabled = tt.tunnel

			err := applyDesktopService(t.Context(), cfg)

			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			assert.NoError(t, err)
			assert.False(t, cfg.Server.LocalSocket, "the configuration is left as it is")
		})
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "127.1.2.3", "::1", "localhost", "LocalHost"} {
		assert.True(t, isLoopbackHost(host), host)
	}
	// A bracketed address does not bind as a host.
	for _, host := range []string{"", "0.0.0.0", "::", "[::1]", "192.168.1.10", "localhost.example.com", "128.0.0.1"} {
		assert.False(t, isLoopbackHost(host), host)
	}
}
