// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudrelay"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// The scheduler holds one relay connection for the public webhook URLs of
// every project it schedules: one connection per unit would open several,
// all writing the one relay status the server shows.
//
//	relay ── set: the public webhooks of the default project and of
//	   │          every running unit
//	   └──── delivery ──▶ the scheduler of the project whose webhook
//	                      took it queues the run

// newPublicWebhooks creates the service that holds the public webhook URLs
// of webhooks, starting their runs through runs, or nil when deps leave
// the feature out.
func newPublicWebhooks(cfg *config.Config, deps Dependencies, webhooks publicwebhook.Webhooks, runs publicwebhook.Runs) *publicwebhook.Service {
	if deps.Webhooks == nil || deps.PublicWebhookStore == nil || deps.CloudCredentials == nil {
		return nil
	}
	return publicwebhook.New(publicwebhook.Config{
		Credentials:    deps.CloudCredentials,
		Webhooks:       webhooks,
		Store:          deps.PublicWebhookStore,
		Runs:           runs,
		Hello:          cloudrelay.Hello{Name: serverName(cfg), Version: config.Version},
		MaxPayloadSize: cfg.Webhooks.MaxPayloadSize,
	})
}

// serverName names the server to the relay as the license does.
func serverName(cfg *config.Config) string {
	if cfg.License.ServerName != "" {
		return cfg.License.ServerName
	}
	hostname, _ := os.Hostname()
	return hostname
}

// webhookRuns returns what queues the runs of the scheduler's project that
// public webhook deliveries ask for.
func (s *Scheduler) webhookRuns() *webhookRuns {
	return &webhookRuns{
		config:           s.config,
		scope:            s.scope,
		dagRepository:    s.dagRepository,
		dagRunRepository: s.dagRunRepository,
		queueStore:       s.queueStore,
		dagExecutor:      s.dagExecutor,
	}
}

// webhookRuns queues the runs public webhook deliveries ask for in one
// project.
type webhookRuns struct {
	config           *config.Config
	scope            scope
	dagRepository    *persis.DAGRepository
	dagRunRepository *persis.DAGRunRepository
	queueStore       queuedomain.QueueStore
	dagExecutor      *DAGExecutor
}

func (r *webhookRuns) DAG(ctx context.Context, wh *auth.Webhook) (*ir.DAG, error) {
	return r.dagRepository.GetDetails(ctx, wh.DAGName, persis.DAGLoadOptions{})
}

func (r *webhookRuns) Queued(ctx context.Context, _ *auth.Webhook, dag *ir.DAG) (int, error) {
	return r.queueStore.Len(ctx, dag.ProcGroup())
}

func (r *webhookRuns) Enqueue(ctx context.Context, wh *auth.Webhook, dag *ir.DAG, runID, params string) error {
	profileName, err := r.dagExecutor.defaultProfileName(ctx, wh.DAGName, dag)
	switch {
	case errors.Is(err, profile.ErrInvalidName), errors.Is(err, profile.ErrNotFound),
		errors.Is(err, profile.ErrDisabled), errors.Is(err, errInvalidWorkspaceLabel):
		return fmt.Errorf("%w: %w", publicwebhook.ErrInvalidRun, err)
	case err != nil:
		return fmt.Errorf("failed to resolve DAG profile: %w", err)
	}
	return EnqueueWebhookRun(
		ctx,
		r.dagRunRepository,
		r.queueStore,
		r.scope.logDir,
		r.scope.artifactDir,
		r.scope.baseConfig,
		r.scope.workspaceBaseConfigDir,
		r.scope.dagsDir,
		wh.DAGName,
		dag,
		runID,
		params,
		profileName,
		time.Now(),
	)
}

// projectWebhooks reaches the webhooks, and queues the runs, of every
// project the scheduler schedules: its own and each running unit's.
//
// A registered project whose unit is not running now, as while it
// restarts or its stores fail to open, keeps its URLs in the relay's set
// as last read, and its deliveries wait at the relay. A project the
// registry drops or marks deleting leaves the set, as does one missing
// before its webhooks were read.
type projectWebhooks struct {
	root *Scheduler

	mu sync.Mutex
	// known holds, by project ID, each unit's webhooks as last read.
	known map[string][]*auth.Webhook
	// projectOf maps the ID of each webhook in the last set to the ID of
	// its project, "" for the root's.
	projectOf map[string]string
}

func newProjectWebhooks(root *Scheduler) *projectWebhooks {
	return &projectWebhooks{
		root:      root,
		known:     make(map[string][]*auth.Webhook),
		projectOf: make(map[string]string),
	}
}

// running returns, by project ID, the units whose webhooks the relay
// holds.
func (p *projectWebhooks) running() map[string]*Scheduler {
	running := make(map[string]*Scheduler)
	for id, r := range p.root.units.snapshot() {
		if r.scheduler.webhooks != nil {
			running[id] = r.scheduler
		}
	}
	return running
}

// ListComplete returns the webhooks of every project. It fails, so the
// relay keeps its set, while the root's webhooks cannot be read, or a
// project the scheduler is to run has webhooks never read: a set without
// a project's URLs drops what waits for them.
func (p *projectWebhooks) ListComplete(ctx context.Context) ([]*auth.Webhook, error) {
	all, err := p.root.webhooks.ListComplete(ctx)
	if err != nil {
		return nil, err
	}
	projectOf := make(map[string]string, len(all))
	for _, wh := range all {
		projectOf[wh.ID] = ""
	}
	running := p.running()
	p.mu.Lock()
	defer p.mu.Unlock()
	known := make(map[string][]*auth.Webhook)
	for id, owner := range running {
		webhooks, err := owner.webhooks.ListComplete(ctx)
		if err != nil {
			last, read := p.known[id]
			if !read {
				return nil, fmt.Errorf("project %s: %w", owner.projectName(), err)
			}
			logger.Warn(ctx, "Public webhooks: a project's webhooks could not be read; the relay keeps its URLs as last read",
				slog.String("project", owner.projectName()), tag.Error(err))
			webhooks = last
		}
		known[id] = webhooks
	}
	for _, id := range p.root.units.awaited() {
		if _, read := known[id]; read {
			continue
		}
		last, read := p.known[id]
		if !read {
			return nil, fmt.Errorf("the webhooks of project %s were not read yet", id)
		}
		known[id] = last
	}
	for id, last := range p.known {
		if _, read := known[id]; !read && p.root.units.wants(id) {
			known[id] = last
		}
	}
	for id, webhooks := range known {
		for _, wh := range webhooks {
			projectOf[wh.ID] = id
		}
		all = append(all, webhooks...)
	}
	p.known, p.projectOf = known, projectOf
	return all, nil
}

// GetByID reads the webhook with the given ID from its project's store
// alone.
func (p *projectWebhooks) GetByID(ctx context.Context, id string) (*auth.Webhook, error) {
	owner, err := p.ownerOf(id)
	if err != nil {
		return nil, err
	}
	return owner.webhooks.GetByID(ctx, id)
}

// ownerOf returns the scheduler of the project of the webhook with the
// given ID, by the last set. A webhook of a project whose unit does not
// run now is reported unavailable; one not in the set is looked for in
// the root's project.
func (p *projectWebhooks) ownerOf(id string) (*Scheduler, error) {
	p.mu.Lock()
	projectID, ok := p.projectOf[id]
	p.mu.Unlock()
	if !ok || projectID == "" {
		return p.root, nil
	}
	if owner := p.running()[projectID]; owner != nil {
		return owner, nil
	}
	return nil, publicwebhook.ErrUnavailable
}

// inProject runs fn with what queues the runs of wh's project, while that
// project's scheduler serves deliveries: a unit that stops waits for fn,
// so its project is released only once no delivery writes to it. A
// project that does not serve deliveries now is reported unavailable.
func (p *projectWebhooks) inProject(ctx context.Context, wh *auth.Webhook, fn func(context.Context, *webhookRuns) error) error {
	owner, err := p.ownerOf(wh.ID)
	if err != nil {
		return err
	}
	ctx = inProjectEvents(ctx, owner)
	owner.relayMu.RLock()
	defer owner.relayMu.RUnlock()
	if owner.relayDone {
		return fmt.Errorf("the webhook's project stopped: %w", publicwebhook.ErrUnavailable)
	}
	return fn(ctx, owner.webhookRuns())
}

// inProjectEvents returns ctx recording run events in owner's project,
// or none when owner keeps none.
func inProjectEvents(ctx context.Context, owner *Scheduler) context.Context {
	source, ok := eventstore.SourceFromContext(ctx)
	switch {
	case !ok:
		return ctx
	case owner.events == nil:
		return eventstore.WithoutService(ctx)
	default:
		return eventstore.WithContext(ctx, owner.events, source)
	}
}

func (p *projectWebhooks) DAG(ctx context.Context, wh *auth.Webhook) (dag *ir.DAG, err error) {
	err = p.inProject(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		dag, err = runs.DAG(ctx, wh)
		return err
	})
	return dag, err
}

func (p *projectWebhooks) Queued(ctx context.Context, wh *auth.Webhook, dag *ir.DAG) (queued int, err error) {
	err = p.inProject(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		queued, err = runs.Queued(ctx, wh, dag)
		return err
	})
	return queued, err
}

func (p *projectWebhooks) Enqueue(ctx context.Context, wh *auth.Webhook, dag *ir.DAG, runID, params string) error {
	return p.inProject(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		return runs.Enqueue(ctx, wh, dag, runID, params)
	})
}

// endRelay makes the scheduler serve no more deliveries, once those under
// way have returned.
func (s *Scheduler) endRelay() {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	s.relayDone = true
}
