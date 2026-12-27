// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// idleTimeout is how long a sandbox stays idle before its owner stops it. An
// idle sandbox runs nothing, but holds memory, on a Mac all that its steps
// ever used at once, and a start takes about as long as a short step.
var idleTimeout = time.Minute

// measureInterval is how often the owner measures the sandbox while it
// runs, for the deletions for space of other owners.
var measureInterval = 30 * time.Second

// saveDelay is how long a named sandbox stays idle before its owner saves
// it. It is longer than the time between steps that run in a row, also
// with short steps on the host between them, so that they cause no save.
var saveDelay = 30 * time.Second

const (
	// saveTimeout bounds a save; a save of a full disk takes minutes.
	saveTimeout = 30 * time.Minute
	// endedUnsaved is why the kept files of a sandbox may lack changes when
	// it ends before a save, also with its owner.
	endedUnsaved = "the sandbox ended before Dagu saved them"
)

// owner runs one sandbox. One goroutine, the loop, runs each event in turn,
// and owns the fields below events.
type owner struct {
	cfg ownerwire.Config
	// box is the folder of the sandbox, cfg.Dir.
	box   storage.Box
	kind  platform.Kind
	build string
	log   *log.Logger
	// lock is the lock of the owner. The field keeps it while the process
	// lives: the collector would close its file, which releases the lock.
	lock     *flock.Flock
	listener net.Listener

	events chan func()
	ended  chan struct{}
	// cleaned is closed once the cleanup at the start ended.
	cleaned chan struct{}

	// configured holds the settings of the host that the configuration of
	// the latest lease sets, which the wait for a share reads outside the
	// loop.
	configured atomic.Pointer[storage.HostSettings]
	// programs is the stamp of the programs that the latest lease
	// verified.
	programs string
	// slot is the share of the sandbox among those that run on the host,
	// which the owner holds while the sandbox starts or runs, or while a
	// step uses or waits for it. taking cancels the wait for the share
	// takingFor, until the wait ended, and slotWait tells the steps and
	// shells why they wait, once the wait knows.
	slot      *storage.Held
	taking    context.CancelFunc
	takingFor storage.Share
	slotWait  string

	// images is the image store, which the owner reads and deletes from;
	// a pull opens it with the limits of its lease.
	images  *image.Store
	record  *storage.Record
	img     image.Image
	machine platform.Machine
	// streams are the idle session streams of machine.
	streams chan net.Conn
	// excluded are the folders of the host that hold excluded folders of
	// commands, for which the sandbox may keep folders, as Box.SetExcluded
	// records them. Commands wait while forgetting is not nil, until the
	// sandbox forgot those that were gone as it started. forgotten are
	// those that no command used since, which the record drops once a save
	// kept that change.
	excluded   map[string]bool
	forgetting chan struct{}
	forgotten  map[string]bool
	// atLimit is closed once machine began to end at its memory limit,
	// which it does with a save. Leases and commands wait until it ended.
	atLimit chan struct{}
	leases  map[string]*lease
	// queue holds the leases that wait, in the order they came.
	queue []*lease
	// task is what the owner does outside the loop, if anything.
	task    *task
	retired bool
	// exit is the end of the owner once it agreed to end, and nil before.
	exit *exit
	// size is what the size file holds, as the owner last wrote it, or -1.
	size int64
	// unsaved is true while the kept files of the sandbox may lack changes
	// that steps made, which Box.Unsaved tells also after the owner ended.
	unsaved bool
	// idle is the time in which the sandbox is idle, and is nil while it is
	// in use.
	idle *idleTime
	// published is the status that the owner last wrote, or nil.
	published *storage.Status

	// mu guards sessions, which the watch of the sandbox reaches. A session
	// is in it from its request until it ends.
	mu       sync.Mutex
	sessions map[*session]struct{}
}

// task is what the owner does outside the loop, since it can take minutes:
// the pull of the image of a new sandbox, or a start, a save, or a stop of
// the sandbox. One runs at a time, and the loop answers the clients
// meanwhile. Its end is an event of the loop.
type task struct {
	what taskKind
	// machine is the sandbox that a save or a stop acts on. What it does
	// once that sandbox ended waits for the end of the task.
	machine platform.Machine
	// note is what a pull told the leases as it began, for those that come
	// later.
	note string
	// leased is true once a lease began during a save, which may lack what
	// its step changed.
	leased bool
	// dropped, when set, runs instead of the end of the task once the
	// owner ended before it.
	dropped func()
	cancel  context.CancelFunc
	// done is closed once the loop took the end of the task, which it runs
	// before any later event, or once the owner ended.
	done chan struct{}
}

type taskKind int

const (
	pulling taskKind = iota
	starting
	saving
	stopping
)

// exit is the end of the owner that it agreed to. Once no task runs, the
// owner stops the sandbox, or kills it and removes its files, ends, and
// then tells the clients that asked how it went.
type exit struct {
	// remove deletes the files of the sandbox, or is nil for an exit that
	// saves them.
	remove func() error
	// askers are the clients that asked for the stop or the deletion.
	askers []asker
	// unsaved is why the files that the stop keeps may lack changes of
	// steps, as when its save failed, or nil.
	unsaved error
}

// asker is a client that asked for the end of the owner, over conn, and
// whether for a deletion.
type asker struct {
	conn   net.Conn
	delete bool
}

// pull gets the image of a new sandbox, for the lease that makes it with
// the settings want, in the space disk of the host.
type pull struct {
	lease *lease
	want  storage.Settings
	disk  storage.Space
	// again is true for a pull that follows one whose image is gone.
	again bool
}

// start is a start of the sandbox with the settings of record.
type start struct {
	record storage.Record
	// recorded is set once settings.json may hold record: from the start
	// of its write, which follows the start of the sandbox.
	recorded bool
	network  sandbox.Network
	atLimit  chan struct{}
	// note tells what the log of a step needs to know, and ended how the
	// start ended, in the loop.
	note  func(string)
	ended func(error)
}

// idleTime is a time in which the sandbox is idle. Its timers mark it,
// and settle acts on the marks once no task runs.
type idleTime struct {
	// save is nil for a sandbox of a run.
	save, stop *time.Timer
	// saveDue is true from saveDelay until a save starts, and over from
	// idleTimeout.
	saveDue, over bool
}

// end stops the timers of t.
func (t *idleTime) end() {
	if t.save != nil {
		t.save.Stop()
	}
	t.stop.Stop()
}

// lease is the use of the sandbox by a step, from its request until the
// client closes its connection.
type lease struct {
	conn net.Conn
	req  *ownerwire.LeaseRequest
	// ctx is done when the client closed the connection.
	ctx context.Context
	// id is set once the lease is granted.
	id string
	// told is true once the client heard why it waits, and slotTold once
	// it heard why it waits for its share of the limits of the host.
	told, slotTold bool
}

// Serve runs the owner of a sandbox: the hidden mode ownerwire.Command of
// dagu. It reads its configuration from stdin, prints a line to stdout and
// closes it once it takes connections, and returns when the sandbox stopped.
func Serve(stdin io.Reader, stdout io.WriteCloser) error {
	o, err := startOwner(stdin)
	if err != nil {
		_, _ = fmt.Fprintln(stdout, strings.ReplaceAll(err.Error(), "\n", "; "))
		_ = stdout.Close()
		return err
	}
	_, _ = fmt.Fprintln(stdout, ownerwire.ReadyLine)
	if err := stdout.Close(); err != nil {
		return err
	}
	return o.serve()
}

// startOwner reads the configuration of the owner from stdin, and opens
// the owner.
func startOwner(stdin io.Reader) (*owner, error) {
	var cfg ownerwire.Config
	if err := json.NewDecoder(stdin).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("read the configuration of the owner: %w", err)
	}
	k, err := platform.Find(storage.Host{Dir: cfg.Host}.Programs())
	if err != nil {
		return nil, err
	}
	o, err := newOwner(cfg, k)
	if err != nil {
		return nil, err
	}
	if err := o.open(); err != nil {
		return nil, err
	}
	// The log starts anew once the owner that ended last let it go.
	if info, err := os.Stderr.Stat(); err == nil && info.Mode().IsRegular() {
		bounded, err := startLog(os.Stderr, maxLog)
		if err != nil {
			return nil, fmt.Errorf("start the log anew: %w", err)
		}
		o.log.SetOutput(bounded)
	}
	return o, nil
}

func newOwner(cfg ownerwire.Config, k platform.Kind) (*owner, error) {
	build, err := k.Build()
	if err != nil {
		return nil, err
	}
	if build != cfg.Build {
		// Its steps would wait for it to retire, and start it again.
		return nil, fmt.Errorf("the owner runs the build %s of dagu, and the process that started it runs %s: the executable of dagu changed since that process started", build, cfg.Build)
	}
	lim, err := storage.Host{Dir: cfg.Host, Configured: cfg.Configured}.Limits()
	if err != nil {
		return nil, err
	}
	images, err := image.Open(cfg.Images, lim.MaxDisk)
	if err != nil {
		return nil, err
	}
	o := &owner{
		cfg:      cfg,
		box:      storage.Box{Dir: cfg.Dir},
		kind:     k,
		build:    build,
		log:      log.New(os.Stderr, "", log.LstdFlags),
		events:   make(chan func()),
		ended:    make(chan struct{}),
		cleaned:  make(chan struct{}),
		images:   images,
		size:     -1,
		leases:   map[string]*lease{},
		sessions: map[*session]struct{}{},
	}
	o.configured.Store(&cfg.Configured)
	return o, nil
}

// limits returns the limits of the host, with the settings that the
// configuration of the latest lease sets.
func (o *owner) limits() (storage.Limits, error) {
	return storage.Host{Dir: o.cfg.Host, Configured: *o.configured.Load()}.Limits()
}

// open takes the lock of the owner, which an owner that ends may still
// hold, reads the record of the sandbox, which that owner may change until
// it ends, and listens.
func (o *owner) open() error {
	lock, err := o.box.LockOwner()
	if err != nil {
		return err
	}
	o.lock = lock
	if o.record, err = o.box.Record(); err != nil {
		return err
	}
	if o.excluded, err = o.box.Excluded(); err != nil {
		return err
	}
	listener, err := o.box.Listen()
	if err != nil {
		return fmt.Errorf("listen for steps: %w", err)
	}
	o.listener = listener
	return nil
}

// serve runs the loop until the owner ends. The space of the host is
// cleaned up as the owner starts, while steps already use the sandbox, and
// as it ends.
func (o *owner) serve() error {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	if o.cfg.RunLock != "" {
		go o.awaitRunEnd()
	}
	go func() {
		defer close(o.cleaned)
		o.cleanup()
	}()
	defer func() {
		if o.task != nil {
			// Only a pull runs as the owner ends, which removes what it
			// downloaded once canceled.
			o.task.cancel()
			<-o.task.done
		}
		<-o.cleaned
		o.cleanup()
	}()
	go func() {
		for {
			conn, err := o.listener.Accept()
			if err != nil {
				return
			}
			go o.handle(conn)
		}
	}()
	measure := time.NewTicker(measureInterval)
	defer measure.Stop()
	// An owner that nobody asks for ends after a while too.
	o.settle()
	o.publish()
	for {
		select {
		case event := <-o.events:
			event()
		case <-measure.C:
			if o.running() {
				o.measure()
			}
		case <-term:
			o.terminate()
		case <-o.ended:
			return nil
		}
		select {
		case <-o.ended:
			return nil
		default:
			o.settle()
			o.publish()
		}
	}
}

// do runs event in the loop, and reports false if the owner ended
// instead.
func (o *owner) do(event func()) bool {
	select {
	case o.events <- event:
		return true
	case <-o.ended:
		return false
	}
}

// handle reads the request of a client.
func (o *owner) handle(conn net.Conn) {
	var req ownerwire.Request
	_ = conn.SetReadDeadline(time.Now().Add(ownerwire.RequestTimeout))
	err := ownerwire.ReadFrame(conn, &req)
	_ = conn.SetReadDeadline(time.Time{})
	switch {
	case err != nil:
		_ = conn.Close()
	case req.Lease != nil:
		o.serveLease(conn, req.Lease)
	case req.Session != nil:
		if !o.do(func() { o.startSession(conn, req.Session) }) {
			_ = conn.Close()
		}
	case req.Stop != nil:
		if !o.do(func() { o.stopFor(conn, req.Stop) }) {
			_ = conn.Close()
		}
	default:
		_ = conn.Close()
	}
}

// serveLease queues a lease, which lasts until the client closes its
// connection, or its side of it. The owner closes the connection once it
// released the lease.
func (o *owner) serveLease(conn net.Conn, req *ownerwire.LeaseRequest) {
	ctx, cancel := context.WithCancel(context.Background())
	l := &lease{conn: conn, req: req, ctx: ctx}
	if !o.do(func() { o.enqueue(l) }) {
		// The client asks again, and starts an owner.
		cancel()
		_ = conn.Close()
		return
	}
	_, _ = io.Copy(io.Discard, conn)
	cancel()
	o.do(func() { o.release(l) })
}

func (o *owner) enqueue(l *lease) {
	if l.req.Build != o.build || o.retired {
		// A dagu of another build stops this owner once the sandbox is
		// idle, and starts its own.
		o.retired = true
		o.reply(l, ownerwire.Reply{Retired: true})
		_ = l.conn.Close()
		return
	}
	o.configured.Store(&l.req.Configured)
	o.programs = l.req.Programs
	o.queue = append(o.queue, l)
	if text := o.waitNote(l); text != "" {
		o.note(l, text)
	}
	o.advance()
}

// waitNote returns what the lease l hears as it comes while the owner ends,
// stops the sandbox, or pulls its image, or "".
func (o *owner) waitNote(l *lease) string {
	switch {
	case o.exit != nil && o.exit.remove != nil:
		return fmt.Sprintf("Dagu deletes the sandbox. The %s waits until that is done, and then makes it anew.", user(l))
	case o.exit != nil, o.task != nil && o.task.what == stopping:
		return fmt.Sprintf("The sandbox saves its files and stops. The %s waits until that is done.", user(l))
	case o.task != nil && o.task.what == pulling:
		return o.task.note
	}
	return ""
}

// advance grants the leases in the queue in their order. A lease with
// other settings than the sandbox waits until the sandbox is idle, and
// those after it wait too. Every lease waits while the owner ends, while a
// task other than a save runs, while the sandbox ends at its memory limit,
// and while it waits for its share of the limits of the host.
func (o *owner) advance() {
	if o.exit != nil || o.ending() || (o.task != nil && o.task.what != saving) {
		return
	}
	for len(o.queue) > 0 {
		l := o.queue[0]
		if l.ctx.Err() != nil {
			o.queue = o.queue[1:]
			continue
		}
		lim, err := o.limitsOf(l)
		if err != nil {
			o.refuse(l, err)
			continue
		}
		want, err := o.wanted(l)
		if err != nil {
			o.refuse(l, err)
			continue
		}
		// A lease of a sandbox that alone is over a limit is refused before
		// the owner makes, stops, or starts anything, also while the
		// sandbox runs from before a lower limit.
		if err := lim.Admit(want.CPUs, want.Memory); err != nil {
			o.refuse(l, err)
			continue
		}
		if o.record == nil {
			disk, err := o.spaceFor(l, lim)
			if err != nil {
				o.refuse(l, err)
				continue
			}
			o.reply(l, ownerwire.Reply{Making: want.Image})
			// The sandbox is made, and this continues, once the pull ends.
			o.startPull(&pull{lease: l, want: want, disk: disk})
			return
		}
		other := o.record.Settings != nil && !o.record.Settings.Equal(want)
		if other && len(o.leases) > 0 {
			o.tellWaiting(l)
			return
		}
		if other && o.running() {
			// The sandbox restarts with want once the stop ends; a save
			// that runs ends first.
			if o.task == nil {
				o.beginStop()
			}
			return
		}
		if !o.running() {
			// A save of a sandbox that ended tells first what it kept.
			if o.task != nil {
				return
			}
			if !o.placed(want) {
				o.tellSlotWait()
				return
			}
			if other {
				o.note(l, restartNote(l))
			}
			err := o.beginStart(want, func(text string) { o.note(l, text) }, func(err error) {
				// A lease that waits as the owner ends asks the next owner.
				if err != nil && o.exit == nil {
					o.refuse(l, err)
				}
			})
			if err != nil {
				o.refuse(l, err)
				continue
			}
			return
		}
		l.id = rand.Text()
		o.leases[l.id] = l
		o.markUsed()
		o.changing()
		o.reply(l, ownerwire.Reply{Ready: &ownerwire.Ready{Lease: l.id, Env: o.img.Env, Image: o.record.Image, Digest: o.record.Digest}})
		o.queue = o.queue[1:]
	}
}

// limitsOf returns the limits of the host, with the settings that the
// configuration of the lease l sets.
func (o *owner) limitsOf(l *lease) (storage.Limits, error) {
	return storage.Host{Dir: o.cfg.Host, Configured: l.req.Configured}.Limits()
}

// wanted returns the settings that the lease l asks of the sandbox. A
// sandbox keeps the image that it was made from: a lease without an image
// takes it, and one with another image is refused. A size that the lease
// leaves out is the one with which the sandbox started last, or the default
// of the lease for a sandbox that never started. A shell takes the
// settings with which the sandbox started last, but sandbox.deny_network of
// the host, which binds every sandbox.
func (o *owner) wanted(l *lease) (storage.Settings, error) {
	want := l.req.Settings
	d := l.req.Defaults
	sizes := storage.Settings{CPUs: d.CPUs, Memory: d.Memory, Disk: d.Disk}
	switch {
	case o.record == nil:
		want.Image = cmp.Or(want.Image, d.Image)
	case want.Image != "" && want.Image != o.record.Image:
		return storage.Settings{}, o.otherImage(l, want.Image)
	case l.req.Shell && o.record.Settings != nil:
		deny := want.Deny
		want = *o.record.Settings
		want.Deny = deny
	default:
		want.Image = o.record.Image
	}
	if o.record != nil && o.record.Settings != nil {
		sizes = *o.record.Settings
	}
	return want.WithSizes(sizes), nil
}

// otherImage is the error of the lease l of the image want, which the
// sandbox was not made from. It names the command that deletes the sandbox.
func (o *owner) otherImage(l *lease, want string) error {
	rm := storage.RmCommand(o.cfg.Namespace, l.req.Namespaces) + " " + o.cfg.Name
	return fmt.Errorf("the sandbox %s was made from the image %s, not %s. Dagu does not replace a sandbox for another image; %q deletes it, and the next step makes it from its own image",
		o.cfg.Name, o.record.Image, want, rm)
}

// tellWaiting tells the lease l, and those behind it in the queue, why they
// wait, once each: l waits until the sandbox is idle, to restart it with
// other settings.
func (o *owner) tellWaiting(l *lease) {
	for _, q := range o.queue {
		switch {
		case q.told:
		case q == l:
			o.note(q, fmt.Sprintf("The sandbox is in use with other settings. The %s waits until it is idle.", user(q)))
		default:
			o.note(q, fmt.Sprintf("A %s before this one waits until the sandbox is idle, to restart it with other settings. The %s waits for its turn.", user(l), user(q)))
		}
		q.told = true
	}
}

// user names what the lease l is for: a step or a shell.
func user(l *lease) string {
	if l.req.Shell {
		return "shell"
	}
	return "step"
}

// restartNote is what the lease l hears as the sandbox starts with its
// settings, which differ from those of the last start.
func restartNote(l *lease) string {
	with := "the settings of this step"
	if l.req.Shell {
		// A shell changes nothing but what the host denies.
		with = "the sandbox.deny_network that this host has now"
	}
	return fmt.Sprintf("Dagu restarts the sandbox with %s, and keeps its files.", with)
}

// spaceFor returns the space of the host under lim, the limits of l.
func (o *owner) spaceFor(l *lease, lim storage.Limits) (storage.Space, error) {
	images, err := image.Open(o.cfg.Images, lim.MaxDisk)
	if err != nil {
		return storage.Space{}, err
	}
	return storage.Space{Host: o.cfg.Host, Images: images, Limits: lim, Namespace: o.cfg.Namespace, Namespaces: l.req.Namespaces}, nil
}

// begin runs work as the task t outside the loop, with a context that ends
// with parent, or once t is canceled. What work returns runs in the loop
// once work returned, or t.dropped runs, if set, when the owner ended
// first.
func (o *owner) begin(parent context.Context, t *task, work func(ctx context.Context) func()) {
	ctx, cancel := context.WithCancel(parent)
	t.cancel, t.done = cancel, make(chan struct{})
	o.task = t
	go func() {
		defer close(t.done)
		defer cancel()
		end := work(ctx)
		if !o.do(func() {
			o.task = nil
			end()
		}) && t.dropped != nil {
			t.dropped()
		}
	}()
}

// startPull starts the pull p, which pullEnded follows.
func (o *owner) startPull(p *pull) {
	t := &task{what: pulling}
	o.begin(p.lease.ctx, t, func(ctx context.Context) func() {
		img, endTurn, err := o.pullImage(ctx, t, p)
		if err == nil {
			// An owner that ended makes no sandbox of the image.
			t.dropped = func() { o.endTurn(endTurn) }
		}
		return func() { o.pullEnded(p, img, endTurn, err) }
	})
}

// pullImage gets the image of p for the task t, and makes space for it
// once its download has its turn. It tells each lease that waits how far it
// is. It returns the error of the space check as it is: no pull failed.
func (o *owner) pullImage(ctx context.Context, t *task, p *pull) (_ image.Image, endTurn func() error, _ error) {
	ref := p.want.Image
	var roomErr error
	img, endTurn, err := p.disk.Images.Get(ctx, ref, image.PullOptions{
		Login: p.lease.req.Login,
		// Before an image is added, the space in use goes below max_disk,
		// with the images that the downloads before it added. The files of
		// this sandbox count no more: they go once the image is there.
		Room: func(ctx context.Context) error {
			roomErr = storage.WithDiskLock(ctx, o.cfg.Host, func() error {
				u, err := p.disk.Usage(o.box)
				if err != nil {
					return err
				}
				return p.disk.Fit(ctx, u, "")
			})
			return roomErr
		},
		OnPull: func(i image.Pull) {
			text := fmt.Sprintf("Dagu pulls %s (%s, %s).", i.Reference, i.Digest, sandbox.FormatSize(i.Size))
			if i.Waits {
				text = "Dagu downloads an image for another sandbox on this host, one image at a time. Dagu waits until that is done."
			}
			o.do(func() {
				t.note = text
				o.noteAll(text)
			})
		},
		OnProgress: func(text string) { o.do(func() { o.noteAll(text) }) },
	})
	switch {
	case roomErr != nil:
		return image.Image{}, nil, roomErr
	case err != nil:
		return image.Image{}, nil, fmt.Errorf("get the image %s: %w", ref, err)
	}
	return img, endTurn, nil
}

// pullEnded makes the sandbox of p from img, unless the pull failed with
// err, and grants the leases that waited. The turn of a download that
// brought img ends once the record of the sandbox names img: the space
// check of the next download deletes images that no sandbox needs. As the
// owner ends, it makes nothing: the leases ask the next owner.
func (o *owner) pullEnded(p *pull, img image.Image, endTurn func() error, err error) {
	if o.exit != nil {
		if err == nil {
			o.endTurn(endTurn)
		}
		return
	}
	if err == nil {
		err = o.makeFrom(p, img)
		o.endTurn(endTurn)
		if errors.Is(err, fs.ErrNotExist) && !p.again {
			// An image that the store had can go before makeFrom has the
			// lock, for its age or for space. One that was just pulled
			// can go only for the space of a build of an agent CLI, or of
			// a sandbox made from a stored image, as those take no turn.
			o.startPull(&pull{lease: p.lease, want: p.want, disk: p.disk, again: true})
			return
		}
	}
	if err != nil {
		o.refuse(p.lease, err)
	}
	o.advance()
}

// endTurn ends the turn of a download by end, and logs a failure, which
// changes nothing for the sandbox.
func (o *owner) endTurn(end func() error) {
	if err := end(); err != nil {
		o.log.Printf("end the turn to download an image: %v", err)
	}
}

// makeFrom makes the sandbox of p from the image img.
func (o *owner) makeFrom(p *pull, img image.Image) error {
	ctx := p.lease.ctx
	return storage.WithDiskLock(ctx, o.cfg.Host, func() error {
		if err := p.disk.Images.Touch(img.Digest); err != nil {
			return err
		}
		// The new sandbox takes nothing of one that the folder held before.
		if err := o.box.RemoveFiles(); err != nil {
			return err
		}
		o.unsaved = false
		u, err := p.disk.Usage(storage.Box{})
		if err == nil {
			err = p.disk.Fit(ctx, u, img.Digest)
		}
		if err == nil {
			return o.recordFrom(p.lease, p.want, img)
		}
		if u != nil && u.Needs(img.Digest) == 0 {
			// No sandbox needs the image that does not fit.
			err = errors.Join(err, p.disk.Images.Delete(ctx, img.Digest))
		}
		return err
	})
}

// recordFrom records that the image img makes the files of the sandbox for
// l, which asks for the image of want. The first start records settings.
func (o *owner) recordFrom(l *lease, want storage.Settings, img image.Image) error {
	r := storage.Record{Image: want.Image, Digest: img.Digest}
	if err := o.writeRecord(&r); err != nil {
		return err
	}
	o.record, o.img = &r, img
	o.note(l, fmt.Sprintf("Dagu makes the sandbox from %s (%s).", want.Image, img.Digest))
	return nil
}

// writeRecord writes r, with the namespace of the sandbox, to settings.json.
// It reads only the configuration of the owner, so a start writes it
// outside the loop.
func (o *owner) writeRecord(r *storage.Record) error {
	r.Namespace, r.RemoteNamespace = o.cfg.Namespace.Name, o.cfg.Namespace.Remote
	return o.box.SetRecord(r)
}

// running reports whether the sandbox runs. One that ended is forgotten,
// unless a task acts on it: the event that tells so waits behind this one.
func (o *owner) running() bool {
	if o.machine == nil {
		return false
	}
	select {
	case <-o.machine.Done():
		o.machineEnded(o.machine)
		return false
	default:
		return true
	}
}

// imageOf returns the image of the sandbox.
func (o *owner) imageOf() (image.Image, error) {
	if o.img.Digest != o.record.Digest {
		img, err := o.images.Image(o.record.Digest)
		if err != nil {
			return image.Image{}, fmt.Errorf("the image of the sandbox, %s: %w", o.record.Image, err)
		}
		o.img = img
	}
	return o.img, nil
}

// beginStart starts the sandbox with the settings want outside the loop,
// once the owner holds its share for it. note tells what the log of a step
// needs to know, and ended how the start ended. It returns the error of a
// start that cannot begin.
func (o *owner) beginStart(want storage.Settings, note func(string), ended func(error)) error {
	img, err := o.imageOf()
	if err != nil {
		return err
	}
	network, err := sandbox.NetworkOf(want.Network, want.Deny)
	if err != nil {
		return err
	}
	s := &start{record: *o.record, network: network, atLimit: make(chan struct{}), note: note, ended: ended}
	s.record.Settings = &want
	cfg := platform.Config{
		Dir:      o.box.Files(),
		RootFS:   img.RootFS,
		CPUs:     want.CPUs,
		Memory:   want.Memory,
		Disk:     want.Disk,
		Log:      o.log.Writer(),
		Programs: o.programs,
		Started: func() error {
			// A write that fails can have replaced the file, as when the
			// sync of its folder fails.
			s.recorded = true
			if err := o.writeRecord(&s.record); err != nil {
				return fmt.Errorf("record the settings of the sandbox: %w", err)
			}
			return nil
		},
		OnLimit: func(l platform.Limit) {
			if l.Ended {
				close(s.atLimit)
			}
			o.onLimit(l)
		},
	}
	o.begin(context.Background(), &task{what: starting}, func(ctx context.Context) func() {
		m, err := o.kind.Start(ctx, cfg)
		return func() { o.startEnded(s, m, err) }
	})
	return nil
}

// startEnded keeps the sandbox m of the start s, unless the start failed
// with err, and grants the leases that waited. A start that failed once it
// began to record its settings, as when a grown disk did not take the
// place of the old one, records those of the last start again, which the
// owner keeps either way: the sandbox has the files of that start.
func (o *owner) startEnded(s *start, m platform.Machine, err error) {
	if err != nil {
		if s.recorded {
			if rerr := o.writeRecord(o.record); rerr != nil {
				err = errors.Join(err, fmt.Errorf("record the settings of the last start again: %w", rerr))
			}
		}
		s.ended(platform.WithCheck(o.kind, fmt.Errorf("start the sandbox: %w", err)))
		o.advance()
		return
	}
	if s.recorded {
		o.record = &s.record
	}
	if err := m.Discarded(); err != nil {
		s.note(fmt.Sprintf("Dagu discarded the kept files of the sandbox and made it anew from its image: %v", err))
	}
	why, err := o.box.Unsaved()
	switch {
	case err == nil && m.Restored():
		s.note(fmt.Sprintf("The sandbox has the files that it kept, which may lack changes that steps made to them: %s", why))
	case err == nil:
		s.note(fmt.Sprintf("The sandbox has the files of its image, and may lack changes that steps made to them since: %s", why))
	case !errors.Is(err, fs.ErrNotExist):
		o.log.Printf("read what the kept files of the sandbox lack: %v", err)
	}
	// The record now tells of the steps to come: the lease that the sandbox
	// starts for may change its files.
	o.recordUnsaved(endedUnsaved)
	o.machine, o.atLimit = m, s.atLimit
	o.streams = make(chan net.Conn, 4)
	go o.acceptStreams(m, o.streams, egress.New(s.network))
	o.forgetRemoved(m)
	go func() {
		<-m.Done()
		o.do(func() {
			o.machineEnded(m)
			// The leases that waited for the end start the sandbox again.
			o.advance()
		})
	}()
	s.ended(nil)
	o.advance()
}

// ending reports whether the sandbox began to end at its memory limit, and
// has not ended yet.
func (o *owner) ending() bool {
	if o.machine == nil {
		return false
	}
	select {
	case <-o.machine.Done():
		return false
	default:
	}
	select {
	case <-o.atLimit:
		return true
	default:
		return false
	}
}

// machineEnded records how m ended by itself, unless the owner forgot it
// already. A save or a stop of m that runs records it as it ends.
func (o *owner) machineEnded(m platform.Machine) {
	if o.machine != m || (o.task != nil && o.task.machine == m) {
		return
	}
	o.forget()
	if err := m.Err(); err == nil {
		// A save ended it, which kept every change.
		o.saved(nil)
	} else {
		o.log.Print(err)
		if o.unsaved {
			o.recordUnsaved(err.Error())
			if o.exit != nil {
				// The stop that the owner agreed to fails with it: nothing
				// saves the changes now.
				o.exit.unsaved = err
			}
		}
	}
	o.measure()
}

// forget drops the sandbox, which ended.
func (o *owner) forget() {
	o.machine, o.streams, o.atLimit = nil, nil, nil
}

// beginStop saves and stops the sandbox outside the loop. A save that
// fails stops the sandbox too, and is recorded for the step that starts it
// next. The leases that wait hear why, unless they heard as the owner
// agreed to end.
func (o *owner) beginStop() {
	m := o.machine
	o.begin(context.Background(), &task{what: stopping, machine: m}, func(ctx context.Context) func() {
		ctx, cancel := context.WithTimeout(ctx, saveTimeout)
		defer cancel()
		err := m.Stop(ctx)
		return func() { o.stopEnded(err) }
	})
	if o.exit == nil {
		for _, l := range o.queue {
			o.note(l, o.waitNote(l))
		}
	}
}

// stopEnded records how the stop ended, which saved every change unless
// err.
func (o *owner) stopEnded(err error) {
	o.forget()
	o.saved(err)
	o.measure()
	if o.exit != nil {
		o.exit.unsaved = err
	}
	o.advance()
}

// kill ends the sandbox without a save, and cancels the task, for what
// deletes the files of the sandbox. A task ends soon after.
func (o *owner) kill() {
	if o.task != nil {
		o.task.cancel()
	}
	if o.machine != nil {
		o.machine.Kill()
		o.machineEnded(o.machine)
	}
}

// changing records that a step may change the files of the sandbox.
func (o *owner) changing() {
	if o.task != nil && o.task.what == saving {
		o.task.leased = true
	}
	if !o.unsaved {
		o.recordUnsaved(endedUnsaved)
	}
}

// beginSave saves the files of the sandbox outside the loop, if the kept
// files may lack changes of steps.
func (o *owner) beginSave() {
	if o.machine == nil || !o.unsaved {
		return
	}
	m, t := o.machine, &task{what: saving, machine: o.machine}
	o.begin(context.Background(), t, func(ctx context.Context) func() {
		ctx, cancel := context.WithTimeout(ctx, saveTimeout)
		defer cancel()
		err := m.Save(ctx)
		return func() { o.saveEnded(t, err) }
	})
}

// saveEnded records how the save t ended, and then how its sandbox ended,
// if it did meanwhile.
func (o *owner) saveEnded(t *task, err error) {
	if err == nil && t.leased {
		// The kept files are those of the save, which may lack what the
		// steps that began during it changed.
		o.recordUnsaved(endedUnsaved)
	} else {
		o.saved(err)
	}
	o.measure()
	select {
	case <-t.machine.Done():
		o.machineEnded(t.machine)
	default:
	}
	o.advance()
}

// saved records how a save of the sandbox ended, which kept every change
// of the steps unless err.
func (o *owner) saved(err error) {
	if err != nil {
		o.log.Print(err)
		if o.unsaved {
			o.recordUnsaved(err.Error())
		}
		return
	}
	o.unsaved = false
	if err := o.box.ClearUnsaved(); err != nil {
		o.log.Printf("remove the record of what the kept files of the sandbox lack: %v", err)
	}
	o.dropForgotten()
}

// recordUnsaved records why the kept files of the sandbox may lack changes
// that steps made, in its folder, for the step that starts it next, also
// in another owner.
func (o *owner) recordUnsaved(why string) {
	o.unsaved = true
	if err := o.box.SetUnsaved(why); err != nil {
		o.log.Printf("record what the kept files of the sandbox lack: %v", err)
	}
}

func (o *owner) refuse(l *lease, err error) {
	o.reply(l, ownerwire.Reply{Error: err.Error()})
	_ = l.conn.Close()
	o.queue = slices.DeleteFunc(o.queue, func(q *lease) bool { return q == l })
}

func (o *owner) note(l *lease, text string) {
	o.reply(l, ownerwire.Reply{Note: text})
}

// noteAll tells text to each lease that waits.
func (o *owner) noteAll(text string) {
	for _, l := range o.queue {
		o.note(l, text)
	}
}

// reply sends rep to the client of l. A client that is gone ends its lease
// by itself.
func (o *owner) reply(l *lease, rep ownerwire.Reply) {
	_ = l.conn.SetWriteDeadline(time.Now().Add(ownerwire.RequestTimeout))
	_ = ownerwire.WriteFrame(l.conn, rep)
}

// release ends a lease whose client closed its connection, and closes the
// connection before it starts the sandbox for a lease that waits, so that
// the client does not wait for that.
func (o *owner) release(l *lease) {
	_ = l.conn.Close()
	if i := slices.Index(o.queue, l); i >= 0 {
		o.queue = slices.Delete(o.queue, i, i+1)
		if i == 0 {
			o.advance()
		}
		return
	}
	if l.id == "" {
		return
	}
	delete(o.leases, l.id)
	o.markUsed()
	o.mu.Lock()
	for s := range o.sessions {
		if s.lease == l.id {
			// Init ends the command once its stream closes.
			_ = s.conn.Close()
		}
	}
	o.mu.Unlock()
	if len(o.leases) == 0 {
		o.advance()
	}
}

// settle runs after each event. A named sandbox that stays idle for
// saveDelay is saved. A sandbox that stays idle for idleTimeout stops, as a
// retired one does once idle, and the owner ends. A task that runs delays
// both, and so does the end of the sandbox at its memory limit, which saves
// the sandbox already. Once the owner agreed to end, it goes on with that.
func (o *owner) settle() {
	o.settleSlot()
	if o.exit != nil {
		o.proceedExit()
		return
	}
	if o.inUse() {
		if o.idle != nil {
			o.idle.end()
			o.idle = nil
		}
		return
	}
	if o.idle == nil {
		o.idle = o.startIdle()
	}
	switch {
	case o.task != nil || o.ending():
		// What is due follows the end of the task, or of the sandbox.
	case o.retired || o.idle.over:
		o.beginExit(&exit{})
		o.proceedExit()
	case o.idle.saveDue:
		o.idle.saveDue = false
		o.beginSave()
	}
}

// startIdle starts a time in which the sandbox is idle.
func (o *owner) startIdle() *idleTime {
	idle := &idleTime{}
	// A timer that fires after its idle time ended marks an idle time that
	// settle no longer reads.
	after := func(d time.Duration, mark func()) *time.Timer {
		return time.AfterFunc(d, func() { o.do(mark) })
	}
	// A sandbox of a run is saved only when it stops while the run goes
	// on: the end of the run deletes it.
	if o.cfg.RunLock == "" {
		idle.save = after(saveDelay, func() { idle.saveDue = true })
	}
	idle.stop = after(idleTimeout, func() { idle.over = true })
	return idle
}

// beginExit makes e the end of the owner, and tells the leases that wait
// why.
func (o *owner) beginExit(e *exit) {
	o.exit = e
	for _, l := range o.queue {
		o.note(l, o.waitNote(l))
	}
}

// proceedExit goes on with the end of the owner once no task runs: it
// stops the sandbox, or kills it and removes its files, ends the owner,
// and then tells the clients that asked how it went. The owner takes no
// connection once a client hears it, so that the client knows any owner
// that it reaches then to be new.
func (o *owner) proceedExit() {
	if o.task != nil {
		return
	}
	e := o.exit
	if o.running() {
		if e.remove == nil {
			o.beginStop()
			return
		}
		o.kill()
	}
	var err error
	if e.remove != nil {
		err = e.remove()
	}
	o.end(err)
	rep := ownerwire.Reply{Stopped: &ownerwire.Stopped{}}
	switch {
	case err != nil:
		rep = ownerwire.Reply{Error: err.Error()}
	case e.remove == nil && e.unsaved != nil:
		rep = ownerwire.Reply{Error: fmt.Sprintf("the sandbox stopped, but Dagu could not save its files, which may lack the changes of steps since the last save: %v", e.unsaved)}
	}
	for _, a := range e.askers {
		told := rep
		if err == nil && e.remove != nil && !a.delete {
			// A deletion took the place of the stop: the sandbox is gone.
			told = ownerwire.Reply{Stopped: &ownerwire.Stopped{Missing: true}}
		}
		_ = a.conn.SetWriteDeadline(time.Now().Add(ownerwire.RequestTimeout))
		_ = ownerwire.WriteFrame(a.conn, told)
		_ = a.conn.Close()
	}
}

// terminate saves and stops the sandbox, and ends the owner, on SIGTERM.
// A pull or a start ends at once. Commands that run end with the sandbox:
// a wait for them could outlast the time before a SIGKILL follows, which
// loses the save. A SIGTERM that reaches runsc too, as at a shutdown of
// the host, can end the sandbox before the save; the next step then hears
// what its files may lack.
func (o *owner) terminate() {
	if o.exit == nil {
		o.beginExit(&exit{})
	}
	if o.task != nil && (o.task.what == pulling || o.task.what == starting) {
		o.task.cancel()
	}
}

// stopFor agrees to stop the sandbox, and with req.Delete to delete its
// files, unless a step or a shell uses it or waits for it, also as the
// owner ends. It stops nothing for a client that left before it heard that
// the owner agreed: a step that waits for its share of the limits of the
// host may have asked another sandbox meanwhile. Once the
// owner agreed, it ends whatever the client does, and tells the client how
// that went; a step that asks meanwhile waits, and starts another owner. A
// stop or a deletion that comes as the owner ends joins that end, and a
// deletion then kills the sandbox rather than save it. A stop finds no
// sandbox once the owner deletes it.
func (o *owner) stopFor(conn net.Conn, req *ownerwire.StopRequest) {
	answer := func(rep ownerwire.Reply) error {
		_ = conn.SetWriteDeadline(time.Now().Add(ownerwire.RequestTimeout))
		return ownerwire.WriteFrame(conn, rep)
	}
	deleting := o.exit != nil && o.exit.remove != nil
	if !req.Delete && deleting {
		_ = answer(ownerwire.Reply{Stopped: &ownerwire.Stopped{Missing: true}})
		_ = conn.Close()
		return
	}
	if users := o.users(); users != "" {
		_ = answer(ownerwire.Reply{Stopped: &ownerwire.Stopped{InUse: users}})
		_ = conn.Close()
		return
	}
	if o.record == nil {
		// The folder holds no sandbox, and the owner ends before the client
		// hears so, which then finds no owner.
		o.end(nil)
		_ = answer(ownerwire.Reply{Stopped: &ownerwire.Stopped{Missing: true}})
		_ = conn.Close()
		return
	}
	if answer(ownerwire.Reply{Stopping: true}) != nil {
		_ = conn.Close()
		return
	}
	switch {
	case req.Delete && !deleting:
		o.removeWith(func() error {
			if err := o.box.RemoveFiles(); err != nil {
				return fmt.Errorf("delete the files of the sandbox: %w", err)
			}
			return nil
		})
	case o.exit == nil:
		o.beginExit(&exit{})
	}
	o.exit.askers = append(o.exit.askers, asker{conn: conn, delete: req.Delete})
}

// removeWith makes the end of the owner, which begins unless it began,
// kill the sandbox and delete it with remove, rather than save it.
func (o *owner) removeWith(remove func() error) {
	if o.exit == nil {
		o.beginExit(&exit{remove: remove})
	} else {
		o.exit.remove = remove
	}
	o.kill()
}

// users tells what uses the sandbox and what waits for it, or is empty
// when nothing does.
func (o *owner) users() string {
	var steps, shells, waitingSteps, waitingShells int
	for _, l := range o.leases {
		if l.req.Shell {
			shells++
		} else {
			steps++
		}
	}
	for _, l := range o.queue {
		switch {
		case l.ctx.Err() != nil:
		case l.req.Shell:
			waitingShells++
		default:
			waitingSteps++
		}
	}
	var parts []string
	for _, c := range []struct {
		n             int
		one, multiple string
	}{
		{steps, "1 step runs in it", "%d steps run in it"},
		{shells, "1 shell is open in it", "%d shells are open in it"},
		{waitingSteps, "1 step waits for it", "%d steps wait for it"},
		{waitingShells, "1 shell waits for it", "%d shells wait for it"},
	} {
		switch {
		case c.n == 1:
			parts = append(parts, c.one)
		case c.n > 1:
			parts = append(parts, fmt.Sprintf(c.multiple, c.n))
		}
	}
	return strings.Join(parts, ", ")
}

// state tells whether the sandbox runs, stops, or is stopped. It stops
// from the moment the owner agreed to end, also while it still starts.
func (o *owner) state() storage.State {
	switch {
	case o.exit != nil, o.ending(), o.task != nil && o.task.what == stopping:
		return storage.StateStopping
	case o.machine == nil:
		return storage.StateStopped
	}
	return storage.StateRunning
}

// publish writes the status of a named sandbox, for storage.List, when it
// changed, until the owner ended.
func (o *owner) publish() {
	if o.cfg.Name == "" {
		return
	}
	select {
	case <-o.ended:
		return
	default:
	}
	s := &storage.Status{State: o.state(), Waiting: len(o.queue)}
	for _, l := range o.leases {
		if l.req.Shell {
			s.Shells++
		} else {
			s.Uses = append(s.Uses, l.req.Use)
		}
	}
	slices.SortFunc(s.Uses, func(a, b storage.Use) int {
		return cmp.Or(cmp.Compare(a.DAG, b.DAG), cmp.Compare(a.Run.Name, b.Run.Name),
			cmp.Compare(a.Run.ID, b.Run.ID), cmp.Compare(a.Step, b.Step))
	})
	if reflect.DeepEqual(s, o.published) {
		return
	}
	if err := o.box.SetStatus(*s); err != nil {
		o.log.Printf("record the state of the sandbox: %v", err)
		return
	}
	o.published = s
}

// end ends the owner, after err, which the log gets.
func (o *owner) end(err error) {
	if err != nil {
		o.log.Print(err)
	}
	_ = o.listener.Close()
	if err := o.box.ClearStatus(); err != nil {
		o.log.Printf("remove the state of the sandbox: %v", err)
	}
	for _, l := range o.leases {
		_ = l.conn.Close()
	}
	for _, l := range o.queue {
		_ = l.conn.Close()
	}
	o.dropSlot()
	close(o.ended)
}

// cleanup deletes the named sandboxes that keep_unused allows no longer,
// and the images and builds of agent CLIs that no sandbox used for
// cacheExpiry, and sweeps the list of the folders that sandboxes shared.
func (o *owner) cleanup() {
	lim, err := o.limits()
	if err == nil {
		disk := storage.Space{Host: o.cfg.Host, Images: o.images, Limits: lim}
		err = storage.WithDiskLock(context.Background(), o.cfg.Host, func() error { return disk.Cleanup(context.Background()) })
	}
	if err != nil {
		o.log.Printf("clean up the space of the host: %v", err)
	}
	if _, err := sandbox.NewFolders(o.cfg.Host).Sweep(); err != nil {
		o.log.Printf("sweep the list of shared folders: %v", err)
	}
}

// awaitRunEnd waits until the DAG run that owns the sandbox ended, and then
// deletes the sandbox at once: the owner kills it, also during a save or a
// stop, and ends.
func (o *owner) awaitRunEnd() {
	lock, err := storage.AwaitRunEnd(o.cfg.RunLock)
	if err != nil {
		o.log.Printf("wait for the end of the run: %v", err)
		return
	}
	// Nothing else removes the folder of the run until the owner ended.
	defer runtime.KeepAlive(lock)
	o.do(func() { o.removeWith(o.box.RemoveWithRun) })
	<-o.ended
}
