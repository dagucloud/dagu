// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package tunnel

import (
	"context"
	"net"
	"time"
)

// Status represents the current state of a tunnel connection.
type Status string

const (
	StatusDisabled     Status = "disabled"
	StatusConnecting   Status = "connecting"
	StatusConnected    Status = "connected"
	StatusReconnecting Status = "reconnecting"
	StatusError        Status = "error"
)

// ProviderType represents the tunnel provider.
type ProviderType string

const (
	ProviderTailscale ProviderType = "tailscale"
)

// Info contains information about an active tunnel.
type Info struct {
	Provider  ProviderType `json:"provider"`
	Status    Status       `json:"status"`
	PublicURL string       `json:"publicUrl,omitempty"`
	Error     string       `json:"error,omitempty"`
	StartedAt time.Time    `json:"startedAt"`
	Mode      string       `json:"mode"` // "direct" or "funnel"
	IsPublic  bool         `json:"isPublic"`
}

// Provider defines the interface that all tunnel providers must implement.
type Provider interface {
	// Name returns the provider name (e.g., "tailscale").
	Name() ProviderType

	// Start connects the tunnel and opens its listener.
	Start(ctx context.Context) error

	// Stop gracefully shuts down the tunnel.
	Stop(ctx context.Context) error

	// Listener returns the listener of the requests that come through the
	// tunnel while it is connected, or nil.
	Listener() net.Listener

	// Info returns current tunnel information.
	Info() Info

	// PublicURL returns the public URL when connected.
	// Returns empty string if not connected.
	PublicURL() string

	// IsPublic returns true if the tunnel exposes the service to the public internet.
	IsPublic() bool
}
