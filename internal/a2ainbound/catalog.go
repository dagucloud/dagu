// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

const (
	catalogSpecVersion = "0.9"
	cardMediaType      = "application/a2a-agent-card+json"
	cardPath           = "/.well-known/agent-card.json"
)

type catalogHost struct {
	DisplayName string `json:"displayName"`
}

type catalogEntry struct {
	Identifier  string   `json:"identifier"`
	Type        string   `json:"type"`
	URL         string   `json:"url"`
	DisplayName string   `json:"displayName"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

type catalog struct {
	SpecVersion string         `json:"specVersion"`
	Host        catalogHost    `json:"host"`
	Entries     []catalogEntry `json:"entries"`
}

// Catalog serves the AI Catalog of the agents the caller may run. Retired
// and invalid agents are left out; invalid files are logged once per change
// and never reported to the client.
func (s *Server) Catalog(w http.ResponseWriter, r *http.Request) {
	res, err := s.Registry.Load(r.Context())
	if r.Context().Err() != nil {
		// What an ended context found may be only the end itself, such as a
		// disconnect or a shutdown: nothing is reported or served.
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		logger.Error(r.Context(), "Failed to read A2A publishing files", tag.Error(err))
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.reportProblems(r, res.Problems)
	doc := catalog{SpecVersion: catalogSpecVersion, Host: catalogHost{DisplayName: "Dagu"}, Entries: []catalogEntry{}}
	for _, entry := range res.Entries {
		if entry.Retired || !s.Backend.MayRun(r.Context(), entry) {
			continue
		}
		url := s.AgentURL(entry.ID) + cardPath
		doc.Entries = append(doc.Entries, catalogEntry{
			Identifier:  url,
			Type:        cardMediaType,
			URL:         url,
			DisplayName: entry.Name,
			Description: entry.Description,
			Tags:        append([]string{}, entry.Tags...),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		logger.Warn(r.Context(), "Failed to write A2A AI Catalog", tag.Error(err))
	}
}

// reportProblems warns of each invalid publishing file once per change. The
// reported set is pruned to the current problems, so it stays bounded by the
// number of problem files and a fixed-then-broken file warns again.
func (s *Server) reportProblems(r *http.Request, problems []a2apub.Problem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := make(map[string]struct{}, len(problems))
	for _, p := range problems {
		key := p.File + "\x00" + p.Err.Error()
		current[key] = struct{}{}
		if _, done := s.reported[key]; done {
			continue
		}
		logger.Warn(r.Context(), "Invalid A2A publishing file left out of the AI Catalog",
			tag.File(p.File), tag.Error(p.Err))
	}
	s.reported = current
}
