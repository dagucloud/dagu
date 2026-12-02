// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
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
