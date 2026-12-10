// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"net"
	"os"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/signalctx"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
)

// startLockPatience is how long a process waits for the start lock before
// it logs that another process keeps it waiting.
const startLockPatience = time.Second

// profileHold is what a server holds on its profile in the runtime folder:
// the start lock while it opens its listeners and while it closes them, and
// for a server that locks its profile, the profile lock until it exits. A nil
// hold, of a server that takes neither, does nothing.
type profileHold struct {
	folder *desktop.RuntimeFolder
	id     desktop.ProfileID
	// profile is the profile lock, or nil for a server that takes none.
	profile *fileutil.FileLock
	// socket is set for a socket server, which serves the local socket of
	// the profile.
	socket bool
	// launchRecord is the path of the launch record of the desktop
	// service, or empty.
	launchRecord string
	// stopOnce makes the first stop take the start lock again, and the
	// others wait for it.
	stopOnce sync.Once

	mu sync.Mutex
	// start is the start lock while the hold has it.
	start *fileutil.FileLock
	// stopping is set once the server stops, so that the start lock, taken
	// again, stays held until the listeners close.
	stopping bool
}

// locksProfile reports whether a server of command with cfg takes the
// profile lock: a start-all in desktop mode, and a socket server, a
// start-all or server with server.local_socket.
func locksProfile(command string, cfg *config.Config) bool {
	return command == "start-all" && cfg.Desktop != nil || cfg.Server.LocalSocket
}

// holdProfile takes the start lock of the profile id of cfg and, with
// lockProfile, the profile lock after it. Under the start lock, a server
// that locks its profile fails when a private discovery record of the
// profile names another process that runs. A server that takes no profile
// lock uses the runtime folder only when it exists and follows its rules,
// and gets a nil hold otherwise. With launchID, the desktop service writes
// its launch record before it takes the profile lock.
func holdProfile(ctx context.Context, cfg *config.Config, id desktop.ProfileID, lockProfile bool, launchID string) (*profileHold, error) {
	if !lockProfile {
		return holdStart(ctx, id)
	}
	folder, err := desktop.OpenRuntimeFolder()
	if err != nil {
		return nil, err
	}
	logger.Debug(ctx, "Taking the start lock of the profile", tag.ID(string(id)))
	start, err := lockStart(ctx, folder, id)
	if err != nil {
		return nil, err
	}
	var launchRecord string
	if launchID != "" {
		launchRecord, err = folder.WriteLaunchRecord(id, desktop.LaunchRecord{LaunchID: launchID, PID: os.Getpid()})
		if err != nil {
			_ = start.Unlock()
			return nil, err
		}
	}
	profile, err := folder.LockProfile(ctx, id)
	if err == nil {
		err = refuseRecordedServer(ctx, folder, id)
		if err != nil {
			_ = profile.Unlock()
		}
	}
	if err != nil {
		removeLaunchRecord(ctx, launchRecord)
		_ = start.Unlock()
		return nil, err
	}
	logger.Debug(ctx, "Holding the profile lock", tag.ID(string(id)), tag.Dir(folder.Path()))
	return &profileHold{folder: folder, id: id, profile: profile, socket: cfg.Server.LocalSocket, launchRecord: launchRecord, start: start}, nil
}

// serverOptions returns the options that make the web server serve the
// local socket of the profile, for a socket server.
func (h *profileHold) serverOptions() []frontend.ServerOption {
	if !h.servesSocket() {
		return nil
	}
	return []frontend.ServerOption{frontend.WithLocalSocket(h.listenSocket)}
}

// servesSocket reports whether the hold is of a socket server, which serves
// the local socket of the profile.
func (h *profileHold) servesSocket() bool {
	return h != nil && h.socket
}

// listenSocket opens the local socket of the profile, for a socket server.
func (h *profileHold) listenSocket(ctx context.Context) (net.Listener, error) {
	return h.folder.ListenSocket(ctx, h.id)
}

// holdStart takes the start lock of the profile id when the runtime folder
// exists and follows its rules, waiting while another process holds it. It
// creates no folder, so installs without Dagu Desktop see none, and a
// runtime folder it cannot use gives a nil hold rather than an error.
func holdStart(ctx context.Context, id desktop.ProfileID) (*profileHold, error) {
	if id == "" {
		return nil, nil
	}
	folder, err := desktop.OpenExistingRuntimeFolder()
	if err != nil {
		logger.Debug(ctx, "Writing no private discovery record", tag.Error(err))
		return nil, nil
	}
	if folder == nil {
		return nil, nil
	}
	start, err := lockStart(ctx, folder, id)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		// The runtime folder is optional here, so one this server cannot
		// lock in, such as a read-only one, does not stop it.
		logger.Debug(ctx, "Writing no private discovery record", tag.Error(err))
		return nil, nil
	}
	return &profileHold{folder: folder, id: id, start: start}, nil
}

// refuseRecordedServer fails with *desktop.ProfileLockedError when a private
// discovery record of the profile id names another process that runs, such
// as a server outside desktop mode that started after Dagu Desktop decided
// to start its own. A record that cannot be read names no server.
func refuseRecordedServer(ctx context.Context, folder *desktop.RuntimeFolder, id desktop.ProfileID) error {
	running, err := discovery.Private(folder.Path()).Running(string(id))
	if err != nil {
		logger.Warn(ctx, "Failed to read private discovery records", tag.Error(err))
	}
	for _, record := range running {
		if record.PID != os.Getpid() {
			return &desktop.ProfileLockedError{PID: record.PID}
		}
	}
	return nil
}

// profileID returns the ID of the profile that cfg resolves.
func profileID(cfg *config.Config) (desktop.ProfileID, error) {
	configFile := cfg.Paths.ConfigFileUsed
	if configFile == "" {
		configFile = cfg.Paths.DefaultConfigFile
	}
	return desktop.NewProfileID(desktop.ProfilePaths{
		DataDir:    cfg.Paths.DataDir,
		DAGsDir:    cfg.Paths.DAGsDir,
		UsersDir:   cfg.Paths.UsersDir,
		ConfigFile: configFile,
	})
}

// started releases the start lock once the web server listens, unless the
// server already stops.
func (h *profileHold) started() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stopping {
		h.releaseStart()
	}
}

// relock takes the start lock again if started released it, for the
// listeners that the server opens next, waiting for it until ctx ends.
func (h *profileHold) relock(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	held := h.start != nil
	h.mu.Unlock()
	if held {
		return nil
	}
	start, err := lockStart(ctx, h.folder, h.id)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.start = start
	return nil
}

// stop takes the start lock again as the server begins to stop, waiting for
// it until ctx ends. Later calls return once the first is done.
func (h *profileHold) stop(ctx context.Context) {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		h.mu.Lock()
		h.stopping = true
		held := h.start != nil
		h.mu.Unlock()
		if held {
			return
		}
		start, err := lockStart(ctx, h.folder, h.id)
		if err != nil {
			logger.Warn(ctx, "Stopping without the start lock of the profile", tag.Error(err))
			return
		}
		h.mu.Lock()
		h.start = start
		h.mu.Unlock()
	})
}

// webContext returns the context for the web server to serve with. It ends
// after ctx ends, once stop has taken the start lock, so that the web
// listener closes under the lock; the web server therefore leaves OS signals
// to ctx. A nil hold returns ctx.
func (h *profileHold) webContext(ctx context.Context, timeout time.Duration) context.Context {
	if h == nil {
		return ctx
	}
	web, cancel := context.WithCancelCause(signalctx.WithOSSignalsDisabled(context.WithoutCancel(ctx)))
	go func() {
		<-ctx.Done()
		lockCtx, cancelLock := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		h.stop(lockCtx)
		cancelLock()
		cancel(context.Cause(ctx))
	}()
	return web
}

// closed releases the start lock once the web server has closed its
// listener, which webStopped reports, or has returned without one, which
// webReturned reports, waiting at most timeout. The other listeners are
// closed when it is called.
func (h *profileHold) closed(webStopped, webReturned <-chan struct{}, timeout time.Duration) {
	if h == nil {
		return
	}
	select {
	case <-webStopped:
	case <-webReturned:
	case <-time.After(timeout):
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releaseStart()
}

// release releases the profile lock and then any start lock, so that a server
// that waits for the start lock finds the profile free.
func (h *profileHold) release() {
	if h == nil {
		return
	}
	// A released hold takes the start lock no more, as when a server that
	// failed leaves its web context running.
	h.stopOnce.Do(func() {})
	h.mu.Lock()
	defer h.mu.Unlock()
	removeLaunchRecord(context.Background(), h.launchRecord)
	h.launchRecord = ""
	if h.profile != nil {
		_ = h.profile.Unlock()
	}
	h.releaseStart()
}

// lockStart takes the start lock of the profile id in folder, waiting for it
// until ctx ends, and logs once when another process keeps it waiting.
func lockStart(ctx context.Context, folder *desktop.RuntimeFolder, id desktop.ProfileID) (*fileutil.FileLock, error) {
	waiting := time.AfterFunc(startLockPatience, func() {
		logger.Info(ctx, "Waiting for another Dagu process to finish starting or stopping on this profile", tag.ID(string(id)))
	})
	defer waiting.Stop()
	return folder.LockStart(ctx, id)
}

// removeLaunchRecord removes the launch record at path, if any.
func removeLaunchRecord(ctx context.Context, path string) {
	if path == "" {
		return
	}
	if err := desktop.RemoveLaunchRecord(path); err != nil {
		logger.Warn(ctx, "Failed to remove the launch record", tag.Error(err))
	}
}

// releaseStart releases the start lock if the hold has it. The caller holds
// h.mu.
func (h *profileHold) releaseStart() {
	if h.start != nil {
		_ = h.start.Unlock()
		h.start = nil
	}
}
