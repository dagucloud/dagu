// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"golang.org/x/sync/errgroup"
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

// catalogReads is how many namespaces' publishing folders the AI Catalog
// reads at once.
const catalogReads = 4

// Catalog serves the AI Catalog of the agents the caller may run, ordered by
// namespace, then ID. Retired and invalid agents are left out; invalid files
// are logged once per change and never reported to the client. A namespace
// whose publishing folder cannot be read is left out and logged, unless
// namespaces are off and its folder is the whole catalog.
func (s *Server) Catalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	namespaces, err := s.Namespaces.List(ctx)
	loads := make([]a2apub.Result, len(namespaces))
	failed := make([]error, len(namespaces))
	if err == nil {
		var reads errgroup.Group
		reads.SetLimit(catalogReads)
		for i, namespace := range namespaces {
			reads.Go(func() error {
				loads[i], failed[i] = namespace.Registry.Load(ctx)
				return nil
			})
		}
		_ = reads.Wait()
	}
	if ctx.Err() != nil {
		// What an ended context found may be only the end itself, such as a
		// disconnect or a shutdown: nothing is reported or served.
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	for i, namespace := range namespaces {
		switch {
		case failed[i] == nil:
		case namespace.Name == "":
			// While namespaces are off, the folder is the whole catalog.
			err = failed[i]
		default:
			logger.Error(ctx, "Left a namespace out of the A2A AI Catalog: its publishing folder cannot be read",
				tag.Name(namespace.Name), tag.Error(failed[i]))
		}
	}
	if err != nil {
		logger.Error(ctx, "Failed to read A2A publishing files", tag.Error(err))
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	doc := catalog{SpecVersion: catalogSpecVersion, Host: catalogHost{DisplayName: "Dagu"}, Entries: []catalogEntry{}}
	for i, namespace := range namespaces {
		if failed[i] != nil {
			continue
		}
		s.reportProblems(r, namespace.Registry.Dir(), loads[i].Problems)
		for _, entry := range loads[i].Entries {
			if entry.Retired || !namespace.Backend.MayRun(ctx, entry) {
				continue
			}
			url := s.AgentURL(namespace.Name, entry.ID) + cardPath
			doc.Entries = append(doc.Entries, catalogEntry{
				Identifier:  url,
				Type:        cardMediaType,
				URL:         url,
				DisplayName: entry.Name,
				Description: entry.Description,
				Tags:        append([]string{}, entry.Tags...),
			})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		logger.Warn(ctx, "Failed to write A2A AI Catalog", tag.Error(err))
	}
}

// reportProblems warns of each invalid publishing file of the folder dir
// once per change. The folder's reported set is replaced by its current
// problems, so it stays bounded by the number of problem files and a
// fixed-then-broken file warns again.
func (s *Server) reportProblems(r *http.Request, dir string, problems []a2apub.Problem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := make(map[string]struct{}, len(problems))
	for _, p := range problems {
		key := p.File + "\x00" + p.Err.Error()
		current[key] = struct{}{}
		if _, done := s.reported[dir][key]; done {
			continue
		}
		logger.Warn(r.Context(), "Invalid A2A publishing file left out of the AI Catalog",
			tag.File(p.File), tag.Error(p.Err))
	}
	if len(current) == 0 {
		delete(s.reported, dir)
		return
	}
	if s.reported == nil {
		s.reported = map[string]map[string]struct{}{}
	}
	s.reported[dir] = current
}
