// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/signalctx"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
)

// profileHold is what a server holds on its profile in the runtime folder:
// the profile lock until it exits, and the start lock while it opens its
// listeners and while it closes them. A nil hold, of a server that takes
// neither, does nothing.
type profileHold struct {
	folder  *desktop.RuntimeFolder
	id      desktop.ProfileID
	profile *fileutil.FileLock
	// socket is set for a socket server, which serves the local socket of
	// the profile.
	socket bool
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

// holdProfile takes the start lock and then the profile lock of the profile
// of cfg, for a start-all in desktop mode and for a socket server: a
// start-all or server with server.local_socket. Other servers get a nil hold.
func holdProfile(ctx context.Context, command string, cfg *config.Config) (*profileHold, error) {
	desktopMode := command == "start-all" && desktop.IsDesktopBinary()
	if !desktopMode && !cfg.Server.LocalSocket {
		return nil, nil
	}
	id, err := profileID(cfg)
	if err != nil {
		return nil, err
	}
	folder, err := desktop.OpenRuntimeFolder()
	if err != nil {
		return nil, err
	}
	start, err := folder.LockStart(ctx, id)
	if err != nil {
		return nil, err
	}
	profile, err := folder.LockProfile(ctx, id)
	if err != nil {
		_ = start.Unlock()
		return nil, err
	}
	logger.Debug(ctx, "Holding the profile lock", tag.ID(string(id)), tag.Dir(folder.Path()))
	return &profileHold{folder: folder, id: id, profile: profile, socket: cfg.Server.LocalSocket, start: start}, nil
}

// serverOptions returns the options that make the web server serve the
// local socket of the profile, for a socket server.
func (h *profileHold) serverOptions() []frontend.ServerOption {
	if h == nil || !h.socket {
		return nil
	}
	return []frontend.ServerOption{frontend.WithLocalSocket(func(ctx context.Context) (net.Listener, error) {
		return h.folder.ListenSocket(ctx, h.id)
	})}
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
		start, err := h.folder.LockStart(ctx, h.id)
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
	_ = h.profile.Unlock()
	h.releaseStart()
}

// releaseStart releases the start lock if the hold has it. The caller holds
// h.mu.
func (h *profileHold) releaseStart() {
	if h.start != nil {
		_ = h.start.Unlock()
		h.start = nil
	}
}
