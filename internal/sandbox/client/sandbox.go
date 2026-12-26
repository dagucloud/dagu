// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// maxAttempts bounds how often Open starts an owner, or asks again after an
// owner ended before it answered.
const maxAttempts = 5

// Request asks for the sandbox of a step.
type Request struct {
	Namespace storage.Namespace
	// Run and Attempt name the DAG run that owns a sandbox without a name.
	Run     ir.DAGRunRef
	Attempt string
	// Use is the step, which storage.List shows while it uses the sandbox.
	Use storage.Use
	// Sandbox is the sandbox of the step, with its values resolved. Without
	// Image, the step takes the image of a named sandbox that exists, and a
	// sandbox that Dagu makes has the default image.
	Sandbox ir.Sandbox
	// Login authenticates the pull of the image.
	Login image.Login
	// Log gets the lines that the log of the step shows about the sandbox:
	// a pull, a new sandbox, a restart, and kept files that were lost.
	Log io.Writer
	// OnMake, when set, is called when Dagu begins to make a new sandbox for
	// the step from image, before it has the image. It is called before Open
	// returns, and again when Open has to begin anew.
	OnMake func(image string) `json:"-"`
}

// Sandbox is a sandbox that is in use by a step or a shell. It keeps its
// settings until Close.
type Sandbox struct {
	box   storage.Box
	lease net.Conn
	id    string
	env   []string
	// image and digest name the image that the sandbox was made from.
	image  string
	digest digest.Digest
	log    io.Writer
	// mu guards ends, which end the commands of the step at Close.
	mu   sync.Mutex
	ends []context.CancelCauseFunc
}

// Open returns the sandbox of a step once it runs with the settings of the
// step and the host. It starts the owner of the sandbox if none runs. A
// step that asks for other settings than the sandbox has waits until the
// sandbox is idle, and later steps with its current settings wait behind
// it. A step of another build of dagu than the owner's waits until the
// sandbox is idle too, and then for the owner to end.
func Open(ctx context.Context, host storage.Host, req Request) (*Sandbox, error) {
	return open(ctx, host, req, false)
}

// open opens the sandbox of req, for a shell with shell.
func open(ctx context.Context, host storage.Host, req Request, shell bool) (*Sandbox, error) {
	k, err := platform.Find(host.Programs())
	if err != nil {
		return nil, err
	}
	set, err := settingsOf(req.Sandbox, host)
	if err != nil {
		return nil, err
	}
	// A host without the programs of this release fails before it makes a
	// folder or pulls an image, with all that check finds it lacks.
	programs, err := k.Verify("")
	if err != nil {
		if check := k.Check(); check != nil {
			return nil, check
		}
		return nil, err
	}
	box, cfg, err := boxOf(ctx, host, req)
	if err != nil {
		return nil, err
	}
	build, err := k.Build()
	if err != nil {
		return nil, fmt.Errorf("identify the build of dagu: %w", err)
	}
	cfg.Build = build
	cfg.Limits = host.Limits()
	ask := ownerwire.Request{Lease: &ownerwire.LeaseRequest{
		Build:      build,
		Programs:   programs,
		Settings:   set,
		Login:      req.Login,
		Limits:     cfg.Limits,
		Namespaces: host.Namespaces,
		Use:        req.Use,
		Shell:      shell,
	}}
	// A wait for an owner of another build is no attempt: that owner ends
	// once the sandbox is idle.
	for attempts := 0; attempts < maxAttempts; {
		conn, err := box.Dial()
		if err != nil {
			attempts++
			// A person deleted the sandbox meanwhile, and the next attempt
			// makes it anew.
			if err := spawn(ctx, k, box, cfg); err != nil && !errors.Is(err, storage.ErrFolderGone) {
				return nil, err
			}
			continue
		}
		sb, err := askLease(ctx, conn, ask, req.Log, req.OnMake)
		switch {
		case err == nil:
			sb.box, sb.log = box, req.Log
			return sb, nil
		case errors.Is(err, errRetired):
			_, _ = fmt.Fprintln(req.Log, "The sandbox runs with another build of dagu. The step waits until it is idle, and Dagu starts it with this build.")
			if err := box.AwaitOwnerEnd(ctx); err != nil {
				return nil, err
			}
		case errors.Is(err, errGone):
			attempts++
		default:
			return nil, err
		}
	}
	return nil, fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		box.Dir, maxAttempts, box.LogFile())
}

var (
	// errGone tells Open that the owner ended before it answered.
	errGone = errors.New("the owner ended")
	// errRetired tells Open that the owner runs another build of dagu.
	errRetired = errors.New("the owner retired")
	// errClosed is the error of a command that ran when the step closed
	// its sandbox.
	errClosed = errors.New("the step ended its use of the sandbox while the command ran")
)

// askLease sends ask over conn, and waits for the lease. It returns errGone
// when the owner ended before it answered, and errRetired when it runs
// another build of dagu. log and onMake are those of Request.
func askLease(ctx context.Context, conn net.Conn, ask ownerwire.Request, log io.Writer, onMake func(image string)) (*Sandbox, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := ownerwire.WriteFrame(conn, ask); err != nil {
		_ = conn.Close()
		return nil, ctxErr(ctx, errGone)
	}
	for {
		var rep ownerwire.Reply
		if err := ownerwire.ReadFrame(conn, &rep); err != nil {
			_ = conn.Close()
			return nil, ctxErr(ctx, errGone)
		}
		switch {
		case rep.Note != "":
			_, _ = fmt.Fprintln(log, rep.Note)
		case rep.Making != "":
			if onMake != nil {
				onMake(rep.Making)
			}
		case rep.Ready != nil:
			if !stop() {
				_ = conn.Close()
				return nil, ctx.Err()
			}
			return &Sandbox{lease: conn, id: rep.Ready.Lease, env: rep.Ready.Env, image: rep.Ready.Image, digest: rep.Ready.Digest}, nil
		case rep.Retired:
			_ = conn.Close()
			return nil, errRetired
		default:
			_ = conn.Close()
			return nil, errors.New(rep.Error)
		}
	}
}

// ctxErr returns ctx.Err() if ctx is done, and err otherwise.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Env returns the variables of the image, with HOME=/root if the image sets
// no HOME: the first of the variables of a command (Spec 117, "Environment
// and User").
func (s *Sandbox) Env() []string {
	env := slices.Clone(s.env)
	if !slices.ContainsFunc(env, func(v string) bool { return strings.HasPrefix(v, "HOME=") }) {
		env = append(env, "HOME=/root")
	}
	return env
}

// Image returns the reference and the digest of the image that the sandbox
// was made from.
func (s *Sandbox) Image() (string, digest.Digest) {
	return s.image, s.digest
}

// Share is a folder or a file of the host that a command sees at Path, an
// absolute path.
type Share struct {
	Path string `json:"path"`
	// Source is its absolute path on the host, or "" for Path.
	Source string `json:"source,omitempty"`
	// ReadOnly keeps the programs of the sandbox from changing it.
	ReadOnly bool `json:"readOnly,omitempty"`
}

// Access is what a command of a sandbox reaches of the host, besides the
// network that its sandbox has.
type Access struct {
	// Shares are the folders and files of the host that the command sees.
	Shares []Share `json:"shares"`
	// Services are the ports of 127.0.0.1 at which the caller serves the
	// command, such as the relay of its model. The programs of the sandbox
	// reach each at the same port of their own 127.0.0.1, whatever the key
	// network says, and only while the command runs. Those of other commands
	// reach them too, so a service that must know its command asks for a
	// secret.
	Services []int `json:"services,omitempty"`
}

// sharesOf returns shares as the owner reads them.
func sharesOf(shares []Share) []ownerwire.Share {
	if shares == nil {
		return nil
	}
	out := make([]ownerwire.Share, len(shares))
	for i, share := range shares {
		out[i] = ownerwire.Share(share)
	}
	return out
}

// Command returns a command of the sandbox that runs name with arg, and has
// the access to the host of access. The caller sets the other fields of the
// command before it starts it.
func (s *Sandbox) Command(ctx context.Context, access Access, name string, arg ...string) (*guest.Cmd, error) {
	conn, list, err := s.session(ctx, access)
	if err != nil {
		return nil, err
	}
	ctx, end := context.WithCancelCause(ctx)
	s.mu.Lock()
	s.ends = append(s.ends, end)
	s.mu.Unlock()
	cmd := guest.Command(ctx, conn, name, arg...)
	cmd.Shares, cmd.Services = list, access.Services
	return cmd, nil
}

// session opens a session of the sandbox with access, and returns its
// stream and the shares of its command.
func (s *Sandbox) session(ctx context.Context, access Access) (net.Conn, []guest.Share, error) {
	conn, err := s.box.Dial()
	if err != nil {
		return nil, nil, fmt.Errorf("reach the owner of the sandbox: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	ask := ownerwire.SessionRequest{Lease: s.id, Shares: sharesOf(access.Shares), Services: access.Services}
	if err := ownerwire.WriteFrame(conn, ownerwire.Request{Session: &ask}); err != nil {
		_ = conn.Close()
		return nil, nil, ctxErr(ctx, fmt.Errorf("reach the owner of the sandbox: %w", err))
	}
	for {
		var rep ownerwire.Reply
		if err := ownerwire.ReadFrame(conn, &rep); err != nil {
			_ = conn.Close()
			return nil, nil, ctxErr(ctx, fmt.Errorf("%w: the owner of the sandbox did not answer: %w", guest.ErrEnded, err))
		}
		switch {
		case rep.Note != "":
			_, _ = fmt.Fprintln(s.log, rep.Note)
		case rep.Shares != nil:
			if !stop() {
				_ = conn.Close()
				return nil, nil, ctx.Err()
			}
			return conn, *rep.Shares, nil
		default:
			_ = conn.Close()
			return nil, nil, errors.New(rep.Error)
		}
	}
}

// Close ends the use of the sandbox by the step. The commands of the step
// that still run are killed, as the processes of a step are when it ends,
// and their Wait returns an error. Once it returns, a stop or a deletion
// no longer finds the sandbox in use by the step.
func (s *Sandbox) Close() error {
	// The commands are done before the owner ends their streams, so that
	// their error tells why.
	s.mu.Lock()
	for _, end := range s.ends {
		end(errClosed)
	}
	s.ends = nil
	s.mu.Unlock()
	// The owner closes the connection once it released the lease, so that
	// a stop that follows finds the sandbox idle.
	if half, ok := s.lease.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
		_ = s.lease.SetReadDeadline(time.Now().Add(ownerwire.RequestTimeout))
		_, _ = io.Copy(io.Discard, s.lease)
	}
	return s.lease.Close()
}

// Check returns what host lacks to start a sandbox, and how to add it, or
// nil.
func Check(host storage.Host) error {
	k, err := platform.Find(host.Programs())
	if err != nil {
		return err
	}
	return k.Check()
}

// settingsOf returns the settings of sb, and checks them.
func settingsOf(sb ir.Sandbox, host storage.Host) (storage.Settings, error) {
	switch {
	case sb.CPUs < 1 || sb.Memory < 1 || sb.Disk < 1:
		return storage.Settings{}, fmt.Errorf("the sandbox needs CPUs, memory, and disk, got %d, %d, and %d", sb.CPUs, sb.Memory, sb.Disk)
	case host.Dir == "" || host.MaxRunning < 1 || host.MaxMemory < 1 || host.MaxDisk < 1 || host.KeepUnused <= 0:
		return storage.Settings{}, errors.New("the host has no folder or no limits for sandboxes")
	}
	if _, err := sandbox.NetworkOf(sb.Network, host.DenyNetwork); err != nil {
		return storage.Settings{}, err
	}
	set := storage.Settings{Image: sb.Image, Deny: sorted(host.DenyNetwork), CPUs: sb.CPUs, Memory: sb.Memory, Disk: sb.Disk}
	if sb.Network != nil {
		// An empty network stays empty, not nil, which would open the
		// Internet.
		set.Network = sorted(sb.Network)
	}
	return set, nil
}

// sorted returns a sorted copy of list without duplicates.
func sorted(list []string) []string {
	list = slices.Clone(list)
	slices.Sort(list)
	return slices.Compact(list)
}

// boxOf returns the folder of the sandbox of req, and the configuration of
// its owner. For a sandbox of a run, it holds the lock of the run.
func boxOf(ctx context.Context, host storage.Host, req Request) (storage.Box, ownerwire.Config, error) {
	cfg := ownerwire.Config{Host: host.Dir, Images: host.Images(), Namespace: req.Namespace}
	if req.Sandbox.Name != "" {
		box, err := host.Named(req.Namespace, req.Sandbox.Name)
		cfg.Dir, cfg.Name = box.Dir, req.Sandbox.Name
		return box, cfg, err
	}
	if req.Run.Name == "" || req.Run.ID == "" || req.Attempt == "" {
		return storage.Box{}, cfg, errors.New("a sandbox without a name needs its DAG run")
	}
	box, lock, err := host.RunBox(ctx, req.Namespace, req.Run, req.Attempt, req.Sandbox, req.Log)
	if err != nil {
		return storage.Box{}, cfg, err
	}
	cfg.Dir, cfg.RunLock = box.Dir, lock
	return box, cfg, nil
}

// spawn starts the owner of the sandbox in box unless another process
// started one, and returns once it takes connections. It fails with
// storage.ErrFolderGone when a person deleted the sandbox meanwhile.
func spawn(ctx context.Context, k platform.Kind, box storage.Box, cfg ownerwire.Config) error {
	if err := box.Make(); err != nil {
		return err
	}
	unlock, err := box.TakeStart(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if conn, err := box.Dial(); err == nil {
		return conn.Close()
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	log, err := box.OpenLog()
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	// The owner prints one line once it takes connections, or why it
	// cannot.
	lines, out, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := k.OwnerCmd()
	// The owner outlives this process, and must not hold its working
	// directory.
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(config)
	cmd.Stdout, cmd.Stderr = out, log
	err = cmd.Start()
	_ = out.Close()
	if err != nil {
		_ = lines.Close()
		return ownerFailed(k, err)
	}
	// The owner outlives this process when it must; until then, this
	// process reaps it.
	go func() { _ = cmd.Wait() }()
	line := make(chan string, 1)
	go func() {
		defer func() { _ = lines.Close() }()
		text, _ := bufio.NewReader(lines).ReadString('\n')
		line <- strings.TrimSpace(text)
	}()
	select {
	case text := <-line:
		if text != ownerwire.ReadyLine {
			return ownerFailed(k, fmt.Errorf("%s; see %s", text, box.LogFile()))
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ownerFailed returns err, the error of an owner that did not start, with
// what the host lacks to run it.
func ownerFailed(k platform.Kind, err error) error {
	return platform.WithCheck(k, fmt.Errorf("start the owner of the sandbox: %w", err))
}
