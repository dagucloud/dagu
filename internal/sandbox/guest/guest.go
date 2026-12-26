// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package guest is the client on the host that runs a command in a sandbox,
// the guest, as package os/exec runs one on the host. A command takes a
// session stream of package wire, whose hello was read, and talks over it to
// init, the first process of the sandbox, through the owner of the sandbox,
// which package owner runs. Everything that comes over the stream is
// treated as hostile: a message that breaks the protocol ends the command
// with an error that wraps wire.ErrProtocol.
//
// # The owner of a sandbox
//
// One process on the host owns a sandbox, and serves the streams that its
// init opens. It reads the hello of each stream, and closes a stream whose
// hello fails:
//
//	kind, err := wire.ReadHello(conn)
//	switch kind {
//	case wire.KindNetwork:
//		go server.Serve(ctx, conn) // one egress.Server for each sandbox
//	case wire.KindService:
//		// the port of a running command, on the loopback of the host
//	case wire.KindSession:
//		idle <- conn // init keeps one session stream open for the next command
//	}
//
// The owner relays the session of a command between init and the client,
// and adds wire.Limit when the sandbox reaches a limit. A command takes an
// idle session stream, and ends with it:
//
//	cmd := guest.Command(ctx, <-idle, "/bin/sh", "-c", script)
//	cmd.Env, cmd.Dir = env, dir
//	cmd.Stdout, cmd.Stderr = stdout, stderr
//	cmd.Shares = []guest.Share{{Name: "1", Path: dir}}
//	err := cmd.Run()
//
// Before Start, the owner makes each share appear in wire.ShareRoot under
// its name, and keeps it there until the command ended. Cmd.Shares must not
// list a share whose folder or file the host removed after the owner made
// it appear. Where the gofer of gVisor serves wire.ShareRoot, init cannot
// see that removal, and mounts the removed one at its path, so that what a
// command writes there never reaches the host.
package guest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// killWait is how long a command whose context is done waits for init to
// report that it ended, before the command lets go of the stream.
const killWait = 10 * time.Second

// ErrEnded is the error of a command whose stream ended before the command
// did, because the sandbox ended.
var ErrEnded = errors.New("the sandbox ended while the command ran")

// ErrSetupDone is the error of Start of a setup that the sandbox ran before,
// which does not run again.
var ErrSetupDone = errors.New("the sandbox ran the setup before")

// Share is a folder or a file that the host shares with the sandbox, for the
// command to see at its host path.
type Share = wire.Share

// Link is a symbolic link that the files of the sandbox have while a command
// runs.
type Link = wire.Link

// TerminalSize is the size of a terminal in characters.
type TerminalSize = wire.TerminalSize

// Refusal is a connection of a program in the sandbox that the host refused.
type Refusal struct {
	// Host is the host name or address that the program dialed.
	Host string
	Port int
	// Reason is one of the errors of package sandbox that name a reason for
	// a refusal.
	Reason error
}

// Limit is a limit that the sandbox reached while a command ran.
type Limit struct {
	Kind wire.LimitKind
	// Text says which limit, and what Dagu did.
	Text string
}

// ExitError is the error of a command that exited with a code other than
// zero, or that a signal killed. Its message has the form of the message of
// exec.ExitError, followed by Limit.
type ExitError struct {
	// Code is the exit code, or -1 when a signal killed the command.
	Code int
	// Signal is the name of the signal that killed the command, such as
	// SIGKILL, or empty, and SignalNumber its number in Linux.
	Signal       string
	SignalNumber int
	// Limit says at which limit of the sandbox Dagu killed a process of the
	// command, or is empty.
	Limit string
}

func (e *ExitError) Error() string {
	text := fmt.Sprintf("exit status %d", e.Code)
	if e.Signal != "" {
		text = "signal: " + e.Signal
	}
	if e.Limit != "" {
		text += ": " + e.Limit
	}
	return text
}

// Cmd is a command in a sandbox. Set its fields before Start.
type Cmd struct {
	// Args are the command and its arguments. The sandbox looks the command
	// up in the PATH of Env when it has no slash.
	Args []string
	// Env is the whole environment of the command. Of several entries for
	// one name, only the last applies, as for exec.Cmd.
	Env []string
	// Dir is the absolute path of the working directory in the sandbox.
	Dir string
	// Shares are the folders and files that the command needs at their host
	// paths. The command and its processes alone see them, until it ends.
	Shares []Share
	// Exclude are folders of Dir, as relative paths, at which the command
	// sees the folder that the sandbox keeps for that path, instead of the
	// shared one (Spec 117, "Excluded Folders"). Each must lie in a share.
	// Start fails at one that is a file or a symbolic link, and leaves out
	// one that is gone.
	Exclude []string
	// Hidden are absolute paths at which the command sees an empty folder
	// that no program can write to, instead of what the sandbox or a share
	// has there. Start fails where the sandbox has a file or a symbolic
	// link at one.
	Hidden []string
	// Links are symbolic links that the files of the sandbox have while the
	// command runs, where nothing else is: the programs of the sandbox see
	// them too, but not where a link to a share leads. Start fails at one
	// in a share or a hidden folder.
	Links []Link
	// Services are the ports of 127.0.0.1 of the host at which Dagu serves
	// the command. The programs of the sandbox reach each at the same port of
	// their own 127.0.0.1 while the command runs. A port that is taken in the
	// sandbox fails Start.
	Services []int
	// Terminal, if set, gives the command a terminal of this size, which is
	// its standard input, output, and error. Stdout then gets all output.
	Terminal *TerminalSize
	// GitConfig, if not empty, is a configuration of git that ranks below
	// every other one in the sandbox, for the command and those that start
	// after it (Spec 117, "Git").
	GitConfig string
	// GitConfigFailed, if set, is called before Start returns when the
	// sandbox did not keep GitConfig, with the reason. Git in the sandbox
	// can then lack it.
	GitConfigFailed func(reason string)
	// Stdin is the input of the command. When it is nil, the command reads
	// /dev/null, as in os/exec, and a terminal gets the end of the input. A
	// read that fails ends the input, and Wait reports the failure. Wait does
	// not wait for a read of Stdin that blocks.
	Stdin io.Reader
	// Stdout and Stderr get the output and the error output of the command.
	// Nil discards it.
	Stdout io.Writer
	Stderr io.Writer
	// Refused, if set, is called once for each destination that the host
	// refused to a program in the sandbox while the command ran, for up to
	// 100 destinations. Its calls come in order with the output.
	Refused func(Refusal)
	// Limited, if set, is called each time the sandbox reached a limit
	// while the command ran. Its calls come in order with the output.
	Limited func(Limit)
	// Setup, if not empty, makes the command a setup of the sandbox, named
	// as wire.Start names it. It waits while another setup runs, and does
	// not run when the sandbox recorded the name: Start then returns
	// ErrSetupDone. The sandbox records the name once the command exits
	// with 0.
	Setup string
	// Waiting, if set, is called when the command, a setup, waits until
	// another setup ended, and Started once the command runs. Both are
	// called before Start returns, and thus before any output.
	Waiting, Started func()
	// NotRecorded, if set, is called with the reason when the sandbox could
	// not record the command, a setup that exited with 0, which then runs
	// again. It is called after the output, before Wait returns.
	NotRecorded func(reason string)

	ctx      context.Context
	conn     io.ReadWriteCloser
	messages *wire.Writer
	started  bool
	// done closes when the command ended or its stream broke. It is nil
	// until the command runs.
	done chan struct{}
	// limit is why Dagu killed a process of the command, or ended the
	// sandbox, or empty.
	limit string
	// result is the outcome of the command, set before done closes.
	result    error
	outputErr error
	stdinErr  atomic.Pointer[error]
	// credit is how many more bytes of Stdin init takes now.
	credit      atomic.Int64
	creditAdded chan struct{}
	stopKilling func() bool
	waited      sync.Once
}

// Command returns a command that runs name with arg over conn, a session
// stream whose hello was read. If ctx is done before the command ends, the
// command and the processes of its group are killed, and Wait returns at
// most ten seconds later, with context.Cause(ctx) if init did not report
// the end, unless a write to Stdout or Stderr or a call of Refused blocks.
// Wait closes conn.
func Command(ctx context.Context, conn io.ReadWriteCloser, name string, arg ...string) *Cmd {
	return &Cmd{
		Args:     append([]string{name}, arg...),
		ctx:      ctx,
		conn:     conn,
		messages: wire.NewWriter(conn),
	}
}

// lastEntries returns the entries of env without those that a later entry for
// the same name replaces. Programs disagree about which of two entries they
// read.
func lastEntries(env []string) []string {
	entries := make([]string, 0, len(env))
	seen := make(map[string]bool, len(env))
	for _, entry := range slices.Backward(env) {
		name, _, _ := strings.Cut(entry, "=")
		if !seen[name] {
			seen[name] = true
			entries = append(entries, entry)
		}
	}
	slices.Reverse(entries)
	return entries
}

// Start starts the command and returns once it runs in the sandbox. A
// command that does not start leaves nothing in the sandbox, and closes the
// stream.
func (c *Cmd) Start() error {
	return c.StartContext(context.Background())
}

// StartContext is Start, but ctx too ends the start, as the context of the
// command does, while the command does not run yet; StartContext then
// returns context.Cause(ctx). Once the command runs, ctx does not affect it.
func (c *Cmd) StartContext(ctx context.Context) error {
	if c.started {
		return errors.New("the command was started already")
	}
	c.started = true
	if err := c.start(ctx); err != nil {
		_ = c.conn.Close()
		return err
	}
	c.done = make(chan struct{})
	c.creditAdded = make(chan struct{}, 1)
	c.credit.Store(wire.StdinWindow)
	go c.receive()
	if !c.noStdin() {
		go c.sendStdin()
	}
	c.stopKilling = context.AfterFunc(c.ctx, func() {
		// The close comes first, since an init that reads nothing holds the
		// kill.
		time.AfterFunc(killWait, func() { _ = c.conn.Close() })
		_ = c.messages.Write(wire.Signal{Number: linuxSIGKILL})
	})
	return nil
}

// start sends the command and reads whether it started. A context of the
// command or of the start that is done already starts nothing, as in
// os/exec. One that ends later closes the stream, after which init ends
// what it started.
func (c *Cmd) start(ctx context.Context) error {
	if len(c.Args) == 0 || !path.IsAbs(c.Dir) {
		return errors.New("a command in a sandbox needs arguments and an absolute working directory")
	}
	if c.ctx.Err() != nil {
		return context.Cause(c.ctx)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	end := func() { _ = c.conn.Close() }
	stopCommand, stopStart := context.AfterFunc(c.ctx, end), context.AfterFunc(ctx, end)
	err := c.messages.Write(wire.Start{
		Args: c.Args, Env: lastEntries(c.Env), Dir: c.Dir, Shares: c.Shares, Exclude: c.Exclude, Hidden: c.Hidden, Links: c.Links,
		Services: c.Services, Terminal: c.Terminal, NoStdin: c.noStdin(), Setup: c.Setup, GitConfig: c.GitConfig,
	})
	var m wire.Message
	if err == nil {
		m, err = c.answer()
	}
	commandEnded, startEnded := !stopCommand(), !stopStart()
	switch {
	case commandEnded:
		return context.Cause(c.ctx)
	case startEnded:
		return context.Cause(ctx)
	}
	switch m := m.(type) {
	case wire.Started:
		if m.GitConfigErr != "" && c.GitConfigFailed != nil {
			c.GitConfigFailed(m.GitConfigErr)
		}
		if c.Started != nil {
			c.Started()
		}
		return nil
	case wire.StartFailed:
		return fmt.Errorf("the sandbox did not start the command: %s", m.Reason)
	case wire.SetupDone:
		if c.Setup == "" {
			return fmt.Errorf("%w: SetupDone for a command that is no setup", wire.ErrProtocol)
		}
		return ErrSetupDone
	case nil:
		return c.streamError(err)
	default:
		return fmt.Errorf("%w: %T before the command started", wire.ErrProtocol, m)
	}
}

// answer reads the answer of init to Start, and calls Waiting for a setup
// that waits first.
func (c *Cmd) answer() (wire.Message, error) {
	r := wire.NewClientReader(c.conn)
	m, err := r.Read()
	if _, waits := m.(wire.SetupWaits); !waits {
		return m, err
	}
	if c.Setup == "" {
		return nil, fmt.Errorf("%w: SetupWaits for a command that is no setup", wire.ErrProtocol)
	}
	if c.Waiting != nil {
		c.Waiting()
	}
	m, err = r.Read()
	if _, again := m.(wire.SetupWaits); again {
		return nil, fmt.Errorf("%w: SetupWaits twice", wire.ErrProtocol)
	}
	return m, err
}

// LookUp returns, instead of starting the command, where it would find each
// program of names: by the PATH of Env for a name without a slash, as for
// Args[0], and at its path otherwise, relative to Dir, with the shares and
// the excluded folders of the command. It returns the absolute path of
// each, in order, or "" for a program that the sandbox lacks. The command
// does not start, and the stream closes.
func (c *Cmd) LookUp(names ...string) ([]string, error) {
	if c.started {
		return nil, errors.New("the command was started already")
	}
	c.started = true
	defer func() { _ = c.conn.Close() }()
	if len(names) == 0 || !path.IsAbs(c.Dir) {
		return nil, errors.New("a look-up in a sandbox needs names and an absolute working directory")
	}
	if c.ctx.Err() != nil {
		return nil, context.Cause(c.ctx)
	}
	stop := context.AfterFunc(c.ctx, func() { _ = c.conn.Close() })
	err := c.messages.Write(wire.LookUp{Names: names, Env: lastEntries(c.Env), Dir: c.Dir, Shares: c.Shares, Exclude: c.Exclude})
	var m wire.Message
	if err == nil {
		m, err = wire.NewClientReader(c.conn).Read()
	}
	if !stop() {
		return nil, context.Cause(c.ctx)
	}
	switch m := m.(type) {
	case wire.Found:
		if len(m.Paths) != len(names) {
			return nil, fmt.Errorf("%w: %d paths for %d names", wire.ErrProtocol, len(m.Paths), len(names))
		}
		return m.Paths, nil
	case wire.StartFailed:
		return nil, fmt.Errorf("the sandbox did not look up the programs: %s", m.Reason)
	case nil:
		return nil, c.streamError(err)
	default:
		return nil, fmt.Errorf("%w: %T instead of Found", wire.ErrProtocol, m)
	}
}

// Wait waits for the command to end, and returns nil, an *ExitError, or why
// the outcome of the command is unknown. It closes the stream.
func (c *Cmd) Wait() error {
	if c.done == nil {
		return errors.New("the command did not start")
	}
	err := errors.New("the command was waited for already")
	c.waited.Do(func() {
		<-c.done
		c.stopKilling()
		_ = c.conn.Close()
		var stdinErr error
		if p := c.stdinErr.Load(); p != nil {
			stdinErr = *p
		}
		err = cmp.Or(c.result, c.outputErr, stdinErr)
	})
	return err
}

// Run starts the command and waits for it.
func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Signal sends sig to the process group of the command in the sandbox. It
// returns os.ErrProcessDone after the command ended or its stream closed;
// Wait tells how the command ended. If init does not read, Signal blocks
// until ten seconds after ctx is done.
func (c *Cmd) Signal(sig os.Signal) error {
	number, err := linuxSignal(sig)
	if err != nil {
		return err
	}
	return c.send(wire.Signal{Number: number})
}

// Resize changes the size of the terminal of the command.
func (c *Cmd) Resize(size TerminalSize) error {
	if c.Terminal == nil {
		return errors.New("the command has no terminal")
	}
	return c.send(wire.Resize(size))
}

func (c *Cmd) send(m wire.Message) error {
	if c.done == nil {
		return errors.New("the command did not start")
	}
	select {
	case <-c.done:
		return os.ErrProcessDone
	default:
	}
	err := c.messages.Write(m)
	if err == nil || errors.Is(err, wire.ErrInvalid) {
		return err
	}
	// The stream closed, and init ends what the command started when it
	// loses the stream. Wait tells how the command ended.
	return os.ErrProcessDone
}

// receive reads what init sends until the command exits or the stream
// breaks, and sets the result.
func (c *Cmd) receive() {
	defer close(c.done)
	r := wire.NewClientReader(c.conn)
	for {
		m, err := r.Read()
		if err != nil {
			c.result = c.streamError(err)
			return
		}
		switch m := m.(type) {
		case wire.Stdout:
			c.output(c.Stdout, m)
		case wire.Stderr:
			if c.Terminal != nil {
				c.result = fmt.Errorf("%w: error output from a terminal", wire.ErrProtocol)
				return
			}
			c.output(c.Stderr, m)
		case wire.StdinCredit:
			if c.credit.Add(int64(m.Bytes)) > wire.StdinWindow {
				c.result = fmt.Errorf("%w: a credit over the window of input", wire.ErrProtocol)
				return
			}
			select {
			case c.creditAdded <- struct{}{}:
			default:
			}
		case wire.Refused:
			if c.Refused != nil {
				c.Refused(Refusal{Host: m.Host, Port: m.Port, Reason: m.Reason})
			}
		case wire.Limit:
			if m.Killed {
				c.limit = m.Text
			}
			if c.Limited != nil {
				c.Limited(Limit{Kind: m.Kind, Text: m.Text})
			}
		case wire.SetupNotRecorded:
			if c.Setup == "" {
				c.result = fmt.Errorf("%w: SetupNotRecorded for a command that is no setup", wire.ErrProtocol)
				return
			}
			if c.NotRecorded != nil {
				c.NotRecorded(m.Reason)
			}
		case wire.Exit:
			c.result = exitError(m, c.limit)
			return
		default:
			c.result = fmt.Errorf("%w: %T while the command runs", wire.ErrProtocol, m)
			return
		}
	}
}

// output writes p to w. After w fails, the output goes nowhere, and Wait
// reports the failure.
func (c *Cmd) output(w io.Writer, p []byte) {
	if w == nil || c.outputErr != nil {
		return
	}
	if _, err := w.Write(p); err != nil {
		c.outputErr = fmt.Errorf("write the output of the command: %w", err)
	}
}

// noStdin reports whether the command reads /dev/null: it has no terminal,
// whose input the host ends, and no Stdin.
func (c *Cmd) noStdin() bool {
	return c.Stdin == nil && c.Terminal == nil
}

// sendStdin sends Stdin as init grants credit, and then CloseStdin. A write
// that fails means that the stream broke, which receive reports.
func (c *Cmd) sendStdin() {
	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	buf := make([]byte, wire.MaxData)
	for {
		credit := c.credit.Load()
		if credit == 0 {
			select {
			case <-c.creditAdded:
				continue
			case <-c.done:
				return
			}
		}
		n, err := stdin.Read(buf[:min(int64(len(buf)), credit)])
		if n > 0 {
			// The credit shrinks before init can grant the bytes back.
			c.credit.Add(int64(-n))
			if c.messages.Write(wire.Stdin(buf[:n])) != nil {
				return
			}
		}
		if err != nil {
			// The failure is stored before the input ends, so that it is
			// there when the command ends for the lack of input.
			if err != io.EOF {
				err = fmt.Errorf("read the input of the command: %w", err)
				c.stdinErr.Store(&err)
			}
			_ = c.messages.Write(wire.CloseStdin{})
			return
		}
	}
}

// streamError explains an error of sending or receiving: a message that
// breaks the protocol, a done context, or the end of the sandbox.
func (c *Cmd) streamError(err error) error {
	switch {
	case errors.Is(err, wire.ErrProtocol), errors.Is(err, wire.ErrInvalid):
		return err
	case c.ctx.Err() != nil:
		return context.Cause(c.ctx)
	case c.limit != "":
		return fmt.Errorf("%w: %s", ErrEnded, c.limit)
	default:
		return fmt.Errorf("%w: %w", ErrEnded, err)
	}
}

// exitError returns the error of a command that ended as m tells, after
// Dagu killed a process of it at limit, if that is not empty.
func exitError(m wire.Exit, limit string) error {
	switch {
	case m.Signal != 0:
		return &ExitError{Code: -1, Signal: linuxSignalName(m.Signal), SignalNumber: m.Signal, Limit: limit}
	case m.Code != 0:
		return &ExitError{Code: m.Code, Limit: limit}
	}
	return nil
}
