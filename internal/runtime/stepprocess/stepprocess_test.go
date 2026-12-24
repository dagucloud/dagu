// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stepprocess

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

// A stop of a host process whose command never started has nothing to do.
func TestHostStopUnstarted(t *testing.T) {
	p := &Host{proc: cmdutil.NewManagedProcess(&exec.Cmd{})}
	assert.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(os.Interrupt)}))
}

func TestGate(t *testing.T) {
	t.Run("stop ends the work", func(t *testing.T) {
		var g Gate
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- g.Do(context.Background(), func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		<-started
		g.Stop()
		select {
		case err := <-done:
			assert.ErrorIs(t, err, ErrStoppedBeforeStart)
		case <-time.After(10 * time.Second):
			t.Fatal("the work did not end at the stop")
		}
	})
	t.Run("no work after a stop", func(t *testing.T) {
		var g Gate
		g.Stop()
		ran := false
		err := g.Do(context.Background(), func(context.Context) error {
			ran = true
			return nil
		})
		assert.ErrorIs(t, err, ErrStoppedBeforeStart)
		assert.False(t, ran)
	})
	t.Run("the error of the work", func(t *testing.T) {
		var g Gate
		failed := errors.New("failed")
		require.ErrorIs(t, g.Do(context.Background(), func(context.Context) error { return failed }), failed)
	})
}
