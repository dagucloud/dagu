// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// SandboxHost is the folder of the named sandboxes of the host of the
// worker, which the worker manages when the server asks (Spec 117,
// "Workers").
type SandboxHost interface {
	// List returns the sandboxes of every namespace.
	List(ctx context.Context) ([]storage.Info, error)
	// Stop stops a sandbox and keeps its files. It returns once the
	// sandbox agreed, with the Ending of the stop, which goes on whatever
	// ctx does, or an error that wraps client.ErrInUse or storage.ErrNotFound
	// when it cannot.
	Stop(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error)
	// Delete deletes a sandbox and its files, as Stop stops it.
	Delete(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error)
	// Check returns nil when the host can run a sandbox, a
	// *sandbox.HostError that says what it lacks, or another error when
	// the check failed.
	Check(ctx context.Context) error
	// OpenShell opens the sandbox called name of ns, the namespace with the
	// ID and the name that the server gives it, for a shell. If there is
	// none, it makes one from image, or from the default image when image
	// is empty. It writes what it does meanwhile to log.
	OpenShell(ctx context.Context, ns storage.Namespace, name, image string, log io.Writer) (TerminalSandbox, error)
	// SignIns returns, for each agent CLI that a person can sign in,
	// whether it has a sign-in for ns.
	SignIns(ctx context.Context, ns storage.Namespace) ([]storage.SignIn, error)
	// SignOut deletes the sign-in of the agent CLI cli for ns. It returns
	// an error that wraps storage.ErrNotFound when there is none.
	SignOut(ctx context.Context, ns storage.Namespace, cli string) error
	// OpenSignIn opens a sandbox of its own, from the default image, for
	// the sign-in of the agent CLI cli for ns, which Close deletes. It
	// writes what it does meanwhile to log.
	OpenSignIn(ctx context.Context, ns storage.Namespace, cli string, log io.Writer) (TerminalSandbox, error)
	// Settings returns the settings of the host.
	Settings(ctx context.Context) (storage.SettingsReport, error)
	// SetSettings makes set what a person set on the host, in place of all
	// set before, and returns the settings then. It returns an error that
	// wraps storage.ErrSetByConfiguration or storage.ErrInvalidSetting when it
	// cannot.
	SetSettings(ctx context.Context, set storage.HostSettings) (storage.SettingsReport, error)
	// ListCache returns the images and the agent CLIs that the host keeps
	// for its sandboxes.
	ListCache(ctx context.Context) ([]storage.CacheItem, error)
	// DeleteCache deletes the image or the agent CLI with the ID id, and
	// returns it. It returns an error that wraps storage.ErrNotFound or
	// storage.ErrCacheInUse when it cannot.
	DeleteCache(ctx context.Context, id string) (storage.CacheItem, error)
	// DeleteUnusedCache deletes each image and agent CLI that nothing needs,
	// and returns them, also with an error when others failed to go.
	DeleteUnusedCache(ctx context.Context) ([]storage.CacheItem, error)
}

// TerminalSandbox is a sandbox in which a person runs a command on a
// terminal until Close: a shell, or the sign-in of an agent CLI.
type TerminalSandbox interface {
	// Command returns the command of the person, such as the shell as "dagu
	// sandbox shell" runs it. vars, such as TERM, add to its variables. The
	// caller sets the terminal, the input, and the output.
	Command(ctx context.Context, vars []string) (*guest.Cmd, error)
	Close() error
}

const (
	// sandboxInputWindow is how many bytes of the input of a shell the
	// server may send before the shell reads them.
	sandboxInputWindow = 64 << 10
	// sandboxCallMemory is how long the worker remembers a call that it
	// took, so that a ticket of another coordinator for it, which a
	// heartbeat can carry until the server withdraws the call there, is not
	// answered again.
	sandboxCallMemory = time.Minute
	// sandboxStopGrace is how long the stream of a call stays once the
	// worker stops, to tell the server why the call ended.
	sandboxStopGrace = 2 * time.Second
)

// SetSandboxHost makes the worker manage the named sandboxes of host, whose
// folder has the ID id, when the server asks, and report the host by name.
// Call it before Start.
func (w *Worker) SetSandboxHost(id, name string, host SandboxHost) {
	w.sandboxCalls = &sandboxAnswerer{
		workerID: w.id,
		report:   &coordinatorv1.SandboxHost{Id: id, Name: name},
		host:     host,
		open:     w.coordinatorCli.AnswerSandboxTo,
		taken:    map[string]time.Time{},
	}
}

// sandboxAnswerer answers the calls of the server to the named sandboxes of
// the host of the worker, which heartbeats hand it. Each call runs in a
// goroutine of its own, from its ticket to its end, which comes at the end
// of either side or once the worker stops:
//
//	heartbeat ── ticket ──▶ take ──▶ AnswerSandbox to the coordinator of the call
//	                                     join ▶, ◀ action, replies ▶ ... close
type sandboxAnswerer struct {
	workerID string
	report   *coordinatorv1.SandboxHost
	host     SandboxHost
	open     func(context.Context, *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error)

	// mu guards the fields below. ctx ends the calls; it is nil before
	// start, and ended once stop began, after which no call starts.
	mu    sync.Mutex
	ctx   context.Context
	ended bool
	// taken has, by ID, when each call of the last sandboxCallMemory was
	// taken.
	taken map[string]time.Time
	calls sync.WaitGroup
}

// start lets the answerer take calls until ctx ends.
func (a *sandboxAnswerer) start(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ctx = ctx
}

// stop waits for the calls to end once ctx of start ended.
func (a *sandboxAnswerer) stop() {
	a.mu.Lock()
	a.ended = true
	a.mu.Unlock()
	a.calls.Wait()
}

// hostReport is what a heartbeat says of the host: whether it can run
// sandboxes, as ready tells.
func (a *sandboxAnswerer) hostReport(ready bool) *coordinatorv1.SandboxHost {
	return &coordinatorv1.SandboxHost{Id: a.report.Id, Name: a.report.Name, Ready: ready}
}

// answer takes each call of tickets that it did not take yet.
func (a *sandboxAnswerer) answer(tickets []*coordinatorv1.SandboxTicket) {
	if len(tickets) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx == nil || a.ended || a.ctx.Err() != nil {
		return
	}
	ctx, now := a.ctx, time.Now()
	for id, at := range a.taken {
		if now.Sub(at) > sandboxCallMemory {
			delete(a.taken, id)
		}
	}
	for _, ticket := range tickets {
		if _, ok := a.taken[ticket.CallId]; ok {
			continue
		}
		a.taken[ticket.CallId] = now
		a.calls.Go(func() {
			if err := a.take(ctx, ticket); err != nil && ctx.Err() == nil {
				logger.Warn(ctx, "Failed to answer a call of the server to the sandboxes of this host",
					tag.WorkerID(a.workerID), tag.Error(err))
			}
		})
	}
}

// take answers the call of ticket.
func (a *sandboxAnswerer) take(ctx context.Context, ticket *coordinatorv1.SandboxTicket) error {
	// The stream outlives ctx by sandboxStopGrace, so that the server learns
	// that the worker stops.
	streamCtx, endStream := context.WithCancel(context.WithoutCancel(ctx))
	defer endStream()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(sandboxStopGrace, endStream) })()
	stream, err := a.open(streamCtx, ticket)
	if err != nil {
		return err
	}
	callCtx, endCall := context.WithCancel(ctx)
	defer endCall()
	call := &sandboxCall{stream: stream, requests: make(chan *coordinatorv1.SandboxRequest), received: make(chan struct{})}
	if err := call.send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Join{
		Join: &coordinatorv1.SandboxJoin{WorkerId: a.workerID, CallId: ticket.CallId},
	}}); err != nil {
		return err
	}
	// The receiver ends the call once the stream ends, as when the server
	// leaves, also while an action runs.
	go call.receive(callCtx, endCall)
	var action *coordinatorv1.SandboxAction
	select {
	case request := <-call.requests:
		if action = request.GetAction(); action == nil {
			return errors.New("the server sent no action first")
		}
	case <-callCtx.Done():
		return call.ended()
	}
	reply, err := a.act(callCtx, call, action)
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("the worker %s is stopping", a.workerID)
	}
	if err != nil {
		reply = &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Error{Error: convert.SandboxErrorToProto(err)}}
	}
	if err := call.send(reply); err != nil {
		// A send fails once the stream ended, whose end the receiver tells.
		return errors.Join(call.ended(), callEnd(err))
	}
	if err := call.closeSend(); err != nil {
		return err
	}
	// The coordinator ends the stream once it has passed on the last
	// reply.
	return call.ended()
}

// callEnd returns err, the error with which the stream of a call ended, or
// nil for an end of the server, as when a person closed the terminal.
func callEnd(err error) error {
	if errors.Is(err, io.EOF) || status.Code(err) == codes.Canceled {
		return nil
	}
	return err
}

// act runs action, and returns the reply that ends the call, or the error
// that the server gets instead.
func (a *sandboxAnswerer) act(ctx context.Context, call *sandboxCall, action *coordinatorv1.SandboxAction) (*coordinatorv1.SandboxReply, error) {
	ns := convert.ProtoToSandboxNamespace(action.GetNamespace())
	switch action.GetOperation() {
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_LIST:
		infos, err := a.host.List(ctx)
		if err != nil {
			return nil, err
		}
		list := &coordinatorv1.SandboxList{}
		for _, info := range infos {
			list.Sandboxes = append(list.Sandboxes, convert.SandboxInfoToProto(info))
		}
		return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_List{List: list}}, nil
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_CHECK:
		err := a.host.Check(ctx)
		lacks, ok := errors.AsType[*sandbox.HostError](err)
		if err != nil && !ok {
			return nil, err
		}
		return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Check{Check: convert.SandboxCheckToProto(lacks)}}, nil
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_STOP:
		return a.endSandbox(ctx, call, "stop", a.host.Stop, ns, action.GetName())
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_DELETE:
		return a.endSandbox(ctx, call, "delete", a.host.Delete, ns, action.GetName())
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SHELL:
		return terminal(ctx, call, func(log io.Writer) (TerminalSandbox, error) {
			return a.host.OpenShell(ctx, ns, action.GetName(), action.GetImage(), log)
		})
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_INS:
		list, err := a.host.SignIns(ctx, ns)
		if err != nil {
			return nil, err
		}
		return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_SignIns{SignIns: convert.SandboxSignInsToProto(list)}}, nil
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_IN:
		return terminal(ctx, call, func(log io.Writer) (TerminalSandbox, error) {
			return a.host.OpenSignIn(ctx, ns, action.GetCli(), log)
		})
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_OUT:
		if err := a.host.SignOut(ctx, ns, action.GetCli()); err != nil {
			return nil, err
		}
		return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Done{Done: &coordinatorv1.SandboxDone{}}}, nil
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SETTINGS:
		return settingsReply(a.host.Settings(ctx))
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SET_SETTINGS:
		if action.GetSettings() == nil {
			return nil, errors.New("the server sent no settings to set")
		}
		return settingsReply(a.host.SetSettings(ctx, convert.ProtoToSandboxHostSettings(action.GetSettings())))
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_CACHE:
		return cacheReply(a.host.ListCache(ctx))
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_DELETE_CACHE:
		if action.GetUnused() {
			return cacheReply(a.host.DeleteUnusedCache(ctx))
		}
		item, err := a.host.DeleteCache(ctx, action.GetCacheId())
		if err != nil {
			return nil, err
		}
		return cacheReply([]storage.CacheItem{item}, nil)
	case coordinatorv1.SandboxOperation_SANDBOX_OPERATION_UNSPECIFIED:
		return nil, errors.New("the server named no sandbox operation")
	}
	return nil, fmt.Errorf("%s %v", convert.UnknownSandboxOperation, action.GetOperation())
}

// settingsReply returns the reply of the settings of the host, or err.
func settingsReply(report storage.SettingsReport, err error) (*coordinatorv1.SandboxReply, error) {
	if err != nil {
		return nil, err
	}
	return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Settings{Settings: convert.SandboxSettingsToProto(report)}}, nil
}

// cacheReply returns the reply of items, images and agent CLIs of the
// host, with err, the error of a deletion that deleted them and then
// failed, or err alone when there are none.
func cacheReply(items []storage.CacheItem, err error) (*coordinatorv1.SandboxReply, error) {
	if err != nil && len(items) == 0 {
		return nil, err
	}
	cache := convert.SandboxCacheToProto(items)
	if err != nil {
		cache.Error = convert.SandboxErrorToProto(err)
	}
	return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Cache{Cache: cache}}, nil
}

// endSandbox runs end, the operation op on the sandbox name of ns, a stop
// or a deletion. The server hears once the sandbox agreed, and then how
// the end went, unless it left meanwhile: the end goes on. The log of the
// worker gets the error of each end that fails, since the worker cannot
// tell whether the server got it.
func (a *sandboxAnswerer) endSandbox(ctx context.Context, call *sandboxCall, op string, end func(context.Context, storage.Namespace, string) (client.Ending, error), ns storage.Namespace, name string) (*coordinatorv1.SandboxReply, error) {
	ending, err := end(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	// This wait ends once the sandbox ended, whatever the server does.
	go func(ctx context.Context) {
		if err := ending.Wait(ctx); err != nil {
			logger.Error(ctx, "A stop or a deletion of a sandbox failed", tag.WorkerID(a.workerID),
				tag.Operation(op), slog.String("namespace", ns.Name), tag.Name(name), tag.Error(err))
		}
	}(context.WithoutCancel(ctx))
	if err := call.send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Stopping{Stopping: &coordinatorv1.SandboxDone{}}}); err != nil {
		return nil, err
	}
	if err := ending.Wait(ctx); err != nil {
		return nil, err
	}
	return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Done{Done: &coordinatorv1.SandboxDone{}}}, nil
}

// terminal opens a sandbox with open, which writes what it does meanwhile to
// its log, and runs the command of a person in it, the shell, until the
// command ends or ctx does, which kills it. It returns the reply of the end
// of the shell.
func terminal(ctx context.Context, call *sandboxCall, open func(log io.Writer) (TerminalSandbox, error)) (*coordinatorv1.SandboxReply, error) {
	box, err := open(replyWriter{call: call, note: true})
	if err != nil {
		return nil, err
	}
	exit, err := runShell(ctx, call, box)
	// The sandbox is closed before the end of the call, so that a shell
	// that a person opens again finds it free.
	return exit, errors.Join(err, box.Close())
}

// runShell starts the shell in box once the server asks, and passes its
// input, its size, and its signals until it ends. It returns the reply of
// its end, or an error for a shell that did not start, broke, or that the
// end of ctx killed.
func runShell(ctx context.Context, call *sandboxCall, box TerminalSandbox) (*coordinatorv1.SandboxReply, error) {
	if err := call.send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Opened{Opened: &coordinatorv1.SandboxDone{}}}); err != nil {
		return nil, err
	}
	var start *coordinatorv1.SandboxShellStart
	select {
	case request := <-call.requests:
		if start = request.GetStart(); start == nil {
			return nil, errors.New("the server sent no start of the shell after the open")
		}
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	cmd, err := box.Command(ctx, start.GetVariables())
	if err != nil {
		return nil, err
	}
	input := newShellInput(call)
	defer input.end(io.EOF)
	cmd.Terminal = &guest.TerminalSize{Rows: uint16(start.GetSize().GetRows()), Cols: uint16(start.GetSize().GetCols())} //nolint:gosec // A terminal size fits.
	cmd.Stdin = input
	cmd.Stdout = replyWriter{call: call}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	for _, reply := range []*coordinatorv1.SandboxReply{
		{Kind: &coordinatorv1.SandboxReply_Started{Started: &coordinatorv1.SandboxDone{}}},
		{Kind: &coordinatorv1.SandboxReply_Credit{Credit: sandboxInputWindow}},
	} {
		if err := call.send(reply); err != nil {
			return nil, errors.Join(err, killShell(cmd), <-waited)
		}
	}
	for {
		select {
		case err := <-waited:
			if ctx.Err() != nil {
				// The end of ctx killed the shell.
				return nil, context.Cause(ctx)
			}
			if exit, ok := errors.AsType[*guest.ExitError](err); err == nil || ok {
				return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Exit{Exit: convert.SandboxExitToProto(exit)}}, nil
			}
			return nil, err
		case request := <-call.requests:
			if err := passToShell(cmd, input, request); err != nil {
				return nil, errors.Join(err, killShell(cmd), <-waited)
			}
		case <-ctx.Done():
			// The context of the command kills it.
			<-waited
			return nil, context.Cause(ctx)
		}
	}
}

// passToShell passes a request of the server to the shell that runs.
func passToShell(cmd *guest.Cmd, input *shellInput, request *coordinatorv1.SandboxRequest) error {
	switch kind := request.GetKind().(type) {
	case *coordinatorv1.SandboxRequest_Input:
		return input.put(kind.Input)
	case *coordinatorv1.SandboxRequest_Resize:
		return shellEnded(cmd.Resize(guest.TerminalSize{Rows: uint16(kind.Resize.GetRows()), Cols: uint16(kind.Resize.GetCols())})) //nolint:gosec // A terminal size fits.
	case *coordinatorv1.SandboxRequest_Signal:
		sig, ok := shellSignals[kind.Signal]
		if !ok {
			return fmt.Errorf("this worker sends no signal %v to a shell", kind.Signal)
		}
		return shellEnded(cmd.Signal(sig))
	}
	return fmt.Errorf("the server sent %T to a shell that runs", request.GetKind())
}

// shellSignals are the signals that the server sends a shell.
var shellSignals = map[coordinatorv1.SandboxSignal]os.Signal{
	coordinatorv1.SandboxSignal_SANDBOX_SIGNAL_HANGUP: syscall.SIGHUP,
	coordinatorv1.SandboxSignal_SANDBOX_SIGNAL_KILL:   os.Kill,
}

// killShell kills a shell that the call can no longer serve.
func killShell(cmd *guest.Cmd) error {
	return shellEnded(cmd.Signal(os.Kill))
}

// shellEnded returns err, or nil for the error of a shell that ended, which
// Wait reports.
func shellEnded(err error) error {
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// sandboxCall is the stream of a call that the worker took. Its sends are
// serialized, since the output and the input of a shell send from their own
// goroutines.
type sandboxCall struct {
	stream coordinatorv1.CoordinatorService_AnswerSandboxClient
	sendMu sync.Mutex
	// requests gets what the server sends, one at a time. received closes
	// once the stream ended, with recvErr.
	requests chan *coordinatorv1.SandboxRequest
	received chan struct{}
	recvErr  error
}

// receive passes what the server sends to requests until the stream ends,
// which ends the call with cancel.
func (c *sandboxCall) receive(ctx context.Context, cancel context.CancelFunc) {
	defer close(c.received)
	defer cancel()
	for {
		request, err := c.stream.Recv()
		if err != nil {
			c.recvErr = err
			return
		}
		select {
		case c.requests <- request:
		case <-ctx.Done():
			c.recvErr = context.Cause(ctx)
			return
		}
	}
}

// ended waits for the end of the stream, and drops what the server sends
// meanwhile, which the call no longer serves, such as input typed while the
// shell ended. It returns the error of the end, as callEnd tells it.
func (c *sandboxCall) ended() error {
	for {
		select {
		case <-c.requests:
		case <-c.received:
			return callEnd(c.recvErr)
		}
	}
}

func (c *sandboxCall) send(reply *coordinatorv1.SandboxReply) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.stream.Send(reply)
}

// closeSend tells the coordinator that the worker sent its last reply.
func (c *sandboxCall) closeSend() error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.stream.CloseSend()
}

// replyWriter sends what it gets as the output of a shell, or as notes of
// the open of its sandbox.
type replyWriter struct {
	call *sandboxCall
	note bool
}

func (w replyWriter) Write(p []byte) (int, error) {
	// The message is sent after Write returns, so it keeps no part of p.
	data := bytes.Clone(p)
	reply := &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Output{Output: data}}
	if w.note {
		reply = &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Note{Note: data}}
	}
	if err := w.call.send(reply); err != nil {
		return 0, err
	}
	return len(p), nil
}

// shellInput is the input of a shell that the server sent and the shell
// did not read yet. The server sends at most the credit that the worker
// gave it, which the worker gives back as the shell reads, so that it holds
// at most sandboxInputWindow bytes and never waits to take more.
type shellInput struct {
	call *sandboxCall
	mu   sync.Mutex
	data []byte
	err  error
	// wake holds a token when data or err may have changed.
	wake chan struct{}
}

func newShellInput(call *sandboxCall) *shellInput {
	return &shellInput{call: call, wake: make(chan struct{}, 1)}
}

// put adds input that the server sent.
func (in *shellInput) put(data []byte) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.data)+len(data) > sandboxInputWindow {
		return errors.New("the server sent more input than its credit")
	}
	in.data = append(in.data, data...)
	in.notify()
	return nil
}

// end ends the input with err once the shell took what came before.
func (in *shellInput) end(err error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.err == nil {
		in.err = err
	}
	in.notify()
}

func (in *shellInput) notify() {
	select {
	case in.wake <- struct{}{}:
	default:
	}
}

func (in *shellInput) Read(p []byte) (int, error) {
	for {
		in.mu.Lock()
		n := copy(p, in.data)
		in.data = in.data[n:]
		err := in.err
		in.mu.Unlock()
		if n > 0 {
			// A credit that fails to reach the server ends the call, which
			// the receiver of the call reports.
			_ = in.call.send(&coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Credit{Credit: uint32(n)}}) //nolint:gosec // n is at most sandboxInputWindow.
			return n, nil
		}
		if err != nil {
			return 0, err
		}
		<-in.wake
	}
}
