// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package guest_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest/guesttest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// fakeInit is the side of init of a session stream, scripted by a test,
// whose read and send fail the test when the stream fails.
type fakeInit struct {
	t *testing.T
	*guesttest.Init
}

// session returns a command of a session stream whose other end is f.
func session(t *testing.T, ctx context.Context, name string, arg ...string) (*guest.Cmd, *fakeInit) {
	t.Helper()
	cmd, init := guesttest.Session(t, ctx, name, arg...)
	cmd.Dir = "/work"
	return cmd, &fakeInit{t: t, Init: init}
}

func (f *fakeInit) read() wire.Message {
	f.t.Helper()
	m, err := f.Next()
	require.NoError(f.t, err)
	return m
}

func (f *fakeInit) send(m wire.Message) {
	f.t.Helper()
	require.NoError(f.t, f.Send(m))
}

// start answers Start with Started, and returns the Start.
func (f *fakeInit) start() wire.Start {
	f.t.Helper()
	start, ok := f.read().(wire.Start)
	require.True(f.t, ok)
	f.send(wire.Started{Pid: 2})
	return start
}

func TestRun(t *testing.T) {
	t.Parallel()

	cmd, init := session(t, context.Background(), "cat", "-")
	cmd.Env = []string{"PATH=/image", "HOME=/root", "PATH=/bin"}
	cmd.Shares = []guest.Share{{Name: "1", Path: "/work"}}
	cmd.Exclude = []string{"node_modules"}
	cmd.Hidden = []string{"/etc/claude-code"}
	cmd.GitConfig = "[user]\n\tname = Ann\n"
	cmd.Stdin = strings.NewReader("input")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var refusals []guest.Refusal
	cmd.Refused = func(r guest.Refusal) { refusals = append(refusals, r) }

	go func() {
		start := init.start()
		assert.Equal(t, wire.Start{
			Args: []string{"cat", "-"}, Env: []string{"HOME=/root", "PATH=/bin"}, Dir: "/work",
			Shares: []wire.Share{{Name: "1", Path: "/work"}}, Exclude: []string{"node_modules"}, Hidden: []string{"/etc/claude-code"},
			GitConfig: "[user]\n\tname = Ann\n",
		}, start)
		assert.Equal(t, wire.Stdin("input"), init.read())
		assert.Equal(t, wire.CloseStdin{}, init.read())
		init.send(wire.Stdout("input"))
		init.send(wire.Stderr("warning"))
		init.send(wire.Refused{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed})
		init.send(wire.Exit{Code: 3})
	}()

	err := cmd.Run()
	var exitErr *guest.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 3, exitErr.Code)
	assert.Equal(t, "exit status 3", err.Error())
	assert.Equal(t, "input", stdout.String())
	assert.Equal(t, "warning", stderr.String())
	assert.Equal(t, []guest.Refusal{{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed}}, refusals)
}

// A command whose configuration of git the sandbox did not keep runs, and
// GitConfigFailed hears why before Start returns.
func TestGitConfigFailed(t *testing.T) {
	t.Parallel()

	const reason = "/etc/gitconfig is a symbolic link"
	cmd, init := session(t, context.Background(), "true")
	cmd.GitConfig = "[user]\n\tname = Ann\n"
	var reasons []string
	cmd.GitConfigFailed = func(r string) { reasons = append(reasons, r) }
	go func() {
		_, ok := init.read().(wire.Start)
		assert.True(t, ok)
		init.send(wire.Started{Pid: 2, GitConfigErr: reason})
		init.send(wire.Exit{})
	}()

	require.NoError(t, cmd.Start())
	assert.Equal(t, []string{reason}, reasons)
	require.NoError(t, cmd.Wait())
}

// TestLimit checks that the error of a command names the limit at which Dagu
// killed a process of it, or ended the sandbox, and that every limit reaches
// Limited.
func TestLimit(t *testing.T) {
	t.Parallel()

	const disk = "the sandbox has used 19GiB of its disk of 20GiB"
	const memory = "the sandbox used 5GiB of memory, over its limit of 4GiB"
	for name, tc := range map[string]struct {
		end  func(*fakeInit)
		want string
	}{
		"a killed process": {
			end:  func(f *fakeInit) { f.send(wire.Exit{Signal: 9}) },
			want: "signal: SIGKILL: " + memory,
		},
		"an ended sandbox": {
			end:  func(f *fakeInit) { _ = f.Close() },
			want: guest.ErrEnded.Error() + ": " + memory,
		},
	} {
		cmd, init := session(t, context.Background(), "true")
		var limits []guest.Limit
		cmd.Limited = func(l guest.Limit) { limits = append(limits, l) }
		go func() {
			init.start()
			init.send(wire.Limit{Kind: wire.LimitDisk, Text: disk})
			init.send(wire.Limit{Kind: wire.LimitMemory, Text: memory, Killed: true})
			tc.end(init)
		}()
		err := cmd.Run()
		require.Error(t, err, name)
		assert.Equal(t, tc.want, err.Error(), name)
		assert.Equal(t, []guest.Limit{{Kind: wire.LimitDisk, Text: disk}, {Kind: wire.LimitMemory, Text: memory}}, limits, name)
	}
}

func TestStartFailed(t *testing.T) {
	t.Parallel()

	cmd, init := session(t, context.Background(), "missing")
	go func() {
		init.read()
		init.send(wire.StartFailed{Reason: `"missing" is not in the PATH of the command`})
	}()
	err := cmd.Start()
	require.ErrorContains(t, err, `"missing" is not in the PATH`)
	assert.Error(t, cmd.Wait())
	_, err = init.Next()
	assert.ErrorIs(t, err, io.EOF, "the stream of a command that did not start closes")
}

// TestLookUp checks that a look-up sends the place of the command with the
// names, takes the paths of the answer in order, and refuses an answer of
// another number of paths. The command does not start.
func TestLookUp(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		found wire.Found
		want  []string
		err   error
	}{
		"found":       {found: wire.Found{Paths: []string{"/usr/bin/claude", ""}}, want: []string{"/usr/bin/claude", ""}},
		"other count": {found: wire.Found{Paths: []string{"/usr/bin/claude"}}, err: wire.ErrProtocol},
	} {
		cmd, init := session(t, context.Background(), "claude")
		cmd.Env, cmd.Shares, cmd.Exclude = []string{"PATH=/bin"}, []guest.Share{{Name: "a", Path: "/work"}}, []string{"node_modules"}
		go func() {
			m, err := init.Next()
			if !assert.NoError(t, err, name) {
				return
			}
			assert.Equal(t, wire.LookUp{
				Names: []string{"claude", "/lib/ld-musl-x86_64.so.1"}, Env: cmd.Env, Dir: "/work", Shares: cmd.Shares, Exclude: cmd.Exclude,
			}, m, name)
			assert.NoError(t, init.Send(tc.found), name)
		}()
		paths, err := cmd.LookUp("claude", "/lib/ld-musl-x86_64.so.1")
		if tc.err != nil {
			assert.ErrorIs(t, err, tc.err, name)
			continue
		}
		require.NoError(t, err, name)
		assert.Equal(t, tc.want, paths, name)
		_, err = init.Next()
		assert.ErrorIs(t, err, io.EOF, "%s: the stream of a look-up closes", name)
		assert.Error(t, cmd.Start(), "%s: a command that looked up does not start", name)
	}
}

// TestDoneContextStartsNothing checks that a context that is done already
// starts nothing in the sandbox. The close of the stream and the write of
// Start race, so the test starts many commands.
func TestDoneContextStartsNothing(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 200 {
		cmd, init := session(t, ctx, "true")
		received := make(chan wire.Message, 1)
		go func() {
			m, _ := init.Next()
			received <- m
		}()
		require.ErrorIs(t, cmd.Start(), context.Canceled)
		require.Nil(t, <-received, "init received a command")
	}
}

// TestStartContext checks that the context of a start ends a start that init
// does not answer, which closes the stream, and leaves a command that runs
// to the signals that it gets: its end sends no kill.
func TestStartContext(t *testing.T) {
	t.Parallel()

	t.Run("ends an unanswered start", func(t *testing.T) {
		cause := errors.New("the step stopped")
		ctx, cancel := context.WithCancelCause(context.Background())
		cmd, init := session(t, context.Background(), "sleep", "60")
		go func() {
			init.read()
			cancel(cause)
		}()
		require.ErrorIs(t, cmd.StartContext(ctx), cause)
		_, err := init.Next()
		assert.ErrorIs(t, err, io.EOF)
	})
	t.Run("leaves a command that runs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cmd, init := session(t, context.Background(), "sleep", "60")
			go init.start()
			require.NoError(t, cmd.StartContext(ctx))
			cancel()
			// A kill that the end sent would now wait for init to read it.
			synctest.Wait()
			go func() { assert.NoError(t, cmd.Signal(syscall.SIGTERM)) }()
			assert.Equal(t, wire.Signal{Number: 15}, init.read())
			init.send(wire.Exit{Signal: 15})
			assert.EqualError(t, cmd.Wait(), "signal: SIGTERM")
		})
	})
}

// TestInvalidMessages keeps a message that cannot be sent apart from the
// end of the sandbox.
func TestInvalidMessages(t *testing.T) {
	t.Parallel()

	cmd, _ := session(t, context.Background(), "true")
	cmd.Env = []string{strings.Repeat("x", 5<<20)}
	err := cmd.Start()
	require.ErrorIs(t, err, wire.ErrInvalid)
	assert.NotErrorIs(t, err, guest.ErrEnded)

	cmd, init := session(t, context.Background(), "sh")
	cmd.Terminal = &guest.TerminalSize{Rows: 24, Cols: 80}
	go init.start()
	require.NoError(t, cmd.Start())
	assert.Equal(t, wire.CloseStdin{}, init.read())
	err = cmd.Resize(guest.TerminalSize{})
	require.ErrorIs(t, err, wire.ErrInvalid)
	assert.NotErrorIs(t, err, guest.ErrEnded)
	init.send(wire.Exit{})
	require.NoError(t, cmd.Wait())
}

// TestStdinWindow checks that the host sends no more input than init has
// granted.
func TestStdinWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		cmd, init := session(t, context.Background(), "cat")
		cmd.Stdin = bytes.NewReader(make([]byte, 2*wire.StdinWindow))
		go init.start()
		require.NoError(t, cmd.Start())

		var received atomic.Int64
		go func() {
			for {
				m, err := init.Next()
				if err != nil {
					return
				}
				if data, ok := m.(wire.Stdin); ok {
					received.Add(int64(len(data)))
				}
			}
		}()
		// Wait returns once the host is blocked: it sent all that it may.
		synctest.Wait()
		assert.Equal(t, int64(wire.StdinWindow), received.Load())
		init.send(wire.StdinCredit{Bytes: 1000})
		synctest.Wait()
		assert.Equal(t, int64(wire.StdinWindow+1000), received.Load())

		init.send(wire.Exit{})
		require.NoError(t, cmd.Wait())
	})
}

func TestHostileInit(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		terminal bool
		messages []wire.Message
		want     error
	}{
		"a second Started":              {messages: []wire.Message{wire.Started{Pid: 2}}, want: wire.ErrProtocol},
		"a message that the host sends": {messages: []wire.Message{wire.Answer{}}, want: wire.ErrProtocol},
		"error output from a terminal":  {terminal: true, messages: []wire.Message{wire.Stderr("x")}, want: wire.ErrProtocol},
		"a credit over the window":      {messages: []wire.Message{wire.StdinCredit{Bytes: 1}}, want: wire.ErrProtocol},
		"a record of no setup":          {messages: []wire.Message{wire.SetupNotRecorded{Reason: "x"}}, want: wire.ErrProtocol},
		"the end of the stream":         {want: guest.ErrEnded},
	} {
		cmd, init := session(t, context.Background(), "true")
		if tc.terminal {
			cmd.Terminal = &guest.TerminalSize{Rows: 24, Cols: 80}
		}
		go func() {
			init.start()
			if tc.terminal {
				assert.Equal(t, wire.CloseStdin{}, init.read())
			}
			for _, m := range tc.messages {
				// The host can hang up before it reads the whole frame.
				_ = init.Send(m)
			}
			_ = init.Close()
		}()
		require.NoError(t, cmd.Start(), name)
		assert.ErrorIs(t, cmd.Wait(), tc.want, name)
	}
}

// setupName names a setup, as a SHA-256 in hexadecimal digits.
const setupName = "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"

// TestSetup checks that a setup sends its name, that Waiting and Started
// come before Start returns, in order, that NotRecorded comes after the
// output, and that a setup that the sandbox ran before does not start.
func TestSetup(t *testing.T) {
	t.Parallel()

	t.Run("waits and runs", func(t *testing.T) {
		cmd, init := session(t, context.Background(), "/bin/sh", "-e", "-c", "apk add git")
		cmd.Setup = setupName
		var log bytes.Buffer
		cmd.Waiting = func() { log.WriteString("waiting\n") }
		cmd.Started = func() { log.WriteString("started\n") }
		cmd.NotRecorded = func(reason string) { log.WriteString("\nnot recorded: " + reason) }
		cmd.Stdout = &log
		go func() {
			start, ok := init.read().(wire.Start)
			assert.True(t, ok)
			assert.Equal(t, setupName, start.Setup)
			init.send(wire.SetupWaits{})
			init.send(wire.Started{Pid: 2})
			init.send(wire.Stdout("installed"))
			init.send(wire.SetupNotRecorded{Reason: "no space left on device"})
			init.send(wire.Exit{})
		}()
		require.NoError(t, cmd.Run())
		assert.Equal(t, "waiting\nstarted\ninstalled\nnot recorded: no space left on device", log.String())
	})
	for name, answers := range map[string][]wire.Message{
		"ran before":          {wire.SetupDone{}},
		"ran while it waited": {wire.SetupWaits{}, wire.SetupDone{}},
	} {
		t.Run(name, func(t *testing.T) {
			cmd, init := session(t, context.Background(), "/bin/sh", "-e", "-c", "apk add git")
			cmd.Setup = setupName
			cmd.Started = func() { t.Error("a setup that ran before started") }
			go func() {
				init.read()
				for _, m := range answers {
					init.send(m)
				}
			}()
			require.ErrorIs(t, cmd.Start(), guest.ErrSetupDone)
			_, err := init.Next()
			assert.ErrorIs(t, err, io.EOF, "the stream of a setup that ran before closes")
		})
	}
}

// TestHostileSetup checks that the answers of init to a setup come only for
// a setup, and SetupWaits only once.
func TestHostileSetup(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		setup    string
		messages []wire.Message
	}{
		"waits for no setup":  {messages: []wire.Message{wire.SetupWaits{}, wire.Started{Pid: 2}}},
		"ran no setup before": {messages: []wire.Message{wire.SetupDone{}}},
		"waits twice":         {setup: setupName, messages: []wire.Message{wire.SetupWaits{}, wire.SetupWaits{}}},
	} {
		cmd, init := session(t, context.Background(), "true")
		cmd.Setup = tc.setup
		go func() {
			init.read()
			for _, m := range tc.messages {
				_ = init.Send(m)
			}
			_ = init.Close()
		}()
		assert.ErrorIs(t, cmd.Start(), wire.ErrProtocol, name)
	}
}

func TestContextKills(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cmd, init := session(t, ctx, "sleep", "60")
		go init.start()
		require.NoError(t, cmd.Start())
		cancel()
		assert.Equal(t, wire.Signal{Number: 9}, init.read())
		init.send(wire.Exit{Signal: 9})
		assert.EqualError(t, cmd.Wait(), "signal: SIGKILL")
	})
}

// TestContextCause checks that a command whose ctx ended with a cause
// before its stream closed reports the cause, and not the end of the
// sandbox.
func TestContextCause(t *testing.T) {
	t.Parallel()

	cause := errors.New("the step ended")
	ctx, cancel := context.WithCancelCause(context.Background())
	cmd, init := session(t, ctx, "sleep", "60")
	go init.start()
	require.NoError(t, cmd.Start())
	cancel(cause)
	assert.Equal(t, wire.Signal{Number: 9}, init.read())
	require.NoError(t, init.Close())
	err := cmd.Wait()
	assert.ErrorIs(t, err, cause)
	assert.NotErrorIs(t, err, guest.ErrEnded)
}

// TestContextKillsWithoutInit lets go of a command whose init neither
// reads the kill nor reports the end.
func TestContextKillsWithoutInit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cmd, init := session(t, ctx, "sleep", "60")
		go init.start()
		require.NoError(t, cmd.Start())
		cancel()
		assert.True(t, errors.Is(cmd.Wait(), context.Canceled))
	})
}

// TestStdinFails reports a read of the input that failed, which ends the
// input as its end does.
func TestStdinFails(t *testing.T) {
	t.Parallel()

	cmd, init := session(t, context.Background(), "cat")
	cmd.Stdin = iotest.ErrReader(errors.New("disk failed"))
	go func() {
		init.start()
		assert.Equal(t, wire.CloseStdin{}, init.read())
		init.send(wire.Exit{})
	}()
	assert.ErrorContains(t, cmd.Run(), "disk failed")
}
