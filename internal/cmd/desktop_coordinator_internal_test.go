// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run that the desktop service launched lists the service's coordinator,
// at the address the service passed, as its only coordinator, registers no
// coordinator, and reaches it on built-in TLS verified against the published
// CA certificate, whatever peer.insecure says.
func TestDesktopCoordinatorAt(t *testing.T) {
	shared := &registeringRegistry{}
	coord, err := desktopCoordinatorAt("127.0.0.1:50055")
	require.NoError(t, err)
	registry := coord.registry(shared)

	members, err := registry.GetServiceMembers(t.Context(), serviceregistry.ServiceNameCoordinator)
	require.NoError(t, err)
	require.Len(t, members, 1)
	assert.Equal(t, "127.0.0.1", members[0].Host)
	assert.Equal(t, 50055, members[0].Port)
	assert.Equal(t, serviceregistry.TLSBuiltin, members[0].TLS)
	require.NoError(t, registry.Register(t.Context(), serviceregistry.ServiceNameCoordinator, serviceregistry.HostInfo{ID: "other"}))
	assert.Empty(t, shared.registered)

	peer := desktopClientPeer(config.Peer{Insecure: true, PublishedCAFile: "peer-ca.crt"})
	start, err := coordinator.ConfigFromPeer(peer).StartTransport()
	require.NoError(t, err)
	assert.Equal(t, "built-in TLS (from peer.ca_cert_file)", start)
}

// The desktop coordinator binds the literal loopback address that its host
// names, so a resolver cannot move it off loopback.
func TestLoopbackIP(t *testing.T) {
	for host, want := range map[string]string{
		"localhost": "127.0.0.1",
		"127.0.0.2": "127.0.0.2",
		"::1":       "::1",
		"[::1]":     "::1",
		"0.0.0.0":   "",
		"":          "",
		"dagu.test": "",
	} {
		got, ok := loopbackIP(host)
		assert.Equal(t, want != "", ok, host)
		assert.Equal(t, want, got, host)
	}
}

// The desktop CLI reads Dagu Desktop's discovery records, not the service
// registry, so an invite that finds no coordinator there says Dagu Desktop
// is stopped or its coordinator is off, and names no registry folder.
func TestWorkerInviteNoDesktopCoordinator(t *testing.T) {
	ctx := &Context{
		Context: t.Context(),
		Config: &config.Config{
			Core:  config.Core{Peer: config.Peer{PublishedCAFile: "peer-ca.crt"}},
			Paths: config.PathsConfig{ServiceRegistryDir: t.TempDir()},
			Sources: map[string]config.ValueSource{
				workerCoordinatorsKey: {Kind: config.SourceKindDefault},
			},
		},
		serverStores:       &file.ServerStores{ServiceRegistry: &registeringRegistry{}},
		desktopCoordinator: &desktopCoordinator{},
	}

	_, err := newInviteClient(ctx)

	require.ErrorIs(t, err, errNoDesktopCoordinator)
}

// registeringRegistry records the services registered in it.
type registeringRegistry struct {
	serviceregistry.ServiceRegistry
	registered []serviceregistry.ServiceName
}

func (r *registeringRegistry) Register(_ context.Context, name serviceregistry.ServiceName, _ serviceregistry.HostInfo) error {
	r.registered = append(r.registered, name)
	return nil
}
