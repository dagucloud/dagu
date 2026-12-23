// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudrelay"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// The scheduler holds one relay connection for the public webhook URLs of
// every namespace it schedules: one connection per unit would open several,
// all writing the one relay status the server shows.
//
//	relay ── set: the public webhooks of the default namespace and of
//	   │          every running unit
//	   └──── delivery ──▶ the scheduler of the namespace whose webhook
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

// webhookRuns returns what queues the runs of the scheduler's namespace that
// public webhook deliveries ask for.
func (s *Scheduler) webhookRuns() *webhookRuns {
	return &webhookRuns{
		config:           s.config,
		scope:            s.scope,
		dagRepository:    s.dagRepository,
		dagRunRepository: s.dagRunRepository,
		queueStore:       s.queueStore,
		dagExecutor:      s.dagExecutor,
		libraryDAG:       s.libraryDAG,
	}
}

// webhookRuns queues the runs public webhook deliveries ask for in one
// namespace.
type webhookRuns struct {
	config           *config.Config
	scope            scope
	dagRepository    *persis.DAGRepository
	dagRunRepository *persis.DAGRunRepository
	queueStore       queuedomain.QueueStore
	dagExecutor      *DAGExecutor
	// libraryDAG reports whether a DAG file is a library DAG; nil reports
	// none.
	libraryDAG func(ctx context.Context, path string) (bool, error)
}

// DAG loads the DAG wh starts. A webhook never reaches a library DAG, as
// a webhook URL does not: one the name finds is then not found.
func (r *webhookRuns) DAG(ctx context.Context, wh *auth.Webhook) (*ir.DAG, error) {
	dag, err := r.dagRepository.GetDetails(ctx, wh.DAGName, persis.DAGLoadOptions{})
	if err != nil {
		return nil, err
	}
	if r.libraryDAG != nil && dag.Location != "" {
		library, err := r.libraryDAG(ctx, dag.Location)
		if err != nil {
			return nil, err
		}
		if library {
			return nil, fmt.Errorf("%w: %s is a library DAG", persis.ErrDAGNotFound, dag.Location)
		}
	}
	return dag, nil
}

// Started uses the same run key as enqueue, even after the delivery has
// fallen out of the webhook's short activity log.
func (r *webhookRuns) Started(ctx context.Context, wh *auth.Webhook, runID string) (bool, error) {
	dag, err := r.DAG(ctx, wh)
	if errors.Is(err, persis.ErrDAGNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	attempt, err := r.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, runID))
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return false, err
	}
	return status.DAGDefinitionID() == wh.DAGName && status.CreatedAt >= wh.CreatedAt.UnixMilli() &&
		(status.TriggerType == ir.TriggerTypeWebhook || status.TriggerType == ir.TriggerTypeRetry), nil
}

// Queued counts the runs waiting on dag's queue. A DAG whose runs resolve
// their own queues has no one queue, so its runs waiting on any queue count.
func (r *webhookRuns) Queued(ctx context.Context, _ *auth.Webhook, dag *ir.DAG) (int, error) {
	if !dag.QueuePerRun() {
		return r.queueStore.Len(ctx, dag.ProcGroup())
	}
	items, err := queuedItemsOfDAG(ctx, r.queueStore, dag)
	return len(items), err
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

// namespaceWebhooks reaches the webhooks, and queues the runs, of every
// namespace the scheduler schedules: its own and each running unit's.
//
// A registered namespace whose unit is not running now, as while it
// restarts, its stores fail to open, or it is marked deleting, which a
// delete may undo, keeps its URLs in the relay's set as last read, and
// its deliveries wait at the relay. A namespace the registry drops leaves
// the set, as does one missing before its webhooks were read.
type namespaceWebhooks struct {
	root *Scheduler

	mu sync.Mutex
	// known holds, by namespace ID, each unit's webhooks as last read.
	known map[string][]*auth.Webhook
	// namespaceOf maps the ID of each webhook in the last set to the ID of
	// its namespace, "" for the root's.
	namespaceOf map[string]string
}

func newNamespaceWebhooks(root *Scheduler) *namespaceWebhooks {
	return &namespaceWebhooks{
		root:        root,
		known:       make(map[string][]*auth.Webhook),
		namespaceOf: make(map[string]string),
	}
}

// running returns, by namespace ID, the units whose webhooks the relay
// holds.
func (p *namespaceWebhooks) running() map[string]*Scheduler {
	running := make(map[string]*Scheduler)
	for id, r := range p.root.units.current() {
		if r.scheduler.webhooks != nil {
			running[id] = r.scheduler
		}
	}
	return running
}

// ListComplete returns the webhooks of every namespace. It fails, so the
// relay keeps its set, while the root's webhooks cannot be read, or a
// namespace the scheduler is to run has webhooks never read: a set without
// a namespace's URLs drops what waits for them. Each namespace's read is kept
// for the next call, also when this one fails.
func (p *namespaceWebhooks) ListComplete(ctx context.Context) ([]*auth.Webhook, error) {
	all, err := p.root.webhooks.ListComplete(ctx)
	if err != nil {
		return nil, err
	}
	// The stores are read without p.mu, so a slow one holds back no
	// delivery.
	read := make(map[string][]*auth.Webhook)
	var failed []string
	for id, owner := range p.running() {
		webhooks, err := owner.webhooks.ListComplete(ctx)
		if err != nil {
			logger.Warn(ctx, "Public webhooks: a namespace's webhooks could not be read; the relay keeps its URLs as last read",
				slog.String("namespace", owner.namespaceName()), tag.Error(err))
			failed = append(failed, id)
			continue
		}
		read[id] = webhooks
	}
	awaited := p.root.units.awaited()

	p.mu.Lock()
	defer p.mu.Unlock()
	maps.Copy(p.known, read)
	for _, id := range slices.Concat(failed, awaited) {
		if _, ok := p.known[id]; !ok {
			return nil, fmt.Errorf("the webhooks of namespace %s were not read yet", id)
		}
	}
	namespaceOf := make(map[string]string, len(all))
	for _, wh := range all {
		namespaceOf[wh.ID] = ""
	}
	for id, webhooks := range p.known {
		if _, registered := p.root.units.registration(id); !registered {
			delete(p.known, id)
			continue
		}
		for _, wh := range webhooks {
			namespaceOf[wh.ID] = id
		}
		all = append(all, webhooks...)
	}
	p.namespaceOf = namespaceOf
	return all, nil
}

// GetByID reads the webhook with the given ID from its namespace's store
// alone.
func (p *namespaceWebhooks) GetByID(ctx context.Context, id string) (*auth.Webhook, error) {
	owner, err := p.ownerOf(ctx, id)
	if err != nil {
		return nil, err
	}
	return owner.webhooks.GetByID(ctx, id)
}

// ownerOf returns the scheduler of the namespace of the webhook with the
// given ID, by the last set. A webhook of a namespace whose unit does not
// run now is reported unavailable. One not in the set belongs to the
// root's namespace only when the root's store has it, so a delivery
// authorized by a namespace dropped since never runs in the root's.
func (p *namespaceWebhooks) ownerOf(ctx context.Context, id string) (*Scheduler, error) {
	p.mu.Lock()
	namespaceID, ok := p.namespaceOf[id]
	p.mu.Unlock()
	switch {
	case ok && namespaceID == "":
		return p.root, nil
	case ok:
		switch r, registered := p.root.units.registration(namespaceID); {
		case !registered:
			return nil, auth.ErrWebhookNotFound
		case r.deleting:
			// The delete may still be refused, so the delivery waits.
			return nil, publicwebhook.ErrUnavailable
		}
		if r, running := p.root.units.current()[namespaceID]; running && r.scheduler.webhooks != nil {
			return r.scheduler, nil
		}
		return nil, publicwebhook.ErrUnavailable
	}
	if _, err := p.root.webhooks.GetByID(ctx, id); err != nil {
		return nil, err
	}
	return p.root, nil
}

// inNamespace runs fn with what queues the runs of wh's namespace, while that
// namespace's scheduler serves deliveries: a unit that stops waits for fn,
// so its namespace is released only once no delivery writes to it. A
// namespace that does not serve deliveries now is reported unavailable.
func (p *namespaceWebhooks) inNamespace(ctx context.Context, wh *auth.Webhook, fn func(context.Context, *webhookRuns) error) error {
	owner, err := p.ownerOf(ctx, wh.ID)
	if err != nil {
		return err
	}
	ctx = inNamespaceEvents(ctx, owner)
	owner.relayMu.RLock()
	defer owner.relayMu.RUnlock()
	if owner.relayDone {
		return fmt.Errorf("the webhook's namespace stopped: %w", publicwebhook.ErrUnavailable)
	}
	return fn(ctx, owner.webhookRuns())
}

// inNamespaceEvents returns ctx recording run events in owner's namespace,
// or none when owner keeps none.
func inNamespaceEvents(ctx context.Context, owner *Scheduler) context.Context {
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

func (p *namespaceWebhooks) DAG(ctx context.Context, wh *auth.Webhook) (dag *ir.DAG, err error) {
	err = p.inNamespace(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		dag, err = runs.DAG(ctx, wh)
		return err
	})
	return dag, err
}

func (p *namespaceWebhooks) Started(ctx context.Context, wh *auth.Webhook, runID string) (started bool, err error) {
	err = p.inNamespace(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		started, err = runs.Started(ctx, wh, runID)
		return err
	})
	return started, err
}

func (p *namespaceWebhooks) Queued(ctx context.Context, wh *auth.Webhook, dag *ir.DAG) (queued int, err error) {
	err = p.inNamespace(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
		queued, err = runs.Queued(ctx, wh, dag)
		return err
	})
	return queued, err
}

func (p *namespaceWebhooks) Enqueue(ctx context.Context, wh *auth.Webhook, dag *ir.DAG, runID, params string) error {
	return p.inNamespace(ctx, wh, func(ctx context.Context, runs *webhookRuns) error {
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
