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
type projectWebhooks struct {
	root *Scheduler

	mu sync.Mutex
	// known holds each unit's webhooks as last read, so a unit whose
	// webhooks cannot be read keeps its URLs in the relay's set.
	known map[*Scheduler][]*auth.Webhook
}

func newProjectWebhooks(root *Scheduler) *projectWebhooks {
	return &projectWebhooks{root: root, known: make(map[*Scheduler][]*auth.Webhook)}
}

// owners returns the schedulers whose webhooks the relay holds, the root's
// first.
func (p *projectWebhooks) owners() []*Scheduler {
	owners := []*Scheduler{p.root}
	for _, r := range p.root.units.snapshot() {
		if r.scheduler.webhooks != nil {
			owners = append(owners, r.scheduler)
		}
	}
	return owners
}

// ListComplete returns the webhooks of every project. When the root's
// cannot be read it fails, so the relay keeps its set; a unit whose
// webhooks cannot be read contributes those it had when last read.
func (p *projectWebhooks) ListComplete(ctx context.Context) ([]*auth.Webhook, error) {
	all, err := p.root.webhooks.ListComplete(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	known := make(map[*Scheduler][]*auth.Webhook)
	for _, owner := range p.owners()[1:] {
		webhooks, err := owner.webhooks.ListComplete(ctx)
		if err != nil {
			last, read := p.known[owner]
			if !read {
				// A set without the project's URLs would drop what waits
				// for them, so the relay keeps its set.
				return nil, fmt.Errorf("project %s: %w", owner.projectName(), err)
			}
			logger.Warn(ctx, "Public webhooks: a project's webhooks could not be read; the relay keeps its URLs as last read",
				slog.String("project", owner.projectName()), tag.Error(err))
			webhooks = last
		}
		known[owner] = webhooks
		all = append(all, webhooks...)
	}
	p.known = known
	return all, nil
}

func (p *projectWebhooks) GetByID(ctx context.Context, id string) (*auth.Webhook, error) {
	wh, _, err := p.find(ctx, id)
	return wh, err
}

// find returns the webhook with the given ID and the scheduler of its
// project. A project whose webhooks cannot be read keeps no other
// project's webhook from being found; its error is returned only when no
// project has the webhook.
func (p *projectWebhooks) find(ctx context.Context, id string) (*auth.Webhook, *Scheduler, error) {
	var errs []error
	for _, owner := range p.owners() {
		wh, err := owner.webhooks.GetByID(ctx, id)
		switch {
		case err == nil:
			return wh, owner, nil
		case !errors.Is(err, auth.ErrWebhookNotFound):
			errs = append(errs, fmt.Errorf("project %s: %w", owner.projectName(), err))
		}
	}
	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}
	return nil, nil, auth.ErrWebhookNotFound
}

// inProject runs fn with what queues the runs of wh's project, while that
// project's scheduler serves deliveries: a unit that stops waits for fn,
// so its project is released only once no delivery writes to it.
func (p *projectWebhooks) inProject(ctx context.Context, wh *auth.Webhook, fn func(context.Context, *webhookRuns) error) error {
	_, owner, err := p.find(ctx, wh.ID)
	if err != nil {
		return fmt.Errorf("find the project of the webhook: %w", err)
	}
	ctx = inProjectEvents(ctx, owner)
	owner.relayMu.RLock()
	defer owner.relayMu.RUnlock()
	if owner.relayDone {
		return fmt.Errorf("find the project of the webhook: %w", auth.ErrWebhookNotFound)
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
