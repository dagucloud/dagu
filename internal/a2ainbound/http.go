// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/go-chi/chi/v5"
)

// MaxBodyBytes bounds a JSON-RPC request body.
const MaxBodyBytes = 1 << 20

// writeSlack is how long past the wait limit a blocking response may take to
// be written.
const writeSlack = 15 * time.Second

// Server serves the endpoints of the published agents. The caller
// authenticates each request first and puts the subject in its context.
type Server struct {
	Registry *a2apub.Registry
	Backend  Backend
	// AgentURL returns the absolute JSON-RPC URL of an agent.
	AgentURL func(id string) string
	MaxWait  time.Duration

	mu       sync.Mutex
	reported map[string]struct{}
}

// entry finds the agent of the request, or answers 404.
func (s *Server) entry(w http.ResponseWriter, r *http.Request) (a2apub.Entry, bool) {
	entry, err := s.Registry.Get(r.Context(), chi.URLParam(r, "id"))
	switch {
	case err == nil:
		return entry, true
	case errors.Is(err, a2apub.ErrNotFound), errors.Is(err, a2apub.ErrInvalid):
		http.NotFound(w, r)
	default:
		logger.Error(r.Context(), "Failed to read A2A publishing files", tag.Error(err))
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	return a2apub.Entry{}, false
}

// Card serves the Agent Card. A retired agent, or one the caller may not run,
// has none.
func (s *Server) Card(w http.ResponseWriter, r *http.Request) {
	entry, ok := s.entry(w, r)
	if !ok {
		return
	}
	if entry.Retired || !s.Backend.MayRun(r.Context(), entry) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if err := json.NewEncoder(w).Encode(BuildCard(entry, s.AgentURL(entry.ID), s.MaxWait)); err != nil {
		logger.Warn(r.Context(), "Failed to write A2A Agent Card", tag.Error(err))
	}
}

// Message serves the JSON-RPC endpoint. A message to an agent the caller may
// not run answers 404, as if the agent did not exist.
func (s *Server) Message(w http.ResponseWriter, r *http.Request) {
	entry, ok := s.entry(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			// A caller who may not run the agent learns nothing of it, not even
			// from the size limit.
			if !s.Backend.MayRun(r.Context(), entry) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "cannot read request body", http.StatusBadRequest)
		return
	}
	// Only a single GetTask or CancelTask is answered to a caller who may not
	// run the agent; any other body, a batch or a malformed one included, is
	// answered as if the agent did not exist.
	var call struct {
		Method string `json:"method"`
	}
	known := json.Unmarshal(body, &call) == nil && (call.Method == "GetTask" || call.Method == "CancelTask")
	if !known && !s.Backend.MayRun(r.Context(), entry) {
		http.NotFound(w, r)
		return
	}
	// The wait limit, not the server's write timeout, bounds a blocking call.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.MaxWait + writeSlack))
	r.Body = io.NopCloser(bytes.NewReader(body))
	a2asrv.NewJSONRPCHandler(NewHandler(entry, s.Backend, s.MaxWait)).ServeHTTP(w, r)
}
