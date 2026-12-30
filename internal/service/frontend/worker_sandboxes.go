// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/terminal"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// workerSandboxes reach the named sandboxes of the hosts of workers through
// the coordinators (Spec 117, "Workers"). Each call goes to the worker of
// the host that sent the latest heartbeat, and asks nothing of the others.
type workerSandboxes struct {
	coordinator coordinator.Client
}

var _ apiv1.WorkerSandboxes = workerSandboxes{}

// Hosts returns the hosts of the workers that report one, by name: none
// while no coordinator runs. When some coordinators do not list their
// workers, it returns the hosts of the others, with errWorkersUnread.
func (w workerSandboxes) Hosts(ctx context.Context) ([]apiv1.WorkerSandboxHost, error) {
	workers, err := w.workers(ctx)
	var hosts []apiv1.WorkerSandboxHost
	for _, worker := range workers {
		report := worker.GetSandboxHost()
		if report.GetId() == "" {
			continue
		}
		i := slices.IndexFunc(hosts, func(h apiv1.WorkerSandboxHost) bool { return h.ID == report.GetId() })
		if i < 0 {
			// The first worker by ID names the host, so that its name
			// does not change with the order of heartbeats.
			hosts = append(hosts, apiv1.WorkerSandboxHost{ID: report.GetId(), Name: report.GetName()})
			i = len(hosts) - 1
		}
		host := &hosts[i]
		host.Ready = host.Ready || report.GetReady()
		host.Connected = host.Connected || workerConnected(worker)
		host.Workers = append(host.Workers, worker.GetWorkerId())
	}
	slices.SortFunc(hosts, func(x, y apiv1.WorkerSandboxHost) int {
		return cmp.Or(cmp.Compare(x.Name, y.Name), cmp.Compare(x.ID, y.ID))
	})
	return hosts, err
}

// Host returns the sandboxes of the host whose folder has the ID id.
func (w workerSandboxes) Host(ctx context.Context, id string) (apiv1.SandboxHost, string, error) {
	host, err := w.host(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return host, host.worker, nil
}

// host returns the sandboxes of the host whose folder has the ID id,
// through its connected worker with the latest heartbeat.
func (w workerSandboxes) host(ctx context.Context, id string) (*workerSandboxHost, error) {
	workers, err := w.workers(ctx)
	var name string
	var picked *coordinatorv1.WorkerInfo
	for _, worker := range workers {
		if worker.GetSandboxHost().GetId() != id {
			continue
		}
		name = cmp.Or(name, worker.GetSandboxHost().GetName())
		if workerConnected(worker) && (picked == nil || worker.GetLastHeartbeatAt() > picked.GetLastHeartbeatAt()) {
			picked = worker
		}
	}
	switch {
	case picked != nil:
		return &workerSandboxHost{coordinator: w.coordinator, id: id, worker: picked.GetWorkerId()}, nil
	case err != nil:
		// A coordinator that did not list its workers may hold one of the
		// host.
		return nil, fmt.Errorf("%w: %w", apiv1.ErrSandboxCallFailed, err)
	case name == "":
		return nil, fmt.Errorf("%w %q", apiv1.ErrSandboxHostNotFound, id)
	}
	return nil, fmt.Errorf("%w: %s", apiv1.ErrSandboxHostOffline, name)
}

// errWorkersUnread is the error of a read of the workers that some
// coordinators did not answer. The sandbox pages show it to anyone who
// sees a namespace, so it leaves out the reason, which can name the
// addresses of coordinators. The log of the server has the reason.
var errWorkersUnread = errors.New("a coordinator did not list its workers")

// workers returns the workers, ordered by ID, that the coordinators list:
// none while no coordinator runs. When some coordinators do not list
// theirs, it returns those of the others, with errWorkersUnread.
func (w workerSandboxes) workers(ctx context.Context) ([]*coordinatorv1.WorkerInfo, error) {
	workers, err := w.coordinator.GetWorkers(ctx)
	switch {
	case errors.Is(err, coordinator.ErrNoCoordinators):
		return nil, nil
	case err != nil:
		logger.Warn(ctx, "Failed to read the workers of the coordinators", tag.Error(err))
		err = errWorkersUnread
	}
	slices.SortFunc(workers, func(x, y *coordinatorv1.WorkerInfo) int { return cmp.Compare(x.GetWorkerId(), y.GetWorkerId()) })
	return workers, err
}

// workerConnected reports whether a worker sent a heartbeat lately enough
// to take a call.
func workerConnected(worker *coordinatorv1.WorkerInfo) bool {
	return worker.GetHealthStatus() != coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY
}

// workerSandboxHost is the folder of the named sandboxes of the host of a
// worker, which each call reaches through the worker.
type workerSandboxHost struct {
	coordinator coordinator.Client
	// id is the ID of the folder, and worker the worker of the host that
	// answers.
	id, worker string
}

var (
	_ apiv1.SandboxHost  = (*workerSandboxHost)(nil)
	_ terminal.Sandboxes = (*workerSandboxHost)(nil)
)

func (h *workerSandboxHost) List(ctx context.Context) ([]storage.Info, error) {
	reply, err := h.ask(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_LIST})
	if err != nil {
		return nil, err
	}
	list := reply.GetList()
	if list == nil {
		return nil, h.unexpected(reply)
	}
	infos := make([]storage.Info, 0, len(list.GetSandboxes()))
	for _, info := range list.GetSandboxes() {
		infos = append(infos, convert.ProtoToSandboxInfo(info))
	}
	return infos, nil
}

func (h *workerSandboxHost) Check(ctx context.Context) error {
	reply, err := h.ask(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_CHECK})
	if err != nil {
		return err
	}
	if reply.GetCheck() == nil {
		return h.unexpected(reply)
	}
	return convert.ProtoToSandboxCheck(reply.GetCheck())
}

func (h *workerSandboxHost) Stop(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.end(ctx, coordinatorv1.SandboxOperation_SANDBOX_OPERATION_STOP, ns, name)
}

func (h *workerSandboxHost) Delete(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error) {
	return h.end(ctx, coordinatorv1.SandboxOperation_SANDBOX_OPERATION_DELETE, ns, name)
}

func (h *workerSandboxHost) SignIns(ctx context.Context, ns storage.Namespace) ([]storage.SignIn, error) {
	reply, err := h.ask(ctx, &coordinatorv1.SandboxAction{
		Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_INS,
		Namespace: convert.SandboxNamespaceToProto(ns),
	})
	if err != nil {
		return nil, err
	}
	if reply.GetSignIns() == nil {
		return nil, h.unexpected(reply)
	}
	return convert.ProtoToSandboxSignIns(reply.GetSignIns()), nil
}

func (h *workerSandboxHost) SignOut(ctx context.Context, ns storage.Namespace, cli string) error {
	return h.done(ctx, &coordinatorv1.SandboxAction{
		Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_OUT,
		Namespace: convert.SandboxNamespaceToProto(ns),
		Cli:       cli,
	})
}

func (h *workerSandboxHost) Settings(ctx context.Context) (storage.SettingsReport, error) {
	return h.settings(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SETTINGS})
}

func (h *workerSandboxHost) SetSettings(ctx context.Context, set storage.HostSettings) (storage.SettingsReport, error) {
	return h.settings(ctx, &coordinatorv1.SandboxAction{
		Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SET_SETTINGS,
		Settings:  convert.SandboxHostSettingsToProto(set),
	})
}

// settings makes a call of action, which the worker ends with the settings
// of its host.
func (h *workerSandboxHost) settings(ctx context.Context, action *coordinatorv1.SandboxAction) (storage.SettingsReport, error) {
	reply, err := h.ask(ctx, action)
	if err != nil {
		return storage.SettingsReport{}, err
	}
	if reply.GetSettings() == nil {
		return storage.SettingsReport{}, h.unexpected(reply)
	}
	return convert.ProtoToSandboxSettings(reply.GetSettings()), nil
}

func (h *workerSandboxHost) ListCache(ctx context.Context) ([]storage.CacheItem, error) {
	return h.cache(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_CACHE})
}

func (h *workerSandboxHost) DeleteCache(ctx context.Context, id string) (storage.CacheItem, error) {
	items, err := h.cache(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_DELETE_CACHE, CacheId: id})
	if err != nil {
		return storage.CacheItem{}, err
	}
	if len(items) != 1 {
		return storage.CacheItem{}, fmt.Errorf("the worker %s answered the deletion of %s with %d items", h.worker, id, len(items))
	}
	return items[0], nil
}

func (h *workerSandboxHost) DeleteUnusedCache(ctx context.Context) ([]storage.CacheItem, error) {
	return h.cache(ctx, &coordinatorv1.SandboxAction{Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_DELETE_CACHE, Unused: true})
}

// cache makes a call of action, which the worker ends with images and
// agent CLIs of its host, and with the error of a deletion that deleted
// them and then failed.
func (h *workerSandboxHost) cache(ctx context.Context, action *coordinatorv1.SandboxAction) ([]storage.CacheItem, error) {
	reply, err := h.ask(ctx, action)
	if err != nil {
		return nil, err
	}
	cache := reply.GetCache()
	if cache == nil {
		return nil, h.unexpected(reply)
	}
	items := convert.ProtoToSandboxCache(cache)
	if e := cache.GetError(); e != nil {
		return items, h.refused(e)
	}
	return items, nil
}

// done makes a call of action, which the worker ends with done.
func (h *workerSandboxHost) done(ctx context.Context, action *coordinatorv1.SandboxAction) error {
	reply, err := h.ask(ctx, action)
	if err != nil {
		return err
	}
	if reply.GetDone() == nil {
		return h.unexpected(reply)
	}
	return nil
}

// end makes a call of op, a stop or a deletion of the sandbox name of ns,
// and returns once the sandbox agreed. The rest of the call tells how the
// end went, until ctx ends it; the end goes on.
func (h *workerSandboxHost) end(ctx context.Context, op coordinatorv1.SandboxOperation, ns storage.Namespace, name string) (client.Ending, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := h.call(ctx, &coordinatorv1.SandboxAction{Operation: op, Namespace: convert.SandboxNamespaceToProto(ns), Name: name})
	if err != nil {
		cancel()
		return nil, err
	}
	reply, err := stream.Recv()
	switch {
	case err != nil:
		err = h.lost(ctx, err)
	case reply.GetError() != nil:
		err = h.refused(reply.GetError())
	case reply.GetStopping() == nil:
		err = h.unexpected(reply)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	e := &workerEnding{done: make(chan struct{})}
	go func() {
		defer close(e.done)
		defer cancel()
		reply, err := stream.Recv()
		switch {
		case err != nil && ctx.Err() != nil:
			e.err = ctx.Err()
		case err != nil:
			e.err = h.lost(ctx, err)
		case reply.GetError() != nil:
			e.err = convert.ProtoToSandboxError(reply.GetError())
		case reply.GetDone() == nil:
			e.err = h.unexpected(reply)
		}
	}()
	return e, nil
}

// workerEnding is the end of a sandbox of a worker that the rest of its
// call tells.
type workerEnding struct {
	done chan struct{}
	err  error
}

func (e *workerEnding) Wait(ctx context.Context) error {
	select {
	case <-e.done:
		return e.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// OpenShell opens the sandbox on the host of the worker, and returns once
// it opened. The call lasts until Close, or until ctx ends.
func (h *workerSandboxHost) OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (terminal.Sandbox, error) {
	return h.open(ctx, &coordinatorv1.SandboxAction{
		Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SHELL,
		Namespace: convert.SandboxNamespaceToProto(storage.NamespaceOf(ns)),
		Name:      name,
		Image:     image,
	}, log)
}

// OpenSignIn opens a sandbox of its own on the host of the worker for the
// sign-in of cli, and returns once it opened. The call lasts until Close,
// or until ctx ends, and the worker deletes the sandbox then.
func (h *workerSandboxHost) OpenSignIn(ctx context.Context, ns namespace.Namespace, cli string, log io.Writer) (terminal.Sandbox, error) {
	return h.open(ctx, &coordinatorv1.SandboxAction{
		Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_SIGN_IN,
		Namespace: convert.SandboxNamespaceToProto(storage.NamespaceOf(ns)),
		Cli:       cli,
	}, log)
}

// open makes a call of action, which opens a sandbox for a shell, and
// returns once it opened. The notes of the open go to log.
func (h *workerSandboxHost) open(ctx context.Context, action *coordinatorv1.SandboxAction, log io.Writer) (terminal.Sandbox, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := h.call(ctx, action)
	if err != nil {
		cancel()
		return nil, err
	}
	for {
		reply, err := stream.Recv()
		if err != nil {
			cancel()
			return nil, h.lost(ctx, err)
		}
		switch kind := reply.GetKind().(type) {
		case *coordinatorv1.SandboxReply_Note:
			if _, err := log.Write(kind.Note); err != nil {
				cancel()
				return nil, err
			}
		case *coordinatorv1.SandboxReply_Opened:
			return &workerShellSandbox{host: h, stream: stream, cancel: cancel, log: log}, nil
		case *coordinatorv1.SandboxReply_Error:
			cancel()
			return nil, h.refused(kind.Error)
		default:
			cancel()
			return nil, h.unexpected(reply)
		}
	}
}

// ask makes a call of action, and returns the reply that ends it.
func (h *workerSandboxHost) ask(ctx context.Context, action *coordinatorv1.SandboxAction) (*coordinatorv1.SandboxReply, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := h.call(ctx, action)
	if err != nil {
		return nil, err
	}
	reply, err := stream.Recv()
	if err != nil {
		return nil, h.lost(ctx, err)
	}
	if e := reply.GetError(); e != nil {
		return nil, h.refused(e)
	}
	return reply, nil
}

// refused returns the error of e, with which the worker answered an action.
func (h *workerSandboxHost) refused(e *coordinatorv1.SandboxError) error {
	if strings.HasPrefix(e.GetMessage(), convert.UnknownSandboxOperation) {
		return fmt.Errorf("%w %s, which is of an older release than the server", apiv1.ErrSandboxWorkerOutdated, h.worker)
	}
	return convert.ProtoToSandboxError(e)
}

// call makes a call to the worker, and sends it action once the worker took
// the call. Before the action, the worker does nothing.
func (h *workerSandboxHost) call(ctx context.Context, action *coordinatorv1.SandboxAction) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	stream, err := h.coordinator.CallSandbox(ctx, &coordinatorv1.SandboxCall{Id: uuid.NewString(), WorkerId: h.worker, HostId: h.id})
	switch {
	case err == nil:
	case errors.Is(err, coordinator.ErrSandboxCallNotTaken):
		return nil, err
	case ctx.Err() != nil:
		return nil, fmt.Errorf("the worker %s: %w", h.worker, err)
	default:
		return nil, h.failure(ctx, apiv1.ErrSandboxCallFailed, err)
	}
	if err := stream.Send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Action{Action: action}}); err != nil {
		return nil, h.lost(ctx, err)
	}
	return stream, nil
}

// lost returns the error of a call whose stream broke with err after its
// action.
func (h *workerSandboxHost) lost(ctx context.Context, err error) error {
	return h.failure(ctx, apiv1.ErrSandboxAnswerLost, err)
}

// failure returns kind for a call to the worker that failed with err, and
// logs err. As with errWorkersUnread, the error leaves err out: the sandbox
// pages show it to anyone who sees a namespace, and err can name the
// addresses of coordinators.
func (h *workerSandboxHost) failure(ctx context.Context, kind, err error) error {
	logger.Warn(ctx, "A call to the sandboxes of a worker failed", tag.WorkerID(h.worker), tag.Error(err))
	return fmt.Errorf("%w %s", kind, h.worker)
}

// unexpected returns the error of a reply that the call did not expect.
func (h *workerSandboxHost) unexpected(reply *coordinatorv1.SandboxReply) error {
	return fmt.Errorf("the worker %s sent %T, which the call does not expect", h.worker, reply.GetKind())
}

// workerShellSandbox is a sandbox of the host of a worker that a shell uses
// until Close, which ends the call.
type workerShellSandbox struct {
	host   *workerSandboxHost
	stream coordinatorv1.CoordinatorService_CallSandboxClient
	cancel context.CancelFunc
	// log gets the notes of the sandbox after the open, as it got those of
	// the open.
	log io.Writer
	// sendMu serializes the sends of the input, the size, and the signals,
	// which come from goroutines of their own.
	sendMu sync.Mutex
	// shell is the shell once it started, whose receiver ends with the
	// call.
	shell *workerShell
}

func (b *workerShellSandbox) send(request *coordinatorv1.SandboxRequest) error {
	b.sendMu.Lock()
	defer b.sendMu.Unlock()
	return b.stream.Send(request)
}

// StartShell starts the shell on the worker, and returns once it runs. The
// notes of the start, and output that the shell writes before the worker
// says that it runs, pass on meanwhile.
func (b *workerShellSandbox) StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (terminal.Shell, error) {
	context.AfterFunc(ctx, b.cancel)
	if err := b.send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Start{Start: &coordinatorv1.SandboxShellStart{
		Size:      &coordinatorv1.SandboxTerminalSize{Rows: uint32(size.Rows), Cols: uint32(size.Cols)},
		Variables: vars,
	}}}); err != nil {
		return nil, b.host.lost(ctx, err)
	}
	for {
		reply, err := b.stream.Recv()
		if err != nil {
			return nil, b.host.lost(ctx, err)
		}
		switch kind := reply.GetKind().(type) {
		case *coordinatorv1.SandboxReply_Note:
			if _, err := b.log.Write(kind.Note); err != nil {
				return nil, err
			}
		case *coordinatorv1.SandboxReply_Output:
			if _, err := stdout.Write(kind.Output); err != nil {
				return nil, err
			}
		case *coordinatorv1.SandboxReply_Started:
			shell := &workerShell{box: b, creditAdded: make(chan struct{}, 1), ended: make(chan struct{}), received: make(chan struct{})}
			b.shell = shell
			go shell.receive(ctx, stdout)
			go shell.feed(stdin)
			return shell, nil
		case *coordinatorv1.SandboxReply_Error:
			return nil, convert.ProtoToSandboxError(kind.Error)
		default:
			return nil, b.host.unexpected(reply)
		}
	}
}

// Close ends the call, and with it the shell on the worker if it still
// runs. The worker closes its sandbox.
func (b *workerShellSandbox) Close() error {
	b.cancel()
	if b.shell != nil {
		<-b.shell.received
	}
	return nil
}

// workerShell is a shell on the host of a worker. Its receiver passes the
// output to the terminal as the terminal reads it, so that a terminal that
// reads slowly slows the worker through the flow control of gRPC. Its
// feeder sends the input within the credit that the worker gives.
type workerShell struct {
	box *workerShellSandbox
	// mu guards credit, the bytes of input that the worker takes now.
	// creditAdded holds a token when it grew, or the shell ended.
	mu          sync.Mutex
	credit      int
	creditAdded chan struct{}
	// ended closes once the shell ended, with err, as Wait returns it.
	// received closes once the receiver ended.
	ended    chan struct{}
	err      error
	received chan struct{}
}

// workerShellChunk is the most input that one message carries.
const workerShellChunk = 16 << 10

// receive passes the replies of the worker on until the call ends.
func (s *workerShell) receive(ctx context.Context, stdout io.Writer) {
	defer close(s.received)
	for {
		reply, err := s.box.stream.Recv()
		if err != nil {
			// The end of the call after that of the shell loses nothing.
			if !s.done() {
				s.end(s.box.host.lost(ctx, err))
			}
			return
		}
		switch kind := reply.GetKind().(type) {
		case *coordinatorv1.SandboxReply_Note:
			_, _ = s.box.log.Write(kind.Note)
		case *coordinatorv1.SandboxReply_Output:
			if _, err := stdout.Write(kind.Output); err != nil {
				// Nothing reads the shell: the call ends, which kills it.
				s.box.cancel()
				s.end(err)
				return
			}
		case *coordinatorv1.SandboxReply_Credit:
			s.mu.Lock()
			s.credit += int(kind.Credit)
			s.mu.Unlock()
			s.wake()
		case *coordinatorv1.SandboxReply_Exit:
			s.end(convert.ProtoToSandboxExit(kind.Exit))
		case *coordinatorv1.SandboxReply_Error:
			s.end(convert.ProtoToSandboxError(kind.Error))
		default:
			s.box.cancel()
			s.end(s.box.host.unexpected(reply))
			return
		}
	}
}

// end ends the shell with err, unless it ended already.
func (s *workerShell) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.ended:
		return
	default:
	}
	s.err = err
	close(s.ended)
	s.wake()
}

func (s *workerShell) wake() {
	select {
	case s.creditAdded <- struct{}{}:
	default:
	}
}

// feed sends what stdin gives, within the credit of the worker, until
// stdin ends or the shell does.
func (s *workerShell) feed(stdin io.Reader) {
	buf := make([]byte, workerShellChunk)
	for {
		n, ok := s.takeCredit(len(buf))
		if !ok {
			return
		}
		read, err := stdin.Read(buf[:n])
		if read > 0 {
			s.giveBack(n - read)
			data := slices.Clone(buf[:read])
			if s.box.send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Input{Input: data}}) != nil {
				// The receiver reports the end of the call.
				return
			}
		} else {
			s.giveBack(n)
		}
		if err != nil {
			return
		}
	}
}

// takeCredit waits for credit, and takes up to most bytes of it. It
// reports false once the shell ended.
func (s *workerShell) takeCredit(most int) (int, bool) {
	for {
		s.mu.Lock()
		n := min(s.credit, most)
		s.credit -= n
		s.mu.Unlock()
		if n > 0 {
			return n, true
		}
		select {
		case <-s.ended:
			return 0, false
		case <-s.creditAdded:
		}
	}
}

func (s *workerShell) giveBack(n int) {
	if n == 0 {
		return
	}
	s.mu.Lock()
	s.credit += n
	s.mu.Unlock()
}

func (s *workerShell) Resize(size guest.TerminalSize) error {
	if s.done() {
		return os.ErrProcessDone
	}
	return s.box.send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Resize{
		Resize: &coordinatorv1.SandboxTerminalSize{Rows: uint32(size.Rows), Cols: uint32(size.Cols)},
	}})
}

// workerShellSignals are the signals that a shell on a worker takes.
var workerShellSignals = map[os.Signal]coordinatorv1.SandboxSignal{
	syscall.SIGHUP: coordinatorv1.SandboxSignal_SANDBOX_SIGNAL_HANGUP,
	os.Kill:        coordinatorv1.SandboxSignal_SANDBOX_SIGNAL_KILL,
}

func (s *workerShell) Signal(sig os.Signal) error {
	signal, ok := workerShellSignals[sig]
	switch {
	case !ok:
		return fmt.Errorf("a shell on a worker takes no signal %v", sig)
	case s.done():
		return os.ErrProcessDone
	}
	return s.box.send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Signal{Signal: signal}})
}

func (s *workerShell) Wait() error {
	<-s.ended
	return s.err
}

func (s *workerShell) done() bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}
