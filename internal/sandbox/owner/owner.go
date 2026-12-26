// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"bytes"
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
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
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
	// requestTimeout bounds the wait for the request of a client.
	requestTimeout = 10 * time.Second
	// saveTimeout bounds a save; a save of a full disk takes minutes.
	saveTimeout = 30 * time.Minute
	// endedUnsaved is why the kept files of a sandbox may lack changes when
	// it ends before a save, also with its owner.
	endedUnsaved = "the sandbox ended before Dagu saved them"
)

// defaultImage is the image of a sandbox that Dagu makes for a step or a
// shell without an image (Spec 117, "Which Sandbox a Step Uses").
var defaultImage = sandbox.DefaultImage

// ownerConfig is what an owner reads on its standard input. What the
// configuration of dagu sets comes with each lease instead, since it can
// change while an owner runs.
type ownerConfig struct {
	// Dir is the folder of the sandbox.
	Dir string `json:"dir"`
	// Host is the folder of the sandboxes of the host, Host.Dir.
	Host string `json:"host"`
	// Namespace is the namespace of the sandbox, and Name the name of a
	// named sandbox, which is empty for a sandbox of a run.
	Namespace Namespace `json:"namespace"`
	Name      string    `json:"name,omitempty"`
	// Images is the folder of the image store.
	Images string `json:"images"`
	// RunLock is the lock that the process of the DAG run that owns the
	// sandbox holds shared while the run lasts. It is empty for a named
	// sandbox.
	RunLock string `json:"runLock,omitempty"`
	// Build is the build of dagu of the process that starts the owner,
	// which the owner must run.
	Build string `json:"build"`
	// Limits are those of the process that starts the owner, until a lease
	// brings others.
	Limits limits `json:"limits"`
}

// record is what settings.json holds: how the files of the sandbox were
// made, and the name of its namespace, which the list of the named
// sandboxes shows for a namespace other than the default one, and whether
// that is Namespace.Remote.
type record struct {
	Settings        settings      `json:"settings"`
	Digest          digest.Digest `json:"digest"`
	Namespace       string        `json:"namespace,omitempty"`
	RemoteNamespace bool          `json:"remoteNamespace,omitempty"`
}

// owner runs one sandbox. One goroutine, the loop, runs each event in turn,
// and owns the fields below events.
type owner struct {
	cfg   ownerConfig
	kind  kind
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

	// limits are those of the latest lease, and maxRunning their
	// MaxRunning, which the wait for a place reads outside the loop.
	limits     limits
	maxRunning atomic.Int64
	// programs is the stamp of the programs that the latest lease
	// verified.
	programs string
	// slot is the place of the sandbox among those that run on the host,
	// which the owner holds while the sandbox runs, or while a step uses or
	// waits for it. taking cancels the wait for one, until the wait ended,
	// and slotWait tells the steps and shells why they wait, once the wait
	// knows.
	slot     *held
	taking   context.CancelFunc
	slotWait string

	// images is the image store, which the owner reads and deletes from;
	// a pull opens it with the limits of its lease.
	images  *image.Store
	record  *record
	img     image.Image
	machine machine
	// streams are the idle session streams of machine.
	streams chan net.Conn
	// atLimit is closed once machine began to end at its memory limit,
	// which it does with a save. Leases and commands wait until it ended.
	atLimit chan struct{}
	leases  map[string]*lease
	// queue holds the leases that wait, in the order they came.
	queue []*lease
	// pulling is the pull of the image of a new sandbox, which runs outside
	// the loop, if any. Every lease waits for it.
	pulling *pull
	retired bool
	// size is what the size file holds, as the owner last wrote it, or -1.
	size int64
	// unsaved is true while the kept files of the sandbox may lack changes
	// that steps made, which unsavedFile tells also after the owner ended.
	unsaved bool
	// saving is the save of machine that runs outside the loop, if any.
	// What forgets machine waits for it first.
	saving *save
	// idle is the time in which the sandbox is idle, and is nil while it is
	// in use.
	idle *idleTime
	// published is what state.json holds.
	published []byte

	// mu guards sessions, which the watch of the sandbox reaches. A session
	// is in it from its request until it ends.
	mu       sync.Mutex
	sessions map[*session]struct{}
}

// pull gets the image of a new sandbox outside the loop, since a download
// can take minutes.
type pull struct {
	// lease is the one that makes the sandbox, with the settings want, in
	// the space disk of the host.
	lease *lease
	want  settings
	disk  space
	// again is true for a pull that follows one whose image is gone.
	again bool
	// note is what the pull told the leases as it began, for those that
	// come later.
	note string
	// done is closed once the pull no longer runs.
	done chan struct{}
}

// save is a save of the files of the sandbox that runs outside the loop,
// so that a step that asks for the sandbox meanwhile gets it at once.
type save struct {
	// leased is true once a lease began during the save, which may lack
	// what its step changed.
	leased bool
	// err is how the save ended, set before done is closed.
	err  error
	done chan struct{}
}

// idleTime is a time in which the sandbox is idle. Its timers mark it,
// and settle acts on the marks once no save runs.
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
	req  *leaseRequest
	// ctx is done when the client closed the connection.
	ctx context.Context
	// id is set once the lease is granted.
	id string
	// told is true once the client heard why it waits, and slotTold once
	// it heard why it waits for a place.
	told, slotTold bool
}

// Serve runs the owner of a sandbox: the hidden mode OwnerCommand of dagu.
// It reads its configuration from stdin, prints a line to stdout and closes
// it once it takes connections, and returns when the sandbox stopped.
func Serve(stdin io.Reader, stdout io.WriteCloser) error {
	o, err := startOwner(stdin)
	if err != nil {
		_, _ = fmt.Fprintln(stdout, strings.ReplaceAll(err.Error(), "\n", "; "))
		_ = stdout.Close()
		return err
	}
	_, _ = fmt.Fprintln(stdout, readyLine)
	if err := stdout.Close(); err != nil {
		return err
	}
	return o.serve()
}

// startOwner reads the configuration of the owner from stdin, and opens
// the owner.
func startOwner(stdin io.Reader) (*owner, error) {
	var cfg ownerConfig
	if err := json.NewDecoder(stdin).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("read the configuration of the owner: %w", err)
	}
	k, err := newKind(cfg.Host)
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

func newOwner(cfg ownerConfig, k kind) (*owner, error) {
	build, err := k.build()
	if err != nil {
		return nil, err
	}
	if build != cfg.Build {
		// Its steps would wait for it to retire, and start it again.
		return nil, fmt.Errorf("the owner runs the build %s of dagu, and the process that started it runs %s: the executable of dagu changed since that process started", build, cfg.Build)
	}
	images, err := image.Open(cfg.Images, cfg.Limits.MaxDisk)
	if err != nil {
		return nil, err
	}
	o := &owner{
		cfg:      cfg,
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
	o.setLimits(cfg.Limits)
	return o, nil
}

// setLimits makes lim the limits of the owner.
func (o *owner) setLimits(lim limits) {
	o.limits = lim
	o.maxRunning.Store(int64(lim.MaxRunning))
}

// open takes the lock of the owner, which an owner that ends may still
// hold, reads the record of the sandbox, which that owner may change until
// it ends, and listens.
func (o *owner) open() error {
	o.lock = newLock(filepath.Join(o.cfg.Dir, ownerLockFile))
	if err := o.lock.Lock(); err != nil {
		return err
	}
	// A deletion may have moved the folder while this owner waited.
	if err := lockedAtPath(o.lock); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(o.cfg.Dir, settingsFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		o.record = &record{}
		if err := json.Unmarshal(data, o.record); err != nil {
			return fmt.Errorf("read %s: %w", settingsFile, err)
		}
	}
	listener, err := sandbox.ListenUnix(o.cfg.Dir, socketFile)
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
		o.cleanup(o.cfg.Limits)
	}()
	defer func() {
		if o.pulling != nil {
			// The end canceled it, and it removes what it downloaded.
			<-o.pulling.done
		}
		<-o.cleaned
		o.cleanup(o.limits)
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
		var saved <-chan struct{}
		if o.saving != nil {
			saved = o.saving.done
		}
		select {
		case event := <-o.events:
			event()
		case <-saved:
			o.saveEnded()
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
	var req request
	_ = conn.SetReadDeadline(time.Now().Add(requestTimeout))
	err := readFrame(conn, &req)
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
func (o *owner) serveLease(conn net.Conn, req *leaseRequest) {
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
		o.reply(l, reply{Retired: true})
		_ = l.conn.Close()
		return
	}
	o.setLimits(l.req.Limits)
	o.programs = l.req.Programs
	o.queue = append(o.queue, l)
	if o.pulling != nil && o.pulling.note != "" {
		o.note(l, o.pulling.note)
	}
	o.advance()
}

// advance grants the leases in the queue in their order. A lease with
// other settings than the sandbox waits until the sandbox is idle, and
// those after it wait too. Every lease waits while a new sandbox gets its
// image, while the sandbox ends at its memory limit, and while it waits for
// a place among those that run on the host.
func (o *owner) advance() {
	if o.pulling != nil || o.ending() {
		return
	}
	for len(o.queue) > 0 {
		l := o.queue[0]
		if l.ctx.Err() != nil {
			o.queue = o.queue[1:]
			continue
		}
		want, err := o.wanted(l)
		if err != nil {
			o.refuse(l, err)
			continue
		}
		if o.record == nil {
			disk, err := o.spaceFor(l)
			if err != nil {
				o.refuse(l, err)
				continue
			}
			o.reply(l, reply{Making: want.Image})
			// The sandbox is made, and this continues, once it ends.
			o.startPull(&pull{lease: l, want: want, disk: disk})
			return
		}
		if !o.record.Settings.equal(want) {
			if len(o.leases) > 0 {
				o.tellWaiting(l)
				return
			}
			if err := o.change(l, want); err != nil {
				o.refuse(l, err)
				continue
			}
		}
		if !o.placed() {
			o.tellSlotWait()
			return
		}
		if err := o.run(func(text string) { o.note(l, text) }); err != nil {
			o.refuse(l, err)
			continue
		}
		if l.req.Shell {
			if err := os.WriteFile(filepath.Join(o.cfg.Dir, keptFile), nil, fileMode); err != nil {
				o.refuse(l, fmt.Errorf("mark the sandbox kept: %w", err))
				continue
			}
		}
		l.id = rand.Text()
		o.leases[l.id] = l
		o.markUsed()
		o.changing()
		o.reply(l, reply{Ready: &ready{Lease: l.id, Env: o.img.Env, Image: o.record.Settings.Image, Digest: o.record.Digest}})
		o.queue = o.queue[1:]
	}
}

// wanted returns the settings that the lease l asks of the sandbox. A
// sandbox keeps the image that it was made from: a lease without an image
// takes it, and one with another image is refused. A shell takes the
// settings that the sandbox has, but sandbox.deny_network of the host,
// which binds every sandbox. Settings with more memory than
// sandbox.max_memory are refused.
func (o *owner) wanted(l *lease) (settings, error) {
	want := l.req.Settings
	switch {
	case o.record == nil:
		want.Image = cmp.Or(want.Image, defaultImage)
	case want.Image != "" && want.Image != o.record.Settings.Image:
		return settings{}, o.otherImage(l, want.Image)
	case l.req.Shell:
		deny := want.Deny
		want = o.record.Settings
		want.Deny = deny
	default:
		want.Image = o.record.Settings.Image
	}
	if want.Memory > l.req.Limits.MaxMemory {
		return settings{}, fmt.Errorf("the sandbox asks for %s of memory, over the %s of sandbox.max_memory of this host",
			sandbox.FormatSize(want.Memory), sandbox.FormatSize(l.req.Limits.MaxMemory))
	}
	return want, nil
}

// otherImage is the error of the lease l of the image want, which the
// sandbox was not made from. It names the command that deletes the sandbox,
// with its namespace while namespaces are on.
func (o *owner) otherImage(l *lease, want string) error {
	rm := "dagu sandbox rm " + o.cfg.Name
	if l.req.Namespaces {
		rm = "dagu sandbox rm --namespace " + o.cfg.Namespace.Name + " " + o.cfg.Name
	}
	return fmt.Errorf("the sandbox %s was made from the image %s, not %s. Dagu does not replace a sandbox for another image; %q deletes it, and the next step makes it from its own image",
		o.cfg.Name, o.record.Settings.Image, want, rm)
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

// change restarts the idle sandbox with the settings want of l, and keeps
// its files.
func (o *owner) change(l *lease, want settings) error {
	// run tells l of a save that failed, which stop recorded.
	_ = o.stop()
	if err := o.writeRecord(record{Settings: want, Digest: o.record.Digest}); err != nil {
		return err
	}
	with := "the settings of this step"
	if l.req.Shell {
		// A shell changes nothing but what the host denies.
		with = "the sandbox.deny_network that this host has now"
	}
	o.note(l, fmt.Sprintf("Dagu restarts the sandbox with %s, and keeps its files.", with))
	return nil
}

// spaceFor returns the space of the host under the limits of l.
func (o *owner) spaceFor(l *lease) (space, error) {
	images, err := image.Open(o.cfg.Images, l.req.Limits.MaxDisk)
	if err != nil {
		return space{}, err
	}
	return space{host: o.cfg.Host, images: images, limits: l.req.Limits, ns: o.cfg.Namespace}, nil
}

// startPull starts p, which pullEnded follows.
func (o *owner) startPull(p *pull) {
	p.done = make(chan struct{})
	o.pulling = p
	go func() {
		defer close(p.done)
		img, endTurn, err := o.pullImage(p)
		if !o.do(func() { o.pullEnded(p, img, endTurn, err) }) && err == nil {
			// The owner ended, and makes no sandbox of the image.
			o.endTurn(endTurn)
		}
	}()
}

// pullImage gets the image of p outside the loop, and makes space for it
// once its download has its turn. It tells each lease that waits how far it
// is. It returns the error of the space check as it is: no pull failed.
func (o *owner) pullImage(p *pull) (_ image.Image, endTurn func() error, _ error) {
	ctx, ref := p.lease.ctx, p.want.Image
	var roomErr error
	img, endTurn, err := p.disk.images.Get(ctx, ref, image.PullOptions{
		Login: p.lease.req.Login,
		// Before an image is added, the space in use goes below max_disk,
		// with the images that the downloads before it added. The files of
		// this sandbox count no more: they go once the image is there.
		Room: func(ctx context.Context) error {
			roomErr = withDiskLock(ctx, o.cfg.Host, func() error {
				u, err := p.disk.usage(o.cfg.Dir)
				if err != nil {
					return err
				}
				return p.disk.fit(ctx, u, "")
			})
			return roomErr
		},
		OnPull: func(i image.Pull) {
			text := fmt.Sprintf("Dagu pulls %s (%s, %s).", i.Reference, i.Digest, sandbox.FormatSize(i.Size))
			if i.Waits {
				text = "Dagu downloads an image for another sandbox on this host, one image at a time. Dagu waits until that is done."
			}
			o.do(func() {
				p.note = text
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
// check of the next download deletes images that no sandbox needs.
func (o *owner) pullEnded(p *pull, img image.Image, endTurn func() error, err error) {
	o.pulling = nil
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
	return withDiskLock(ctx, o.cfg.Host, func() error {
		if err := p.disk.images.Touch(img.Digest); err != nil {
			return err
		}
		// The new sandbox takes nothing of one that the folder held before.
		if err := removeFiles(o.cfg.Dir); err != nil {
			return err
		}
		o.unsaved = false
		u, err := p.disk.usage("")
		if err == nil {
			err = p.disk.fit(ctx, u, img.Digest)
		}
		if err == nil {
			return o.recordFrom(p.lease, p.want, img)
		}
		if u != nil && u.needs[img.Digest] == 0 {
			// No sandbox needs the image that does not fit.
			err = errors.Join(err, p.disk.images.Delete(ctx, img.Digest))
		}
		return err
	})
}

// recordFrom records that the image img makes the files of the sandbox, with
// the settings want of l.
func (o *owner) recordFrom(l *lease, want settings, img image.Image) error {
	if err := o.writeRecord(record{Settings: want, Digest: img.Digest}); err != nil {
		return err
	}
	o.img = img
	o.note(l, fmt.Sprintf("Dagu makes the sandbox from %s (%s).", want.Image, img.Digest))
	return nil
}

// writeRecord writes r, with the namespace of the sandbox.
func (o *owner) writeRecord(r record) error {
	r.Namespace, r.RemoteNamespace = o.cfg.Namespace.Name, o.cfg.Namespace.Remote
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(o.cfg.Dir, settingsFile), data, fileMode); err != nil {
		return err
	}
	o.record = &r
	return nil
}

// running reports whether the sandbox runs. One that ended is forgotten:
// the event that tells so waits behind this one.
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

// run starts the sandbox unless it runs, once the owner holds a place for
// it, and tells note what the log of a step needs to know.
func (o *owner) run(note func(string)) error {
	if o.running() {
		return nil
	}
	if o.img.Digest != o.record.Digest {
		img, err := o.images.Image(o.record.Digest)
		if err != nil {
			return fmt.Errorf("the image of the sandbox, %s: %w", o.record.Settings.Image, err)
		}
		o.img = img
	}
	network, err := networkOf(o.record.Settings.Network, o.record.Settings.Deny)
	if err != nil {
		return err
	}
	set := o.record.Settings
	atLimit := make(chan struct{})
	m, err := o.kind.start(context.Background(), machineConfig{
		Dir:      filepath.Join(o.cfg.Dir, sandboxDir),
		RootFS:   o.img.RootFS,
		CPUs:     set.CPUs,
		Memory:   set.Memory,
		Disk:     set.Disk,
		Log:      o.log.Writer(),
		Programs: o.programs,
		OnLimit: func(l limit) {
			if l.Ended {
				close(atLimit)
			}
			o.onLimit(l)
		},
	})
	if err != nil {
		return withCheck(o.kind, fmt.Errorf("start the sandbox: %w", err))
	}
	if err := m.Discarded(); err != nil {
		note(fmt.Sprintf("Dagu discarded the kept files of the sandbox and made it anew from its image: %v", err))
	}
	why, err := os.ReadFile(filepath.Join(o.cfg.Dir, unsavedFile))
	switch {
	case err == nil && m.Restored():
		note(fmt.Sprintf("The sandbox has the files that it kept, which may lack changes that steps made to them: %s", why))
	case err == nil:
		note(fmt.Sprintf("The sandbox has the files of its image, and may lack changes that steps made to them since: %s", why))
	case !errors.Is(err, fs.ErrNotExist):
		o.log.Printf("read what the kept files of the sandbox lack: %v", err)
	}
	// The record now tells of the steps to come: the lease that the sandbox
	// starts for may change its files.
	o.recordUnsaved(endedUnsaved)
	o.machine, o.atLimit = m, atLimit
	o.streams = make(chan net.Conn, 4)
	go o.acceptStreams(m, o.streams, egress.New(network))
	go func() {
		<-m.Done()
		o.do(func() {
			o.machineEnded(m)
			// The leases that waited for the end start the sandbox again.
			o.advance()
		})
	}()
	return nil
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

// machineEnded records how m ended by itself, unless the owner stopped or
// killed it already.
func (o *owner) machineEnded(m machine) {
	if o.machine != m {
		return
	}
	// A save that runs tells first what it kept.
	o.awaitSave()
	o.forget()
	if err := m.Err(); err == nil {
		// A save ended it, which kept every change.
		o.saved(nil)
	} else {
		o.log.Print(err)
		if o.unsaved {
			o.recordUnsaved(err.Error())
		}
	}
	o.measure()
}

// forget drops the sandbox, which ended.
func (o *owner) forget() {
	o.machine, o.streams, o.atLimit = nil, nil, nil
}

// stop saves and stops the sandbox if it runs. A save that fails stops the
// sandbox too, and is recorded for the step that starts it next, and
// returned.
func (o *owner) stop() error {
	o.awaitSave()
	if o.machine == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	err := o.machine.Stop(ctx)
	o.forget()
	o.saved(err)
	o.measure()
	return err
}

// kill ends the sandbox without a save if it runs, for what deletes its
// files.
func (o *owner) kill() {
	o.awaitSave()
	if o.machine != nil {
		o.machine.Kill()
		o.forget()
	}
}

// changing records that a step may change the files of the sandbox.
func (o *owner) changing() {
	if o.saving != nil {
		o.saving.leased = true
	}
	if !o.unsaved {
		o.recordUnsaved(endedUnsaved)
	}
}

// startSave saves the files of the sandbox outside the loop, if the kept
// files may lack changes of steps.
func (o *owner) startSave() {
	if o.machine == nil || !o.unsaved {
		return
	}
	m, s := o.machine, &save{done: make(chan struct{})}
	o.saving = s
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
		defer cancel()
		s.err = m.Save(ctx)
		close(s.done)
	}()
}

// saveEnded records how the save that ran outside the loop ended.
func (o *owner) saveEnded() {
	s := o.saving
	o.saving = nil
	if s.err == nil && s.leased {
		// The kept files are those of the save, which may lack what the
		// steps that began during it changed.
		o.recordUnsaved(endedUnsaved)
	} else {
		o.saved(s.err)
	}
	o.measure()
}

// awaitSave waits until the save that runs outside the loop ended, if any,
// for what stops, kills, or forgets the sandbox: the save uses its folder.
func (o *owner) awaitSave() {
	if o.saving != nil {
		<-o.saving.done
		o.saveEnded()
	}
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
	if err := os.Remove(filepath.Join(o.cfg.Dir, unsavedFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.log.Printf("remove the record of what the kept files of the sandbox lack: %v", err)
	}
}

// recordUnsaved records why the kept files of the sandbox may lack changes
// that steps made, in its folder, for the step that starts it next, also
// in another owner.
func (o *owner) recordUnsaved(why string) {
	o.unsaved = true
	if err := fileutil.WriteFileAtomic(filepath.Join(o.cfg.Dir, unsavedFile), []byte(why), fileMode); err != nil {
		o.log.Printf("record what the kept files of the sandbox lack: %v", err)
	}
}

func (o *owner) refuse(l *lease, err error) {
	o.reply(l, reply{Error: err.Error()})
	_ = l.conn.Close()
	o.queue = slices.DeleteFunc(o.queue, func(q *lease) bool { return q == l })
}

func (o *owner) note(l *lease, text string) {
	o.reply(l, reply{Note: text})
}

// noteAll tells text to each lease that waits.
func (o *owner) noteAll(text string) {
	for _, l := range o.queue {
		o.note(l, text)
	}
}

// reply sends rep to the client of l. A client that is gone ends its lease
// by itself.
func (o *owner) reply(l *lease, rep reply) {
	_ = l.conn.SetWriteDeadline(time.Now().Add(requestTimeout))
	_ = writeFrame(l.conn, rep)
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
// retired one does once idle, and the owner ends. A save that runs delays
// both, since they would hold the loop until it ended: a step that asks
// meanwhile gets the sandbox at once. The end of the sandbox at its memory
// limit delays both too, as it saves the sandbox already.
func (o *owner) settle() {
	o.settleSlot()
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
	case o.saving != nil || o.ending():
		// What is due follows the end of the save, or of the sandbox.
	case o.retired || o.idle.over:
		// The step that starts the sandbox next hears of a save that
		// failed, which stop recorded.
		_ = o.stop()
		o.end(nil)
	case o.idle.saveDue:
		o.idle.saveDue = false
		o.startSave()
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

// terminate saves and stops the sandbox, and ends the owner, on SIGTERM.
// Commands that run end with the sandbox: a wait for them could outlast
// the time before a SIGKILL follows, which loses the save. A SIGTERM that
// reaches runsc too, as at a shutdown of the host, can end the sandbox
// before the save; the next step then hears what its files may lack.
func (o *owner) terminate() {
	_ = o.stop()
	o.end(nil)
}

// stopFor stops the sandbox, and deletes its files with req.Delete, unless
// a step or a shell uses it or waits for it. It tells the client that it
// stops the sandbox before it does, and stops nothing for a client that
// left: a step that waits for a place among sandbox.max_running may have
// asked another sandbox meanwhile. The owner then ends, and tells the
// client how the stop went; a step that asks meanwhile starts another
// owner.
func (o *owner) stopFor(conn net.Conn, req *stopRequest) {
	defer func() { _ = conn.Close() }()
	answer := func(rep reply) error {
		_ = conn.SetWriteDeadline(time.Now().Add(requestTimeout))
		return writeFrame(conn, rep)
	}
	if users := o.users(); users != "" {
		_ = answer(reply{Stopped: &stopped{InUse: users}})
		return
	}
	if answer(reply{Stopping: true}) != nil {
		return
	}
	done := &stopped{Missing: o.record == nil}
	if req.Delete {
		o.kill()
		if err := removeFiles(o.cfg.Dir); err != nil {
			err = fmt.Errorf("delete the files of the sandbox: %w", err)
			o.end(err)
			_ = answer(reply{Error: err.Error()})
			return
		}
	} else if err := o.stop(); err != nil {
		o.end(nil)
		_ = answer(reply{Error: fmt.Sprintf("the sandbox stopped, but Dagu could not save its files, which may lack the changes of steps since the last save: %v", err)})
		return
	}
	// The owner takes no connection once the client hears the answer, so
	// that the client knows any owner that it reaches then to be new.
	o.end(nil)
	_ = answer(reply{Stopped: done})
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

// status is what state.json holds while the owner lives.
type status struct {
	Running bool  `json:"running"`
	Uses    []Use `json:"uses,omitempty"`
}

// publish writes state.json of a named sandbox, for List, when what it
// holds changed.
func (o *owner) publish() {
	if o.cfg.Name == "" {
		return
	}
	s := status{Running: o.machine != nil}
	for _, l := range o.leases {
		if !l.req.Shell {
			s.Uses = append(s.Uses, l.req.Use)
		}
	}
	slices.SortFunc(s.Uses, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.DAG, b.DAG), cmp.Compare(a.Run.Name, b.Run.Name),
			cmp.Compare(a.Run.ID, b.Run.ID), cmp.Compare(a.Step, b.Step))
	})
	data, err := json.Marshal(s)
	if err != nil {
		o.log.Printf("record the state of the sandbox: %v", err)
		return
	}
	if bytes.Equal(data, o.published) {
		return
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(o.cfg.Dir, stateFile), data, fileMode); err != nil {
		o.log.Printf("record the state of the sandbox: %v", err)
		return
	}
	o.published = data
}

// end ends the owner, after err, which the log gets.
func (o *owner) end(err error) {
	if err != nil {
		o.log.Print(err)
	}
	_ = o.listener.Close()
	if err := os.Remove(filepath.Join(o.cfg.Dir, stateFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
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

// cleanup deletes what keep_unused allows no longer, and sweeps the list of
// the folders that sandboxes shared.
func (o *owner) cleanup(lim limits) {
	disk := space{host: o.cfg.Host, images: o.images, limits: lim}
	if err := withDiskLock(context.Background(), o.cfg.Host, func() error { return disk.cleanup(context.Background()) }); err != nil {
		o.log.Printf("clean up the space of the host: %v", err)
	}
	if _, err := sandbox.NewFolders(o.cfg.Host).Sweep(); err != nil {
		o.log.Printf("sweep the list of shared folders: %v", err)
	}
}

// awaitRunEnd waits until the DAG run that owns the sandbox ended, and then
// deletes the sandbox.
func (o *owner) awaitRunEnd() {
	lock := flock.New(o.cfg.RunLock, flock.SetFlag(os.O_RDWR))
	if err := lock.Lock(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.log.Printf("wait for the end of the run: %v", err)
		return
	}
	// The lock stays held until the owner ended, so that nothing else
	// removes the folder of the run meanwhile; the collector would close
	// its file.
	defer runtime.KeepAlive(lock)
	o.do(func() {
		o.kill()
		err := sandbox.RemoveAll(o.cfg.Dir)
		if err == nil {
			// The other sandboxes of the run go too, unless their owners
			// run, and the run goes with the last.
			err = removeRun(filepath.Dir(o.cfg.Dir), takeIdle)
		}
		o.end(err)
	})
	<-o.ended
}

func formatBytes(n int64) string {
	const mib, gib = 1 << 20, 1 << 30
	switch {
	case n < mib:
		return fmt.Sprintf("%d bytes", n)
	case n < gib:
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	default:
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	}
}
