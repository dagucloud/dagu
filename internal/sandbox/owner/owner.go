// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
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
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/egress"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

// idleTimeout is how long a sandbox stays idle before its owner stops it.
var idleTimeout = 5 * time.Minute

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

// ownerConfig is what an owner reads on its standard input. What the
// configuration of dagu sets comes with each lease instead, since it can
// change while an owner runs.
type ownerConfig struct {
	// Dir is the folder of the sandbox.
	Dir string `json:"dir"`
	// Host is the folder of the sandboxes of the host, Host.Dir.
	Host string `json:"host"`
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
// made.
type record struct {
	Settings settings      `json:"settings"`
	Digest   digest.Digest `json:"digest"`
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

	// limits are those of the latest lease.
	limits limits
	// slot is the place of the sandbox among those that run on the host,
	// which the owner holds while the sandbox runs, or while a step uses or
	// waits for it. taking cancels the wait for one, until the wait ended,
	// and slotWait tells the steps why they wait, once the wait knows.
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
	queue   []*lease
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

	// mu guards sessions, which the watch of the sandbox reaches. A session
	// is in it from its request until it ends.
	mu       sync.Mutex
	sessions map[*session]struct{}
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
	k, err := newKind()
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
		limits:   cfg.Limits,
		images:   images,
		size:     -1,
		leases:   map[string]*lease{},
		sessions: map[*session]struct{}{},
	}
	data, err := os.ReadFile(filepath.Join(cfg.Dir, settingsFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		o.record = &record{}
		if err := json.Unmarshal(data, o.record); err != nil {
			return nil, fmt.Errorf("read %s: %w", settingsFile, err)
		}
	}
	return o, nil
}

// open takes the lock of the owner, which an owner that ends may still
// hold, and listens.
func (o *owner) open() error {
	o.lock = newLock(filepath.Join(o.cfg.Dir, ownerLockFile))
	if err := o.lock.Lock(); err != nil {
		return err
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
		if !o.do(func() { o.stopIdle(conn) }) {
			_ = conn.Close()
		}
	default:
		_ = conn.Close()
	}
}

// serveLease queues a lease, which lasts until the client closes its
// connection.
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
	o.limits = l.req.Limits
	o.queue = append(o.queue, l)
	o.advance()
}

// advance grants the leases in the queue in their order. A lease with
// other settings than the sandbox waits until the sandbox is idle, and
// those after it wait too. While the sandbox ends at its memory limit,
// every lease waits until it ended, and while it waits for a place among
// those that run on the host, until it has one.
func (o *owner) advance() {
	if o.ending() {
		return
	}
	for len(o.queue) > 0 {
		l := o.queue[0]
		if l.ctx.Err() != nil {
			o.queue = o.queue[1:]
			continue
		}
		if o.record == nil || !o.record.Settings.equal(l.req.Settings) {
			if len(o.leases) > 0 {
				if !l.told {
					l.told = true
					o.note(l, "The sandbox is in use with other settings. The step waits until it is idle.")
				}
				return
			}
			if err := o.change(l); err != nil {
				o.refuse(l, err)
				continue
			}
		}
		if !o.placed() {
			o.tellSlotWait()
			return
		}
		if err := o.run(l, func(text string) { o.note(l, text) }); err != nil {
			o.refuse(l, err)
			continue
		}
		l.id = rand.Text()
		o.leases[l.id] = l
		o.markUsed()
		o.changing()
		o.reply(l, reply{Ready: &ready{Lease: l.id, Env: o.img.Env}})
		o.queue = o.queue[1:]
	}
}

// change gives the idle sandbox the settings of l: a sandbox of another
// image is made anew, and one of other limits or network restarts with its
// files.
func (o *owner) change(l *lease) error {
	want := l.req.Settings
	if o.record != nil && o.record.Settings.Image == want.Image {
		o.stop()
		if err := o.writeRecord(record{Settings: want, Digest: o.record.Digest}); err != nil {
			return err
		}
		o.note(l, "Dagu restarts the sandbox with the settings of this step, and keeps its files.")
		return nil
	}
	images, err := image.Open(o.cfg.Images, l.req.Limits.MaxDisk)
	if err != nil {
		return err
	}
	disk := space{host: o.cfg.Host, images: images, limits: l.req.Limits}
	// Before an image is added, the space in use goes below max_disk. The
	// files of this sandbox count no more: they go once the image is there.
	// A stored image of the step stays, which Get would pull again.
	err = disk.locked(l.ctx, func() error {
		var keep digest.Digest
		if img, err := images.Find(want.Image); err == nil {
			keep = img.Digest
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("get the image %s: %w", want.Image, err)
		}
		u, err := disk.usage(o.cfg.Dir)
		if err == nil {
			err = disk.fit(l.ctx, u, keep)
		}
		return err
	})
	if err != nil {
		return err
	}
	// A cleanup can delete a stored image for its age between Get and the
	// lock, but not one that Get just pulled, unless for space.
	for attempt := 0; ; attempt++ {
		img, err := images.Get(l.ctx, want.Image, image.PullOptions{
			Login: l.req.Login,
			OnPull: func(p image.Pull) {
				o.note(l, fmt.Sprintf("Dagu pulls %s (%s, %s).", p.Reference, p.Digest, formatBytes(p.Size)))
			},
		})
		if err != nil {
			return fmt.Errorf("get the image %s: %w", want.Image, err)
		}
		err = disk.locked(l.ctx, func() error {
			if err := images.Touch(img.Digest); err != nil {
				return err
			}
			if err := o.discard(l); err != nil {
				return err
			}
			u, err := disk.usage("")
			if err == nil {
				err = disk.fit(l.ctx, u, img.Digest)
			}
			if err == nil {
				return o.makeFrom(l, img)
			}
			if u != nil && u.needs[img.Digest] == 0 {
				// No sandbox needs the image that does not fit.
				err = errors.Join(err, images.Delete(l.ctx, img.Digest))
			}
			return err
		})
		if errors.Is(err, fs.ErrNotExist) && attempt == 0 {
			continue
		}
		return err
	}
}

// discard deletes the files of the sandbox and its record, for a sandbox
// of another image.
func (o *owner) discard(l *lease) error {
	o.kill()
	if o.record != nil {
		o.note(l, fmt.Sprintf("The sandbox had the image %s. Dagu deletes it and makes it anew.", o.record.Settings.Image))
	}
	// The record of what the kept files lack goes first, with the files
	// that it is about, so that it never tells of files that are gone.
	// The record of the image goes last, so that its image stays needed
	// while files of it remain.
	for _, name := range []string{unsavedFile, sandboxDir, sizeFile, settingsFile} {
		if err := sandbox.RemoveAll(filepath.Join(o.cfg.Dir, name)); err != nil {
			return err
		}
	}
	o.unsaved, o.record = false, nil
	return nil
}

// makeFrom records that the image img makes the files of the sandbox.
func (o *owner) makeFrom(l *lease, img image.Image) error {
	if err := o.writeRecord(record{Settings: l.req.Settings, Digest: img.Digest}); err != nil {
		return err
	}
	o.img = img
	o.note(l, fmt.Sprintf("Dagu makes the sandbox from %s (%s).", l.req.Settings.Image, img.Digest))
	return nil
}

func (o *owner) writeRecord(r record) error {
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

// run starts the sandbox for the lease l unless it runs, once the owner
// holds a place for it, and tells note what the log of a step needs to
// know.
func (o *owner) run(l *lease, note func(string)) error {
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
		Dir:    filepath.Join(o.cfg.Dir, sandboxDir),
		RootFS: o.img.RootFS,
		CPUs:   set.CPUs,
		Memory: set.Memory,
		Disk:   set.Disk,
		Log:    o.log.Writer(),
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
		note(fmt.Sprintf("Dagu deleted the kept files of the sandbox and made it anew from its image: %v", err))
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

// stop saves and stops the sandbox if it runs.
func (o *owner) stop() {
	o.awaitSave()
	if o.machine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	err := o.machine.Stop(ctx)
	o.forget()
	o.saved(err)
	o.measure()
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

// reply sends rep to the client of l. A client that is gone ends its lease
// by itself.
func (o *owner) reply(l *lease, rep reply) {
	_ = l.conn.SetWriteDeadline(time.Now().Add(requestTimeout))
	_ = writeFrame(l.conn, rep)
}

// release ends a lease whose client closed its connection.
func (o *owner) release(l *lease) {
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
		o.stop()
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
	o.stop()
	o.end(nil)
}

// end ends the owner, after err, which the log gets.
func (o *owner) end(err error) {
	if err != nil {
		o.log.Print(err)
	}
	_ = o.listener.Close()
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
	if err := disk.locked(context.Background(), func() error { return disk.cleanup(context.Background()) }); err != nil {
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
