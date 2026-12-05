// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

const (
	// desktopOwnCertificatesMessage refuses a desktop service whose
	// coordinator would serve own certificates (Spec 110).
	desktopOwnCertificatesMessage = "Dagu Desktop runs the coordinator with built-in TLS only: remove peer.cert_file and peer.key_file"
	// desktopLoopbackFormat refuses a listener of the desktop service, by
	// its key and value, that is not on a loopback address (Spec 110).
	desktopLoopbackFormat = "Dagu Desktop serves only on this computer: %s is %s"
	// coordinatorEnabledKey is the key that turns the coordinator on.
	coordinatorEnabledKey = "coordinator.enabled"
)

// desktopCoordinator is the coordinator of the Dagu Desktop service. It does
// not register in the service registry: the service's clients, and the runs
// the service launches, reach it at the address it listens on.
type desktopCoordinator struct {
	// member is its entry for clients, once it listens.
	member atomic.Pointer[serviceregistry.HostInfo]
}

// desktopServiceError is a setting that the desktop service refuses, with
// the message of Spec 110.
type desktopServiceError string

func (e desktopServiceError) Error() string {
	return string(e)
}

// isDesktopService reports whether a start-all of cfg runs as the desktop
// service of Spec 110. A start-all in desktop mode stands for it until
// start-all takes --lifeline.
func isDesktopService(cfg *config.Config) bool {
	return cfg.Desktop != nil
}

// prepareDesktopCoordinator sets the coordinator of a start-all that runs as
// the desktop service, as Spec 110 states: off unless coordinator.enabled is
// set, and otherwise on a loopback address, advertised there, with built-in
// TLS only and the peer token required. It fails for own certificates or an
// address other than loopback. It returns nil for another start-all, or
// when the coordinator is off.
func prepareDesktopCoordinator(cfg *config.Config) (*desktopCoordinator, error) {
	if !isDesktopService(cfg) {
		return nil, nil
	}
	coord := &cfg.Coordinator
	if cfg.Sources[coordinatorEnabledKey].Kind == config.SourceKindDefault {
		coord.Enabled = false
	}
	if !coord.Enabled {
		return nil, nil
	}
	if peer := cfg.Core.Peer; peer.CertFile != "" || peer.KeyFile != "" {
		return nil, desktopServiceError(desktopOwnCertificatesMessage)
	}
	host, ok := loopbackIP(coord.Host)
	if !ok {
		return nil, desktopServiceError(fmt.Sprintf(desktopLoopbackFormat, "coordinator.host", coord.Host))
	}
	coord.Host, coord.Advertise = host, host
	coord.RequireTLS = true
	coord.RequireToken = true
	return &desktopCoordinator{}, nil
}

// desktopCoordinatorAt returns the coordinator of the desktop service at
// address, which the service passed to the run it launched, or nil for an
// empty address.
func desktopCoordinatorAt(address string) (*desktopCoordinator, error) {
	if address == "" {
		return nil, nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("coordinator of the Dagu Desktop service: %w", err)
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return nil, fmt.Errorf("coordinator of the Dagu Desktop service: %w", err)
	}
	coord := &desktopCoordinator{}
	coord.member.Store(&serviceregistry.HostInfo{
		ID:     address,
		Host:   host,
		Port:   number,
		Status: serviceregistry.ServiceStatusActive,
		TLS:    serviceregistry.TLSBuiltin,
	})
	return coord, nil
}

// listening records that the coordinator, whose instance ID is id, listens
// on addr, and passes addr to the runs launched from now on.
func (c *desktopCoordinator) listening(id string, addr net.Addr) {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return
	}
	c.member.Store(&serviceregistry.HostInfo{
		ID:        id,
		Host:      tcp.IP.String(),
		Port:      tcp.Port,
		Status:    serviceregistry.ServiceStatusActive,
		StartedAt: time.Now(),
		TLS:       serviceregistry.TLSBuiltin,
	})
	launcher.PassCoordinator(tcp.String())
}

// registry returns shared, the service registry, with the coordinator in
// place of the coordinators that shared lists.
func (c *desktopCoordinator) registry(shared serviceregistry.ServiceRegistry) serviceregistry.ServiceRegistry {
	return desktopCoordinatorRegistry{ServiceRegistry: shared, coordinator: c}
}

// persistence returns p with the coordinator in place of the coordinators
// of its service registry. A nil coordinator returns p.
func (c *desktopCoordinator) persistence(p Persistence) Persistence {
	if c != nil {
		p.ServiceRegistry = c.registry(p.ServiceRegistry)
	}
	return p
}

// clientConfig returns cfg with the peer settings of the clients of the
// coordinator, from desktopClientPeer. A nil coordinator returns cfg.
func (c *desktopCoordinator) clientConfig(cfg *config.Config) *config.Config {
	if c == nil {
		return cfg
	}
	clone := *cfg
	clone.Core.Peer = desktopClientPeer(cfg.Core.Peer)
	return &clone
}

// desktopClientPeer returns the peer settings of a client of the desktop
// coordinator, from peer, those of the process: built-in TLS verified
// against the published CA certificate, as with peer.ca_cert_file set to
// it, and the peer token.
func desktopClientPeer(peer config.Peer) config.Peer {
	return config.Peer{
		MaxRetries:      peer.MaxRetries,
		RetryInterval:   peer.RetryInterval,
		Token:           peer.Token,
		TokenFile:       peer.TokenFile,
		CACertFile:      peer.PublishedCAFile,
		PublishedCAFile: peer.PublishedCAFile,
		FallbackFile:    peer.FallbackFile,
	}
}

// desktopCoordinatorRegistry is a service registry that lists the desktop
// coordinator as the only coordinator, and leaves it out of the registry
// it wraps.
type desktopCoordinatorRegistry struct {
	serviceregistry.ServiceRegistry
	coordinator *desktopCoordinator
}

// Register registers every service but the coordinator.
func (r desktopCoordinatorRegistry) Register(ctx context.Context, name serviceregistry.ServiceName, host serviceregistry.HostInfo) error {
	if name == serviceregistry.ServiceNameCoordinator {
		return nil
	}
	return r.ServiceRegistry.Register(ctx, name, host)
}

// GetServiceMembers lists the desktop coordinator, once it listens, as the
// coordinators, and the other services as the wrapped registry does.
func (r desktopCoordinatorRegistry) GetServiceMembers(ctx context.Context, name serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	if name != serviceregistry.ServiceNameCoordinator {
		return r.ServiceRegistry.GetServiceMembers(ctx, name)
	}
	if member := r.coordinator.member.Load(); member != nil {
		return []serviceregistry.HostInfo{*member}, nil
	}
	return nil, nil
}

// loopbackIP returns the IP address of host, a loopback address: an IP
// address in 127.0.0.0/8 or ::1, bracketed or not, or the name localhost,
// which gives 127.0.0.1 whatever the resolver says. It reports false for
// another host.
func loopbackIP(host string) (string, bool) {
	if strings.EqualFold(host, "localhost") {
		return "127.0.0.1", true
	}
	ip := net.ParseIP(unbracketed(host))
	if ip == nil || !ip.IsLoopback() {
		return "", false
	}
	return ip.String(), true
}
