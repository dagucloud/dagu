// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/require"
)

func TestChildRetryReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &parallelExecutor{childRetries: make(chan childRetryRequest)}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- e.RetryChildStep(ctx, runtime.ChildStepRetry{}) }()
		call := <-e.childRetries
		// The loop took the request; its decision can arrive after the deadline.
		time.Sleep(2 * time.Second)
		synctest.Wait()
		call.reply <- nil
		require.ErrorIs(t, <-done, runtime.ErrRetryUnconfirmed)

		go func() { done <- e.RetryChildStep(t.Context(), runtime.ChildStepRetry{}) }()
		rejected := errors.New("already queued")
		(<-e.childRetries).reply <- rejected
		require.ErrorIs(t, <-done, rejected)
	})
}
