// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fileserviceregistry "github.com/dagucloud/dagu/v2/internal/persis/file/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// start-all waits for the runs it stopped however long their cleanup takes,
// past its services' stop timeout, and only then gives the services that
// timeout.
func TestAwaitStop(t *testing.T) {
	t.Parallel()

	t.Run("RunsOutlastTheTimeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runsDone := make(chan struct{})
			var services sync.WaitGroup
			stopped := make(chan bool, 1)
			go func() { stopped <- awaitStop(runsDone, &services, time.Second) }()

			time.Sleep(time.Minute)
			synctest.Wait()
			assert.Empty(t, stopped, "returned before the runs ended")
			close(runsDone)
			assert.True(t, <-stopped)
		})
	})
	t.Run("ServicesOutlastTheTimeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runsDone := make(chan struct{})
			close(runsDone)
			var services sync.WaitGroup
			release := make(chan struct{})
			services.Go(func() { <-release })

			began := time.Now()
			assert.False(t, awaitStop(runsDone, &services, time.Second))
			assert.Equal(t, time.Second, time.Since(began))
			close(release)
			services.Wait()
		})
	})
}

// A service that runs with the server leaves the service registry only
// with the server, so a project delete still waits for the process.
func TestSharedRegistrationKeepsServerListed(t *testing.T) {
	ctx := context.Background()
	registry := fileserviceregistry.New(t.TempDir())
	require.NoError(t, registry.Register(ctx, serviceregistry.ServiceNameServer, serviceregistry.HostInfo{ID: "server-1"}))
	t.Cleanup(func() { registry.Unregister(ctx) })
	shared := sharedRegistration{registry}
	require.NoError(t, shared.Register(ctx, serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "scheduler-1"}))

	shared.Unregister(ctx)
	members, err := registry.GetServiceMembers(ctx, serviceregistry.ServiceNameServer)
	require.NoError(t, err)
	require.Len(t, members, 1)
}

// Servers that share a host name and process ID, as containers can, get
// entries of their own in the service registry.
func TestServerInstanceIDsDiffer(t *testing.T) {
	require.NotEqual(t, serverInstanceID("host"), serverInstanceID("host"))
}
