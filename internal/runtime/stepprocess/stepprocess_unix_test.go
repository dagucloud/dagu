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

var kill = cmdutil.StopRequest{Intent: cmdutil.ForceTermination()}

// A kill, or the end of the context of the command, ends a start that init
// does not answer. The stream closes, so that init ends what it started,
// and Wait tells why.
func TestSandboxedUnansweredStart(t *testing.T) {
	for name, tc := range map[string]struct {
		stop *cmdutil.StopRequest
		want error
	}{
		"kill":    {stop: &kill, want: errKilledWhileStarting},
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

// A stop while the command starts leaves the start alone, and reaches the
// command once it runs, with the signal of the stop. A signal that ends no
// process is lost, as for a process that does not exist yet. A kill of the
// command that runs reaches it at once.
func TestSandboxedStopWhileStarting(t *testing.T) {
	cmd, init := guesttest.Session(t, context.Background(), "sleep", "60")
	p := StartSandboxed(context.Background(), cmd)
	m, err := init.Next()
	require.NoError(t, err)
	require.IsType(t, wire.Start{}, m)
	require.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.TerminationFromSignal(syscall.SIGWINCH)}))
	require.NoError(t, p.Stop(cmdutil.StopRequest{Intent: cmdutil.GracefulTermination(syscall.SIGINT)}))
	require.NoError(t, init.Send(wire.Started{Pid: 2}))
	assert.Equal(t, wire.Signal{Number: 2}, nextSignal(t, init))
	go func() { assert.NoError(t, p.Stop(kill)) }()
	assert.Equal(t, wire.Signal{Number: 9}, nextSignal(t, init))
	require.NoError(t, init.Send(wire.Exit{Signal: 9}))
	assert.EqualError(t, p.Wait(), "signal: SIGKILL")
}

// A stop at the moment at which init answers the start never leaves the
// command running. A graceful stop always reaches the command, so that it
// gets its grace period. A kill either ends the start, and the stream with
// it, or reaches the command. The stop and the answer race, so the test
// starts many commands.
func TestSandboxedStopAtStart(t *testing.T) {
	for name, stop := range map[string]cmdutil.StopRequest{
		"graceful stop": {Intent: cmdutil.TerminationFromSignal(syscall.SIGTERM)},
		"kill":          kill,
	} {
		t.Run(name, func(t *testing.T) {
			for range 200 {
				cmd, init := guesttest.Session(t, context.Background(), "sleep", "60")
				answered := make(chan struct{})
				// signal is the signal that init received after it
				// answered, or nil once the stream closed.
				signal := make(chan *wire.Signal, 1)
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
							signal <- &m
							assert.NoError(t, init.Send(wire.Exit{Signal: m.Number}))
							return
						}
					}
				}()
				p := StartSandboxed(context.Background(), cmd)
				<-answered
				require.NoError(t, p.Stop(stop))
				err := p.Wait()
				m := <-signal
				switch {
				case m != nil && stop.Intent.IsForce():
					require.Equal(t, wire.Signal{Number: 9}, *m)
					require.EqualError(t, err, "signal: SIGKILL")
				case m != nil:
					require.Equal(t, wire.Signal{Number: 15}, *m)
					require.EqualError(t, err, "signal: SIGTERM")
				default:
					require.True(t, stop.Intent.IsForce(), "a graceful stop ended the start")
					require.ErrorIs(t, err, errKilledWhileStarting)
				}
			}
		})
	}
}

// nextSignal returns the next signal that init receives, past the other
// messages of the host.
func nextSignal(t *testing.T, init *guesttest.Init) wire.Signal {
	t.Helper()
	for {
		m, err := init.Next()
		require.NoError(t, err)
		if m, ok := m.(wire.Signal); ok {
			return m
		}
	}
}
