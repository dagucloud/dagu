// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package stepprocess

import (
	"context"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest/guesttest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// A stop, a kill, or the end of the context of the command ends a start
// that init does not answer. The stream closes, so that init ends what it
// started, and Wait tells why.
func TestSandboxedUnansweredStart(t *testing.T) {
	for name, tc := range map[string]struct {
		stop *cmdutil.StopRequest
		want error
	}{
		"stop":    {stop: &cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(syscall.SIGTERM)}, want: ErrStoppedBeforeStart},
		"kill":    {stop: &cmdutil.StopRequest{Intent: cmdutil.ForceTermination()}, want: ErrStoppedBeforeStart},
		"context": {want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cmd, init := guesttest.Unanswered(t, ctx)
			p := StartSandboxed(ctx, cmd)
			<-init.Started
			if tc.stop != nil {
				require.NoError(t, p.Stop(*tc.stop))
			} else {
				cancel()
			}
			assert.ErrorIs(t, p.Wait(), tc.want)
			<-init.Closed
		})
	}
}

// A signal that ends no process is lost while the command starts, as for a
// process that does not exist yet, and the start goes on. A stop of the
// command that runs sends it the signal of the stop.
func TestSandboxedSignalWhileStarting(t *testing.T) {
	cmd, init := guesttest.Session(t, context.Background())
	p := StartSandboxed(context.Background(), cmd)
	m, err := init.Next()
	require.NoError(t, err)
	require.IsType(t, wire.Start{}, m)
	require.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(syscall.SIGWINCH)}))
	require.NoError(t, init.Send(wire.Started{Pid: 2}))
	m, err = init.Next()
	require.NoError(t, err)
	require.Equal(t, wire.CloseStdin{}, m)
	go func() {
		assert.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(syscall.SIGTERM)}))
	}()
	m, err = init.Next()
	require.NoError(t, err)
	require.Equal(t, wire.Signal{Number: 15}, m)
	require.NoError(t, init.Send(wire.Exit{Signal: 15}))
	assert.EqualError(t, p.Wait(), "signal: SIGTERM")
}

// A stop at the moment at which init answers the start never leaves the
// command running: either the start ends, and the stream with it, or the
// command gets the signal of the stop. The stop and the answer race, so
// the test starts many commands.
func TestSandboxedStopAtStart(t *testing.T) {
	for range 200 {
		cmd, init := guesttest.Session(t, context.Background())
		answered := make(chan struct{})
		// signal is what init received after it answered: a signal, or nil
		// once the stream closed.
		signal := make(chan wire.Message, 1)
		go func() {
			defer close(signal)
			_, err := init.Next()
			if err == nil {
				err = init.Send(wire.Started{Pid: 2})
			}
			close(answered)
			if err != nil {
				return
			}
			for {
				m, err := init.Next()
				if err != nil {
					return
				}
				if m, ok := m.(wire.Signal); ok {
					signal <- m
					assert.NoError(t, init.Send(wire.Exit{Signal: m.Number}))
					return
				}
			}
		}()
		p := StartSandboxed(context.Background(), cmd)
		<-answered
		require.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(syscall.SIGTERM)}))
		err := p.Wait()
		if m := <-signal; m != nil {
			require.Equal(t, wire.Signal{Number: 15}, m)
			require.EqualError(t, err, "signal: SIGTERM")
		} else {
			require.ErrorIs(t, err, ErrStoppedBeforeStart)
		}
	}
}
