// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/a2ainbound"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
)

// A2ANamespaces returns the namespaces whose agents A2A requests reach. While
// namespaces are off, it serves the API's own DAGs. While they are on, it
// serves each namespace the caller can see through that namespace's API, with
// the caller's role there.
func (a *API) A2ANamespaces() a2ainbound.Namespaces {
	return a2aNamespaces{api: a, admitting: &a2aAdmissions{held: map[string]*a2aHold{}}}
}

type a2aNamespaces struct {
	api       *API
	admitting *a2aAdmissions
}

func (p a2aNamespaces) Get(ctx context.Context, name string) (a2ainbound.Namespace, error) {
	a := p.api
	if a.namespaceRequests == nil {
		if name != "" {
			return a2ainbound.Namespace{}, a2ainbound.ErrAgentNotFound
		}
		return p.namespace(a, nil)
	}
	access, err := a.namespaceAccessFor(ctx, cmp.Or(name, namespace.DefaultName))
	var apiErr *Error
	switch {
	case errors.Is(err, errAuthRequired), errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusNotFound:
		return a2ainbound.Namespace{}, a2ainbound.ErrAgentNotFound
	case err != nil:
		return a2ainbound.Namespace{}, err
	case access.Namespace.Deleting:
		return a2ainbound.Namespace{}, a2ainbound.ErrAgentNotFound
	}
	return p.open(access)
}

func (p a2aNamespaces) List(ctx context.Context) ([]a2ainbound.Namespace, error) {
	a := p.api
	if a.namespaceRequests == nil {
		agents, err := p.namespace(a, nil)
		if err != nil {
			return nil, err
		}
		return []a2ainbound.Namespace{agents}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return nil, err
	}
	namespaces := make([]a2ainbound.Namespace, 0, len(visible))
	for _, access := range visible {
		if access.Namespace.Deleting {
			continue
		}
		agents, err := p.open(access)
		if err != nil {
			// A namespace whose stores are not open yet is listed once they are.
			logger.Warn(ctx, "Left a namespace out of the A2A AI Catalog", tag.Name(access.Namespace.Name), tag.Error(err))
			continue
		}
		namespaces = append(namespaces, agents)
	}
	return namespaces, nil
}

// open returns the agents of the namespace of access, served by the namespace's
// API.
func (p a2aNamespaces) open(access namespaceaccess.Access) (a2ainbound.Namespace, error) {
	target, ok := p.api.namespaceAPIs(access.Namespace)
	if !ok {
		return a2ainbound.Namespace{}, fmt.Errorf("namespace %s is not open yet", access.Namespace.Name)
	}
	return p.namespace(target, &access)
}

// namespace returns the agents that target serves. access is the caller's
// access to target's namespace while namespaces are on, and nil otherwise.
func (p a2aNamespaces) namespace(target *API, access *namespaceaccess.Access) (a2ainbound.Namespace, error) {
	registry, err := target.a2aRegistry()
	if err != nil {
		return a2ainbound.Namespace{}, err
	}
	var name string
	if access != nil {
		name = access.Namespace.Name
	}
	return a2ainbound.Namespace{
		Name:     name,
		Registry: registry,
		Backend:  a2aBackend{api: target, access: access, admitting: p.admitting},
	}, nil
}

// a2aRegistry returns the publishing files of the API's namespace. It is
// built on first use and lives as long as the API.
func (a *API) a2aRegistry() (*a2apub.Registry, error) {
	a.a2aOnce.Do(func() {
		dir, err := a.config.NamespaceA2ADir(a.dagRunMgr.Namespace())
		if err != nil {
			a.a2aErr = fmt.Errorf("find the A2A publishing folder: %w", err)
			return
		}
		// identify names the path that a publishing file's DAG reference
		// finds, the DAG file it resolves to, and where its runs are stored.
		// The registry reads within one DAG lookup scope, so the lookups of a
		// request share one walk of the DAG directory.
		identify := func(ctx context.Context, name string) (string, string, string, error) {
			entry, err := a.dagRepository.Locate(ctx, name)
			if err != nil {
				return "", "", "", err
			}
			dag, err := a.dagRepository.GetMetadata(ctx, name)
			if err != nil {
				return entry, "", "", err
			}
			return entry, dag.Location, filedagrun.DAGDirName(a.config.Paths.DAGRunsDir, dag.Name), nil
		}
		a.a2aAgents = a2apub.New(dir, a2apub.ValidatingResolver(a.loadA2ADAG), identify)
	})
	return a.a2aAgents, a.a2aErr
}

// loadA2ADAG loads the DAG that a publishing file names, as a REST enqueue
// loads it. While namespaces are on, a library DAG publishes nothing, since
// its runs cannot be queued.
func (a *API) loadA2ADAG(ctx context.Context, name string) (*ir.DAG, error) {
	dag, err := a.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{})
	if err != nil {
		return nil, err
	}
	if a.namespaceRequests != nil && a.config.Paths.AltDAGsDir != "" && dag.Location != "" && a.inLibraryDir(dag.Location) {
		return nil, a2apub.LibraryDAGError(dag.Location)
	}
	return dag, nil
}
