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
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/service/projectaccess"
)

// A2AProjects returns the projects whose agents A2A requests reach. While
// projects are off, it serves the API's own DAGs. While they are on, it
// serves each project the caller can see through that project's API, with
// the caller's role there.
func (a *API) A2AProjects() a2ainbound.Projects {
	return a2aProjects{api: a, admitting: &a2aAdmissions{held: map[string]*a2aHold{}}}
}

type a2aProjects struct {
	api       *API
	admitting *a2aAdmissions
}

func (p a2aProjects) Get(ctx context.Context, name string) (a2ainbound.Project, error) {
	a := p.api
	if a.projectRequests == nil {
		if name != "" {
			return a2ainbound.Project{}, a2ainbound.ErrAgentNotFound
		}
		return p.project(a, nil)
	}
	access, err := a.projectAccessFor(ctx, cmp.Or(name, project.DefaultName))
	var apiErr *Error
	switch {
	case errors.Is(err, errAuthRequired), errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusNotFound:
		return a2ainbound.Project{}, a2ainbound.ErrAgentNotFound
	case err != nil:
		return a2ainbound.Project{}, err
	case access.Project.Deleting:
		return a2ainbound.Project{}, a2ainbound.ErrAgentNotFound
	}
	return p.open(access)
}

func (p a2aProjects) List(ctx context.Context) ([]a2ainbound.Project, error) {
	a := p.api
	if a.projectRequests == nil {
		agents, err := p.project(a, nil)
		if err != nil {
			return nil, err
		}
		return []a2ainbound.Project{agents}, nil
	}
	user, err := a.projectCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.projectRequests.List(ctx, user)
	if err != nil {
		return nil, err
	}
	projects := make([]a2ainbound.Project, 0, len(visible))
	for _, access := range visible {
		if access.Project.Deleting {
			continue
		}
		agents, err := p.open(access)
		if err != nil {
			// A project whose stores are not open yet is listed once they are.
			logger.Warn(ctx, "Left a project out of the A2A AI Catalog", tag.Name(access.Project.Name), tag.Error(err))
			continue
		}
		projects = append(projects, agents)
	}
	return projects, nil
}

// open returns the agents of the project of access, served by the project's
// API.
func (p a2aProjects) open(access projectaccess.Access) (a2ainbound.Project, error) {
	target, ok := p.api.projectAPIs(access.Project)
	if !ok {
		return a2ainbound.Project{}, fmt.Errorf("project %s is not open yet", access.Project.Name)
	}
	return p.project(target, &access)
}

// project returns the agents that target serves. access is the caller's
// access to target's project while projects are on, and nil otherwise.
func (p a2aProjects) project(target *API, access *projectaccess.Access) (a2ainbound.Project, error) {
	registry, err := target.a2aRegistry()
	if err != nil {
		return a2ainbound.Project{}, err
	}
	var name string
	if access != nil {
		name = access.Project.Name
	}
	return a2ainbound.Project{
		Name:     name,
		Registry: registry,
		Backend:  a2aBackend{api: target, access: access, admitting: p.admitting},
	}, nil
}

// a2aRegistry returns the publishing files of the API's project. It is
// built on first use and lives as long as the API.
func (a *API) a2aRegistry() (*a2apub.Registry, error) {
	a.a2aOnce.Do(func() {
		dir, err := a.config.ProjectA2ADir(a.dagRunMgr.Project())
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
// loads it. While projects are on, a library DAG publishes nothing, since
// its runs cannot be queued.
func (a *API) loadA2ADAG(ctx context.Context, name string) (*ir.DAG, error) {
	dag, err := a.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{})
	if err != nil {
		return nil, err
	}
	if a.projectRequests != nil && a.config.Paths.AltDAGsDir != "" && dag.Location != "" && a.inLibraryDir(dag.Location) {
		return nil, fmt.Errorf("%s is a library DAG, which cannot be published since its runs cannot be queued: publish a DAG of the project instead",
			dag.Location)
	}
	return dag, nil
}
