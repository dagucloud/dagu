// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package healthcheck

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
)

const (
	statusMigrating = "migrating"
	// gateRetryAfter is the Retry-After, in seconds, of a request the gate
	// refuses.
	gateRetryAfter  = "10"
	gateReadTimeout = 10 * time.Second
	// gateStopTimeout bounds the requests that Stop lets finish. The gate
	// answers from memory, and the process waits for it to start serving.
	gateStopTimeout = time.Second
	// gateRefusal is the message of a request the gate refuses.
	gateRefusal = "Dagu is migrating state to namespaces; retry later"
	// admissionClosed is the admission that the health body reports with
	// WithAdmission.
	admissionClosed = "closed"
)

// MigrationGate answers HTTP requests while a process waits for, or runs,
// the migration of state to namespaces. A health path gets 200 with the
// migration's progress, so an orchestrator neither restarts the process nor
// holds a rolling update; every other request gets 503, with a page that
// follows the progress when it prefers HTML.
type MigrationGate struct {
	report func() any
	// instanceID and profileID identify the process in the health body on
	// a Unix socket when set.
	instanceID string
	profileID  string
	// admission is set when the health body on a Unix socket reports
	// admission.
	admission bool
	// stopRuns, when set, answers POST stopRunsPath on a Unix socket.
	stopRunsPath string
	stopRuns     func()
	servers      []*http.Server
	// listeners are the bound addresses, in the order of the endpoints, nil
	// for an optional endpoint that failed with the error in listenErrs.
	listeners  []net.Listener
	listenErrs []error
	serving    sync.WaitGroup
}

// GateEndpoint is an address the gate listens on, and the path of the
// health endpoint the process serves there.
type GateEndpoint struct {
	Addr       string
	HealthPath string
	// TLS, when set, serves HTTPS.
	TLS *tls.Config
	// Listen, when set, opens the listener in place of listening on Addr.
	// The gate closes it.
	Listen func() (net.Listener, error)
	// Optional lets the gate start without the endpoint when it cannot
	// listen; Listening then reports why.
	Optional bool
}

func (e GateEndpoint) listen() (net.Listener, error) {
	if e.Listen != nil {
		return e.Listen()
	}
	return net.Listen("tcp", e.Addr)
}

// GateOption configures a MigrationGate.
type GateOption func(*MigrationGate)

// WithInstance makes the health body on a Unix socket, such as the local
// socket of Spec 110, name the instance ID of the process and the ID of the
// profile it serves, as the health endpoint of a server does. An empty ID is
// not reported.
func WithInstance(instanceID, profileID string) GateOption {
	return func(g *MigrationGate) {
		g.instanceID = instanceID
		g.profileID = profileID
	}
}

// WithAdmission makes the health body on a Unix socket report admission
// closed, with the message that the gate gives every request it refuses as
// the reason, as the health endpoint of the desktop service does.
func WithAdmission() GateOption {
	return func(g *MigrationGate) {
		g.admission = true
	}
}

// WithStopRuns makes the gate answer POST path on a Unix socket, such as the
// local socket of Spec 110, by calling stop and answering 204. Another
// method there gets 405.
func WithStopRuns(path string, stop func()) GateOption {
	return func(g *MigrationGate) {
		g.stopRunsPath, g.stopRuns = path, stop
	}
}

// gateResponse is the body of a health request the gate answers.
type gateResponse struct {
	Status          string `json:"status"`
	InstanceID      string `json:"instanceId,omitempty"`
	ProfileID       string `json:"profileId,omitempty"`
	Admission       string `json:"admission,omitempty"`
	AdmissionReason string `json:"admissionReason,omitempty"`
	Migration       any    `json:"migration"`
}

// StartMigrationGate listens on every endpoint and answers until Stop. The
// health body carries what report returns, called once per request.
func StartMigrationGate(ctx context.Context, endpoints []GateEndpoint, report func() any, opts ...GateOption) (*MigrationGate, error) {
	g := &MigrationGate{report: report}
	for _, opt := range opts {
		opt(g)
	}
	for _, endpoint := range endpoints {
		listener, err := endpoint.listen()
		if err != nil {
			if !endpoint.Optional {
				_ = g.Stop(ctx)
				return nil, fmt.Errorf("listen on %s while migrating state: %w", endpoint.Addr, err)
			}
			g.listeners = append(g.listeners, nil)
			g.listenErrs = append(g.listenErrs, err)
			continue
		}
		server := &http.Server{
			Handler:           g.handler(endpoint.HealthPath, listener.Addr().Network() == "unix"),
			ReadHeaderTimeout: gateReadTimeout,
			// Bounds the read of a body the gate never uses.
			ReadTimeout: gateReadTimeout,
			TLSConfig:   endpoint.TLS,
		}
		g.servers = append(g.servers, server)
		g.listeners = append(g.listeners, listener)
		g.listenErrs = append(g.listenErrs, nil)
		g.serving.Add(1)
		go g.serve(ctx, server, listener)
	}
	return g, nil
}

// Listening returns the address that endpoint i, in the order given to
// StartMigrationGate, listens on, or nil and why an optional endpoint does
// not listen.
func (g *MigrationGate) Listening(i int) (net.Addr, error) {
	if g.listeners[i] == nil {
		return nil, g.listenErrs[i]
	}
	return g.listeners[i].Addr(), nil
}

func (g *MigrationGate) serve(ctx context.Context, server *http.Server, listener net.Listener) {
	defer g.serving.Done()
	var err error
	if server.TLSConfig != nil {
		err = server.ServeTLS(listener, "", "")
	} else {
		err = server.Serve(listener)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error(ctx, "Migration health gate stopped", tag.Addr(listener.Addr().String()), tag.Error(err))
	}
}

// handler answers the requests of an endpoint at healthPath. On a TCP
// endpoint, which may face a network, the health body tells only the
// progress, and the route of WithStopRuns gets 503 as any other request.
// A browser that asks for any other page gets one that shows the progress
// and loads its address again once the migration is over.
func (g *MigrationGate) handler(healthPath string, unixSocket bool) http.Handler {
	page := migrationPage(healthPath)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unixSocket && g.stopRuns != nil && r.URL.Path == g.stopRunsPath {
			g.serveStopRuns(w, r)
			return
		}
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if r.URL.Path != healthPath || !read {
			h := w.Header()
			h.Set("Retry-After", gateRetryAfter)
			// The answer depends on Accept, and holds only while the gate answers.
			h.Set("Cache-Control", "no-store")
			h.Set("Vary", "Accept")
			if read && prefersHTML(r.Header.Values("Accept")) {
				servePage(w, page)
				return
			}
			http.Error(w, gateRefusal, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		body := gateResponse{Status: statusMigrating, Migration: g.report()}
		if unixSocket {
			body.InstanceID, body.ProfileID = g.instanceID, g.profileID
			if g.admission {
				body.Admission, body.AdmissionReason = admissionClosed, gateRefusal
			}
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			logger.Error(r.Context(), "Failed to encode migration health response", tag.Error(err))
		}
	})
}

func (g *MigrationGate) serveStopRuns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	g.stopRuns()
	w.WriteHeader(http.StatusNoContent)
}

// Stop closes every listener and connection and returns once the gate has
// stopped, so the process can bind the same addresses.
func (g *MigrationGate) Stop(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gateStopTimeout)
	defer cancel()
	var errs []error
	for _, server := range g.servers {
		err := server.Shutdown(shutdownCtx)
		if errors.Is(err, context.DeadlineExceeded) {
			// Shutdown waits for a connection that has sent no request yet,
			// as a browser opens in advance.
			err = server.Close()
		}
		errs = append(errs, err)
	}
	g.serving.Wait()
	return errors.Join(errs...)
}
