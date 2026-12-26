// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// OwnerCommand is the hidden command of dagu that runs Serve.
const OwnerCommand = "sandbox-owner"

// readyLine is what an owner prints once it takes connections.
const readyLine = "ready"

// maxAttempts bounds how often Open starts an owner, or asks again after an
// owner ended before it answered.
const maxAttempts = 5

// Host is how this host runs sandboxes.
type Host struct {
	// Dir is the folder of the sandboxes and the images of this host.
	Dir string
	// DenyNetwork holds the entries of sandbox.deny_network.
	DenyNetwork []string
	// Configured holds the settings of the host that the configuration of
	// this process sets, which come before those that a person sets with
	// SetSettings.
	Configured HostSettings
	// Namespaces tells that namespaces are on. A command that an error
	// names then names the namespace of the sandbox.
	Namespaces bool
}

// Namespace is the namespace of a sandbox. A named sandbox belongs to the
// ID of its namespace, so a namespace that is created again under the name
// of a deleted one has none of the sandboxes of the deleted one.
type Namespace struct {
	// ID is the ID of the namespace, or empty for the default namespace,
	// which has the same sandboxes while namespaces are on and off.
	ID string `json:"id,omitempty"`
	// Name is the name of the namespace, which the record of a named
	// sandbox keeps for people to read.
	Name string `json:"name"`
	// Remote is set for the namespace of a run on a worker that the
	// registry of the host does not hold, so that the host does not take it
	// for a deleted one.
	Remote bool `json:"remote,omitempty"`
}

// NamespaceOf returns the namespace of the sandboxes of the registered
// namespace p.
func NamespaceOf(p namespace.Namespace) Namespace {
	if p.Name == namespace.DefaultName {
		return Namespace{Name: p.Name}
	}
	return Namespace{ID: p.ID, Name: p.Name}
}

// Request asks for the sandbox of a step.
type Request struct {
	Namespace Namespace
	// Run and Attempt name the DAG run that owns a sandbox without a name.
	Run     ir.DAGRunRef
	Attempt string
	// Use is the step, which List shows while it uses the sandbox.
	Use Use
	// Sandbox is the sandbox of the step, with its values resolved. A key
	// that it leaves out of a named sandbox is the one that the sandbox
	// has, and of a sandbox that Dagu makes, or one without a name, the
	// one of Defaults.
	Sandbox ir.Sandbox
	// Defaults are the defaults of the host, as Host.Defaults returns them
	// once for the step, so that its login is the one of the image that
	// Dagu pulls.
	Defaults Defaults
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

// Use is a step that uses a sandbox.
type Use struct {
	// DAG is the name of the DAG of the step.
	DAG string `json:"dag"`
	// Run is the root DAG run of the run of the step.
	Run  ir.DAGRunRef `json:"run"`
	Step string       `json:"step"`
}

// Sandbox is a sandbox that is in use by a step or a shell. It keeps its
// settings until Close.
type Sandbox struct {
	dir   string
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
// step that asks for other
// settings than the sandbox has waits until the sandbox is idle, and later
// steps with its current settings wait behind it. A step of another build
// of dagu than the owner's waits until the sandbox is idle too, and then
// for the owner to end.
func Open(ctx context.Context, host Host, req Request) (*Sandbox, error) {
	return open(ctx, host, req, false)
}

// open opens the sandbox of req, for a shell with shell.
func open(ctx context.Context, host Host, req Request, shell bool) (*Sandbox, error) {
	k, err := newKind(host.Dir)
	if err != nil {
		return nil, err
	}
	if req.Sandbox.Name == "" {
		// Steps of a run share a sandbox without a name when their
		// descriptions are equal once the defaults are filled in.
		d := req.Defaults
		req.Sandbox.Image = cmp.Or(req.Sandbox.Image, d.Image)
		req.Sandbox.CPUs = cmp.Or(req.Sandbox.CPUs, d.CPUs)
		req.Sandbox.Memory = cmp.Or(req.Sandbox.Memory, d.Memory)
		req.Sandbox.Disk = cmp.Or(req.Sandbox.Disk, d.Disk)
	}
	set, err := settingsOf(req.Sandbox, host)
	if err != nil {
		return nil, err
	}
	// A host without the programs of this release fails before it makes a
	// folder or pulls an image, with all that check finds it lacks.
	programs, err := k.verify("")
	if err != nil {
		if check := k.check(); check != nil {
			return nil, check
		}
		return nil, err
	}
	dir, cfg, err := boxOf(ctx, host, req)
	if err != nil {
		return nil, err
	}
	build, err := k.build()
	if err != nil {
		return nil, fmt.Errorf("identify the build of dagu: %w", err)
	}
	cfg.Build = build
	cfg.Configured = host.Configured
	ask := request{Lease: &leaseRequest{
		Build:      build,
		Programs:   programs,
		Settings:   set,
		Login:      req.Login,
		Configured: host.Configured,
		Defaults:   req.Defaults,
		Namespaces: host.Namespaces,
		Use:        req.Use,
		Shell:      shell,
	}}
	// A wait for an owner of another build is no attempt: that owner ends
	// once the sandbox is idle.
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		if err != nil {
			attempts++
			// A person deleted the sandbox meanwhile, and the next attempt
			// makes it anew.
			if err := spawn(ctx, k, dir, cfg); err != nil && !errors.Is(err, errFolderGone) {
				return nil, err
			}
			continue
		}
		box, err := askLease(ctx, conn, ask, req.Log, req.OnMake)
		switch {
		case err == nil:
			box.dir, box.log = dir, req.Log
			return box, nil
		case errors.Is(err, errRetired):
			_, _ = fmt.Fprintln(req.Log, "The sandbox runs with another build of dagu. The step waits until it is idle, and Dagu starts it with this build.")
			if err := awaitOwnerEnd(ctx, dir); err != nil {
				return nil, err
			}
		case errors.Is(err, errGone):
			attempts++
		default:
			return nil, err
		}
	}
	return nil, fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		dir, maxAttempts, filepath.Join(dir, logFile))
}

var (
	// errGone tells Open that the owner ended before it answered.
	errGone = errors.New("the owner ended")
	// errRetired tells Open that the owner runs another build of dagu.
	errRetired = errors.New("the owner retired")
	// errLeaseEnded is the error of a command of a sandbox whose owner
	// ended since Open.
	errLeaseEnded = errors.New("the sandbox stopped since the step began to use it")
	// errClosed is the error of a command that ran when the step closed
	// its sandbox.
	errClosed = errors.New("the step ended its use of the sandbox while the command ran")
)

// askLease sends ask over conn, and waits for the lease. It returns errGone
// when the owner ended before it answered, and errRetired when it runs
// another build of dagu. log and onMake are those of Request.
func askLease(ctx context.Context, conn net.Conn, ask request, log io.Writer, onMake func(image string)) (*Sandbox, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeFrame(conn, ask); err != nil {
		_ = conn.Close()
		return nil, ctxErr(ctx, errGone)
	}
	for {
		var rep reply
		if err := readFrame(conn, &rep); err != nil {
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
	// Excluded are the excluded folders of the command, at their absolute
	// paths, at which the command has folders of the sandbox instead.
	Excluded []string `json:"excluded,omitempty"`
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
	conn, err := dial(s.dir)
	if err != nil {
		return nil, nil, fmt.Errorf("reach the owner of the sandbox: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeFrame(conn, request{Session: &sessionRequest{Lease: s.id, Access: access}}); err != nil {
		_ = conn.Close()
		return nil, nil, ctxErr(ctx, fmt.Errorf("reach the owner of the sandbox: %w", err))
	}
	for {
		var rep reply
		if err := readFrame(conn, &rep); err != nil {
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
		_ = s.lease.SetReadDeadline(time.Now().Add(requestTimeout))
		_, _ = io.Copy(io.Discard, s.lease)
	}
	return s.lease.Close()
}

// EndRun deletes the sandboxes of a DAG run, and waits until they are gone.
// The process that ends the run calls it.
func EndRun(ctx context.Context, host Host, ns Namespace, run ir.DAGRunRef, attempt string) error {
	dir := runPath(host, ns, run, attempt)
	if err := releaseRun(dir); err != nil {
		return err
	}
	// The owner of a sandbox of the run removes it once the run released
	// its lock; one that does not run leaves it here.
	return removeRun(dir, func(box string) (func(), error) {
		return lockWait(ctx, ownerLock(box))
	})
}

// Check returns what host lacks to start a sandbox, and how to add it, or
// nil.
func Check(host Host) error {
	k, err := newKind(host.Dir)
	if err != nil {
		return err
	}
	return k.check()
}

// Unsupported returns a *sandbox.HostError when this dagu never starts a
// sandbox on this host, whatever the host adds: in a container (Spec 117,
// "Hosts"), and on a system or CPU without sandboxes, as on Windows.
// Otherwise it returns nil. Unlike Check, it starts no program and reads no
// file, and only looks for the marks of a container.
func Unsupported() error {
	if upgrade.RunningInContainer() {
		return errInContainer
	}
	return unsupported()
}

// settingsOf returns the settings of sb, and checks them.
func settingsOf(sb ir.Sandbox, host Host) (settings, error) {
	switch {
	case sb.CPUs < 0 || sb.Memory < 0 || sb.Disk < 0:
		return settings{}, fmt.Errorf("the sandbox has negative CPUs, memory, or disk: %d, %d, and %d", sb.CPUs, sb.Memory, sb.Disk)
	case host.Dir == "":
		return settings{}, errors.New("the host has no folder for sandboxes")
	}
	if _, err := networkOf(sb.Network, host.DenyNetwork); err != nil {
		return settings{}, err
	}
	set := settings{Image: sb.Image, Deny: sorted(host.DenyNetwork), CPUs: sb.CPUs, Memory: sb.Memory, Disk: sb.Disk}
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

// networkOf returns what a sandbox with the key network reaches on a host
// that denies deny.
func networkOf(network, deny []string) (sandbox.Network, error) {
	n := sandbox.Network{Open: network == nil}
	for _, entry := range network {
		d, err := sandbox.ParseDestination(entry, sandbox.DefaultPort)
		if err != nil {
			return sandbox.Network{}, fmt.Errorf("the network entry %q: %w", entry, err)
		}
		n.Allow = append(n.Allow, d)
	}
	for _, entry := range deny {
		d, err := sandbox.ParseDestination(entry, 0)
		if err != nil {
			return sandbox.Network{}, fmt.Errorf("the entry %q of sandbox.deny_network: %w", entry, err)
		}
		n.Deny = append(n.Deny, d)
	}
	return n, nil
}

// boxOf returns the folder of the sandbox of req, and the configuration of
// its owner. For a sandbox of a run, it holds the lock of the run.
func boxOf(ctx context.Context, host Host, req Request) (string, ownerConfig, error) {
	cfg := ownerConfig{Host: host.Dir, Images: filepath.Join(host.Dir, imagesDir), Namespace: req.Namespace}
	if req.Sandbox.Name != "" {
		dir, err := namedPath(host, req.Namespace, req.Sandbox.Name)
		cfg.Dir, cfg.Name = dir, req.Sandbox.Name
		return dir, cfg, err
	}
	if req.Run.Name == "" || req.Run.ID == "" || req.Attempt == "" {
		return "", cfg, errors.New("a sandbox without a name needs its DAG run")
	}
	run := runPath(host, req.Namespace, req.Run, req.Attempt)
	if err := holdRun(ctx, host, run, req.Log); err != nil {
		return "", cfg, err
	}
	cfg.Dir = filepath.Join(run, key(req.Sandbox))
	cfg.RunLock = filepath.Join(run, runLockFile)
	return cfg.Dir, cfg, nil
}

// spawn starts the owner of the sandbox in dir unless another process
// started one, and returns once it takes connections. It fails with
// errFolderGone when a person deleted the sandbox meanwhile.
func spawn(ctx context.Context, k kind, dir string, cfg ownerConfig) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	unlock, err := takeStart(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	if conn, err := dial(dir); err == nil {
		return conn.Close()
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, logFile)
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode) //nolint:gosec // in the folder of the sandbox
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
	cmd := k.ownerCmd()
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
		if text != readyLine {
			return ownerFailed(k, fmt.Errorf("%s; see %s", text, logPath))
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ownerFailed returns err, the error of an owner that did not start, with
// what the host lacks to run it.
func ownerFailed(k kind, err error) error {
	return withCheck(k, fmt.Errorf("start the owner of the sandbox: %w", err))
}

// withCheck returns err, which a sandbox or its owner failed with, joined
// with what the host lacks to run them, if anything.
func withCheck(k kind, err error) error {
	if check := k.check(); check != nil {
		return errors.Join(err, check)
	}
	return err
}

// awaitOwnerEnd waits until the owner of the sandbox in dir ended.
func awaitOwnerEnd(ctx context.Context, dir string) error {
	unlock, err := lockWait(ctx, ownerLock(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock()
	return nil
}
