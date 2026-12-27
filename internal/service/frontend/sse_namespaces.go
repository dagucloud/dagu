// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
)

// Each stream serves one namespace, as each REST request does:
//
//	stream ?namespace=infra ──▶ resolveStreamNamespace: the caller's access,
//	                          the namespace's API, scope = namespace ID
//	topics ──▶ each fetch resolves the namespace again and reads on its API
//	           with the caller's role there (streamFetch)
//	first topic of a scope ──▶ namespaceStreams.watch: the namespace's file
//	                           and run-event wakes, until its last topic
//	each heartbeat ──▶ recheckStream: lost access ends the namespace topics,
//	                   lost credentials close the stream
//
// The check of the credentials also runs while namespaces are off.
//
// The default namespace's topics have the empty scope, which the server's own
// file and run-event wakes serve. The topics of every namespace, whatever
// namespace their stream serves, have sse.EveryNamespaceScope: while one is
// open, the run events of every namespace are read. A namespace's run events
// are read once, however many watches need them.

// streamNamespaceKey holds the name of the namespace a stream serves, as the
// stream named it.
type streamNamespaceKey struct{}

// inStreamNamespace returns the API of the namespace of the stream of ctx and
// ctx carrying the caller's access to it. The caller and its access are
// read again for each call, so a fetch never reads with a grant the caller
// has lost. While the API's NamespacesEnabled is false, it returns the API and
// ctx unchanged.
func (srv *Server) inStreamNamespace(ctx context.Context) (*apiv1.API, context.Context, error) {
	ctx, err := asStreamCaller(ctx)
	if err != nil {
		return nil, ctx, err
	}
	name, _ := ctx.Value(streamNamespaceKey{}).(string)
	target, scoped, err := srv.apiV1.InNamespace(ctx, name, false)
	if err != nil {
		return nil, ctx, apiErrorText(err)
	}
	return target, scoped, nil
}

// asStreamCaller returns ctx carrying the caller of its stream as the
// stream's credentials authenticate it now. Without a stream caller, it
// returns ctx unchanged.
func asStreamCaller(ctx context.Context) (context.Context, error) {
	caller, ok := ctx.Value(streamCallerKey{}).(*streamCaller)
	if !ok {
		return ctx, nil
	}
	user, err := caller.current(ctx)
	if err != nil {
		return ctx, err
	}
	return authmodel.WithUser(ctx, user), nil
}

// streamFetch returns a fetcher that reads with the API of the stream's
// namespace.
func (srv *Server) streamFetch(fetch func(*apiv1.API, context.Context, string) (any, error)) sse.FetchFunc {
	return func(ctx context.Context, identifier string) (any, error) {
		target, scoped, err := srv.inStreamNamespace(ctx)
		if err != nil {
			return nil, err
		}
		return fetch(target, scoped, identifier)
	}
}

// redactRemoteStreamDAG masks the env values of a remote dag topic payload
// unless the stream's caller may read them. Local namespace grants do not apply
// to a remote node.
func (srv *Server) redactRemoteStreamDAG(ctx context.Context, payload []byte) ([]byte, error) {
	ctx, err := asStreamCaller(ctx)
	if err != nil {
		return nil, err
	}
	return srv.apiV1.RedactRemoteDAGEnv(ctx, payload)
}

// streamValidate returns a validator that checks with the API of the
// stream's namespace.
func (srv *Server) streamValidate(validate func(*apiv1.API, context.Context, string) error) sse.TopicValidator {
	return func(ctx context.Context, identifier string) error {
		target, scoped, err := srv.inStreamNamespace(ctx)
		if err != nil {
			return err
		}
		return validate(target, scoped, identifier)
	}
}

// streamCallerRecheck is how long a stream reuses the caller it last
// authenticated, which bounds how long a revoked credential or grant still
// reads.
const streamCallerRecheck = 10 * time.Second

// errStreamCallerGone is the error of a fetch or check whose caller no
// longer authenticates.
var errStreamCallerGone = fmt.Errorf("%w: sign in again and reopen the stream", sse.ErrUnauthenticated)

type (
	streamCallerKey  struct{}
	streamCaptureKey struct{}
)

// streamCaller authenticates the caller of a stream again with the
// credentials of the request that opened it, as a new request would.
type streamCaller struct {
	request      *http.Request
	authenticate http.Handler

	mu        sync.Mutex
	user      *authmodel.User
	checkedAt time.Time
}

// current returns the caller as the stream's credentials authenticate it,
// reusing the last answer for streamCallerRecheck. ctx carries the user
// that opened the stream.
func (c *streamCaller) current(ctx context.Context) (*authmodel.User, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checkedAt.IsZero() || time.Since(c.checkedAt) >= streamCallerRecheck {
		c.check()
	}
	return c.answer(ctx)
}

// fresh returns the caller as the stream's credentials authenticate it now.
// ctx carries the user that opened the stream.
func (c *streamCaller) fresh(ctx context.Context) (*authmodel.User, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.check()
	return c.answer(ctx)
}

// check authenticates the caller again. The caller holds mu.
func (c *streamCaller) check() {
	var user *authmodel.User
	req := c.request.WithContext(context.WithValue(c.request.Context(), streamCaptureKey{}, &user))
	c.authenticate.ServeHTTP(discardResponse{header: http.Header{}}, req)
	c.user, c.checkedAt = user, time.Now()
}

// answer returns the last answer. Credentials that now authenticate a user
// other than the one that opened the stream, as a desktop socket bound to
// another account does, no longer authenticate the stream's caller.
func (c *streamCaller) answer(ctx context.Context) (*authmodel.User, error) {
	if c.user == nil {
		return nil, errStreamCallerGone
	}
	if opener, ok := authmodel.UserFromContext(ctx); ok && opener.ID != c.user.ID {
		return nil, errStreamCallerGone
	}
	return c.user, nil
}

// streamCallerMiddleware gives each stream request a streamCaller that runs
// authentication, the middlewares that authenticate the stream routes, on
// a copy of the request.
func streamCallerMiddleware(authentication ...func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	var authenticate http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if user, ok := authmodel.UserFromContext(r.Context()); ok {
			if captured, ok := r.Context().Value(streamCaptureKey{}).(**authmodel.User); ok {
				*captured = user
			}
		}
	})
	for _, middleware := range slices.Backward(authentication) {
		authenticate = middleware(authenticate)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caller := &streamCaller{
				request:      r.Clone(context.WithoutCancel(r.Context())),
				authenticate: authenticate,
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), streamCallerKey{}, caller)))
		})
	}
}

// discardResponse is the response of an authentication run again, which
// only its effect on the request's context is wanted from.
type discardResponse struct{ header http.Header }

func (d discardResponse) Header() http.Header       { return d.header }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}

// apiErrorText returns err with the message the API answers it with.
func apiErrorText(err error) error {
	if apiErr, ok := errors.AsType[*apiv1.Error](err); ok && apiErr.Message != "" {
		return errors.New(apiErr.Message)
	}
	return err
}

// resolveStreamNamespace resolves the namespace that the parameters of a stream
// name for the caller of ctx, as the API resolves the namespace of a request:
// without namespace, the default namespace.
func (srv *Server) resolveStreamNamespace(ctx context.Context, query url.Values) (string, context.Context, error) {
	names := query["namespace"]
	if len(names) > 1 {
		return "", ctx, fmt.Errorf("the namespace parameter is given %d times: give it once", len(names))
	}
	if _, ok := query["library"]; ok {
		return "", ctx, errors.New("the event stream does not take the library parameter: live updates of library DAGs are not served; remove library")
	}
	name := ""
	if len(names) == 1 {
		name = names[0]
	}
	target, _, err := srv.apiV1.InNamespace(ctx, name, false)
	if err != nil {
		return "", ctx, apiErrorText(err)
	}
	scope, ok := srv.topicScope(target)
	if !ok {
		return "", ctx, fmt.Errorf("namespace %q is unavailable: %w", name, errNamespaceStoresNotOpen)
	}
	return scope, context.WithValue(ctx, streamNamespaceKey{}, name), nil
}

// errNamespaceStoresNotOpen tells that a namespace resolved before the server
// opened its stores.
var errNamespaceStoresNotOpen = errors.New("its stores are not open yet; retry in a few seconds, and see the server log if this persists")

// topicScope returns the scope of the live-update topics of the namespace
// whose API is target: empty for the default namespace and while namespaces
// are off, and the namespace's ID otherwise. It reports false while the
// server has not opened the namespace's stores.
func (srv *Server) topicScope(target *apiv1.API) (string, bool) {
	if target == srv.apiV1 {
		return "", true
	}
	p, ok := srv.namespaceAPIs.namespaceOf(target)
	if !ok {
		return "", false
	}
	return p.ID, true
}

// watchMCPTopic opens a watch of topic among the live-update topics of the
// namespace whose API is target, for the MCP tool that waits for a change.
func (srv *Server) watchMCPTopic(target *apiv1.API, topic string) (*sse.TopicWatch, error) {
	if srv.sseMultiplexer == nil {
		return nil, errors.New("live updates are not running yet; retry in a few seconds")
	}
	scope, ok := srv.topicScope(target)
	if !ok {
		return nil, fmt.Errorf("the namespace is unavailable: %w", errNamespaceStoresNotOpen)
	}
	return srv.sseMultiplexer.WatchTopic(scope, topic)
}

// recheckStream checks that the stream of ctx still authenticates its
// caller, and, while namespaces are on, that the caller may still read the
// stream's namespace. An error tells the caller that its access ended and how
// to regain it; a failure to read the access is left to the next check.
func (srv *Server) recheckStream(ctx context.Context) error {
	caller, ok := ctx.Value(streamCallerKey{}).(*streamCaller)
	if !ok {
		return nil
	}
	user, err := caller.fresh(ctx)
	if err != nil {
		return err
	}
	// A stream whose namespace did not resolve serves no namespace topic.
	name, ok := ctx.Value(streamNamespaceKey{}).(string)
	if !ok {
		return nil
	}
	_, _, err = srv.apiV1.InNamespace(authmodel.WithUser(ctx, user), name, false)
	if apiErr, ok := errors.AsType[*apiv1.Error](err); ok && apiErr.HTTPStatus == http.StatusNotFound {
		if name == "" {
			name = namespace.DefaultName
		}
		return fmt.Errorf("access to namespace %q ended: it was revoked, or the namespace was deleted; ask an administrator for a grant, or sign in with an account that has one", name)
	}
	return nil
}

// namespaceStreams runs the file and run-event wakes of each namespace other
// than the default one while a stream serves topics of it.
type namespaceStreams struct {
	srv    *Server
	stores *persisfile.NamespaceStoreCache
	// wikiDir returns the directory of a namespace's wiki pages, or is nil
	// when the server serves no wiki.
	wikiDir func(context.Context, namespace.Namespace) (string, error)

	mu      sync.Mutex
	watches map[string]*namespaceWatch

	// followsMu guards follows and everyNamespace, and is held while a read
	// of run events starts or stops.
	followsMu sync.Mutex
	// follows holds the read of each namespace's run events, by namespace ID.
	follows map[string]*runEventFollow
	// everyNamespace holds, while a topic of every namespace is open, the
	// follow of each namespace's run events that it needs, by namespace ID.
	everyNamespace map[string]*runEventFollow
}

// runEventFollow is the read of one namespace's run events.
type runEventFollow struct {
	// users counts the watches that need the read.
	users int
	stop  func()
}

// namespaceWatch is the watch of one namespace's wakes.
type namespaceWatch struct {
	namespace namespace.Namespace
	end       func(error)

	// mu is held while the watch starts, so halt waits for a start and then
	// finds what it started.
	mu   sync.Mutex
	stop func()
}

// halt stops the wakes of the watch and its use of the namespace's stores
// and directories. It runs once; later calls do nothing.
func (w *namespaceWatch) halt() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
}

func newNamespaceStreams(srv *Server, stores *persisfile.NamespaceStoreCache, wikiDir func(context.Context, namespace.Namespace) (string, error)) *namespaceStreams {
	return &namespaceStreams{
		srv:     srv,
		stores:  stores,
		wikiDir: wikiDir,
		watches: make(map[string]*namespaceWatch),
		follows: make(map[string]*runEventFollow),
	}
}

// watch starts the wakes of the namespace with the ID id, the scope of its
// topics, or with sse.EveryNamespaceScope those of every namespace, and returns
// what stops them. end closes the namespace's topics.
func (p *namespaceStreams) watch(id string, end func(error)) func() {
	if id == sse.EveryNamespaceScope {
		return p.watchEveryNamespace()
	}
	// The watch is registered before the stores are looked up, so a delete
	// that closes them either shows here or calls changed, which finds the
	// watch.
	watch := &namespaceWatch{end: end}
	watch.mu.Lock()
	defer watch.mu.Unlock()
	p.mu.Lock()
	p.watches[id] = watch
	p.mu.Unlock()
	forget := func() {
		p.mu.Lock()
		if p.watches[id] == watch {
			delete(p.watches, id)
		}
		p.mu.Unlock()
	}
	ns, ok := p.namespace(id)
	stores, open := p.stores.Get(id)
	if !ok || !open {
		forget()
		// end must not run before watch returns.
		go end(p.closedError(id, ns, ok))
		return nil
	}
	p.mu.Lock()
	watch.namespace = ns
	p.mu.Unlock()

	srv := p.srv
	ctx, cancel := context.WithCancel(srv.sseMultiplexer.Context())
	stream, unfollow, err := p.openSources(ctx, ns, stores)
	if err != nil {
		cancel()
		forget()
		// A topic that file changes or run events wake would never read
		// again, so each topic ends with the reason rather than go stale.
		go end(fmt.Errorf("live updates of namespace %q stopped: %v; see the server log, then reopen the stream", ns.Name, err))
		return nil
	}
	var wg sync.WaitGroup
	if stream != nil {
		events, unsubscribe := stream.Subscribe(ctx)
		wg.Go(func() {
			defer stream.Shutdown()
			followAppEvents(ctx, stream.Subscribe, events, unsubscribe, func(event sse.AppEvent) {
				srv.wakeMultiplexedTopicsForAppEvent(id, event)
			})
		})
	}
	watch.stop = func() {
		cancel()
		wg.Wait()
		unfollow()
	}
	return func() {
		watch.halt()
		forget()
	}
}

// followAppEvents passes each file change of the subscription events to
// wake until ctx ends. A stream drops a subscription that falls behind a
// burst of changes, and the changes it dropped are unknown, so the follower
// subscribes again and passes a reset, which every file-backed topic reads
// again for.
func followAppEvents(
	ctx context.Context,
	subscribe func(context.Context) (<-chan sse.AppEvent, func()),
	events <-chan sse.AppEvent,
	unsubscribe func(),
	wake func(sse.AppEvent),
) {
	defer func() { unsubscribe() }()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if ok {
				wake(event)
				continue
			}
			if ctx.Err() != nil {
				return
			}
			events, unsubscribe = subscribe(ctx)
			wake(sse.AppEvent{Type: sse.AppEventTypeReset, Reason: "live updates fell behind a burst of file changes"})
		}
	}
}

// wakesInPlaceNamespaces reports whether a file change of the default
// namespace's directories reaches the namespaces migrated from a v2 workspace,
// whose DAG files and wiki pages may stay in those directories.
func wakesInPlaceNamespaces(eventType sse.AppEventType) bool {
	switch eventType {
	case sse.AppEventTypeDAGChanged, sse.AppEventTypeWiki, sse.AppEventTypeReset:
		return true
	case sse.AppEventTypeQueue, sse.AppEventTypeScheduler:
		// Queue and scheduler state are each namespace's own.
		return false
	case sse.AppEventTypeSharedQueue:
		// It wakes every namespace's queue topics apart.
		return false
	}
	return false
}

// inPlaceScopes returns the scopes of the watched namespaces that a migration
// made from a v2 workspace. Their DAG files and wiki pages may stay in place
// in the default namespace's directories, whose changes the server's own
// stream reports.
func (p *namespaceStreams) inPlaceScopes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var scopes []string
	for id, watch := range p.watches {
		if watch.namespace.MigratedFrom != "" {
			scopes = append(scopes, id)
		}
	}
	return scopes
}

// openAppStream opens the stream of the file changes of ns, or returns nil
// when the server watches no files.
func (p *namespaceStreams) openAppStream(ctx context.Context, ns namespace.Namespace, stores *persisfile.NamespaceStores) (*sse.AppStreamService, error) {
	if p.srv.appStream == nil {
		return nil, nil
	}
	paths := p.srv.config.Paths
	paths.DAGsDir = stores.Paths.DAGsDir
	paths.BaseConfig = stores.BaseConfig()
	paths.WikiDir = ""
	if p.wikiDir != nil {
		dir, err := p.wikiDir(ctx, ns)
		if err != nil {
			logger.Warn(ctx, "Failed to find a namespace's wiki directory for live updates", tag.Name(ns.Name), tag.Error(err))
		}
		paths.WikiDir = dir
	}
	stream, err := p.srv.appStream.ForNamespace(sse.AppStreamConfig{Paths: paths, Namespace: stores.Paths})
	if err != nil {
		logger.Warn(ctx, "Failed to watch a namespace's files for live updates", tag.Name(ns.Name), tag.Error(err))
		return nil, err
	}
	return stream, nil
}

// openSources opens the stream of the file changes of ns, nil while the
// server watches no files, and follows its run events until the returned
// unfollow is called. The error says which cannot be read.
func (p *namespaceStreams) openSources(ctx context.Context, ns namespace.Namespace, stores *persisfile.NamespaceStores) (*sse.AppStreamService, func(), error) {
	stream, err := p.openAppStream(ctx, ns, stores)
	if err != nil {
		return nil, nil, fmt.Errorf("its files cannot be watched (%v)", err)
	}
	p.followsMu.Lock()
	defer p.followsMu.Unlock()
	follow, err := p.followLocked(ctx, ns, stores)
	if err != nil {
		if stream != nil {
			stream.Shutdown()
		}
		return nil, nil, fmt.Errorf("its run events cannot be read (%v)", err)
	}
	var once sync.Once
	unfollow := func() {
		once.Do(func() {
			p.followsMu.Lock()
			defer p.followsMu.Unlock()
			p.unfollowLocked(ns.ID, follow)
		})
	}
	return stream, unfollow, nil
}

// followLocked starts reading the run events of ns, unless a watch reads
// them already, and returns the read, nil while the server records no run
// events. The caller holds followsMu and unfollows the read once it no
// longer needs it.
func (p *namespaceStreams) followLocked(ctx context.Context, ns namespace.Namespace, stores *persisfile.NamespaceStores) (*runEventFollow, error) {
	if p.srv.eventService == nil {
		return nil, nil
	}
	if follow, ok := p.follows[ns.ID]; ok {
		follow.users++
		return follow, nil
	}
	events, err := fileeventstore.New(stores.Paths.EventStoreDir)
	if err != nil {
		logger.Warn(ctx, "Failed to read a namespace's run events for live updates", tag.Name(ns.Name), tag.Error(err))
		return nil, err
	}
	readCtx, cancel := context.WithCancel(p.srv.sseMultiplexer.Context())
	stopFeed := p.startRunEventWakes(readCtx, ns, stores, events)
	follow := &runEventFollow{users: 1, stop: func() {
		cancel()
		stopFeed()
	}}
	p.follows[ns.ID] = follow
	return follow, nil
}

// unfollowLocked tells the read follow of the run events of the namespace
// with the ID id that one watch no longer needs it, and stops it once none
// does. The caller holds followsMu.
func (p *namespaceStreams) unfollowLocked(id string, follow *runEventFollow) {
	if follow == nil {
		return
	}
	if follow.users--; follow.users > 0 {
		return
	}
	if p.follows[id] == follow {
		delete(p.follows, id)
	}
	follow.stop()
}

// watchEveryNamespace reads the run events of every namespace until the
// returned stop is called, so that the topics of every namespace tell of
// their runs. The server reads the default namespace's at all times.
func (p *namespaceStreams) watchEveryNamespace() func() {
	p.followsMu.Lock()
	p.everyNamespace = make(map[string]*runEventFollow)
	p.followsMu.Unlock()
	namespaces, _ := p.stores.Namespaces()
	p.followEveryNamespace(namespaces)
	return func() {
		p.followsMu.Lock()
		defer p.followsMu.Unlock()
		for id, follow := range p.everyNamespace {
			p.unfollowLocked(id, follow)
		}
		p.everyNamespace = nil
	}
}

// followEveryNamespace, while a topic of every namespace is open, reads the run
// events of each of namespaces whose stores are open, and stops reading those
// of the others. A namespace whose run events cannot be read is tried again
// at the next change of the namespaces.
func (p *namespaceStreams) followEveryNamespace(namespaces []namespace.Namespace) {
	p.followsMu.Lock()
	defer p.followsMu.Unlock()
	if p.everyNamespace == nil {
		return
	}
	ctx := p.srv.sseMultiplexer.Context()
	open := make(map[string]struct{}, len(namespaces))
	for _, ns := range namespaces {
		if isDefaultNamespace(ns) {
			continue
		}
		stores, ok := p.stores.Get(ns.ID)
		if !ok {
			continue
		}
		open[ns.ID] = struct{}{}
		if _, ok := p.everyNamespace[ns.ID]; ok {
			continue
		}
		if follow, err := p.followLocked(ctx, ns, stores); err == nil {
			p.everyNamespace[ns.ID] = follow
		}
	}
	for id, follow := range p.everyNamespace {
		if _, ok := open[id]; !ok {
			delete(p.everyNamespace, id)
			p.unfollowLocked(id, follow)
		}
	}
}

// startRunEventWakes wakes the topics of ns that its run events reach, and
// tells the namespace's API of the runs they change, until ctx ends. The
// returned stop, called once ctx ended, tells the API that the events are no
// longer read: the next watch reads only the events after its start.
func (p *namespaceStreams) startRunEventWakes(ctx context.Context, ns namespace.Namespace, stores *persisfile.NamespaceStores, events *fileeventstore.Store) (stop func()) {
	var changed sse.DAGRunsChanged
	stop = func() {}
	if api, ok := p.srv.namespaceAPIs.get(ns); ok {
		current := func() (*apiv1.API, bool) { return p.srv.namespaceAPIs.get(ns) }
		feed := &runEventFeed{current: current, api: api}
		changed, stop = feed.changed, feed.stop
	}
	// The namespace's connection events, which its store records, change
	// what the badge counts.
	sse.StartDAGRunEventInvalidation(ctx, ns.ID, eventstore.New(events), p.srv.sseMultiplexer,
		stores.DAGRepository.SavedServiceDAGNames, changed, p.srv.connectionsChanged, slog.Default(), time.Second)
	return stop
}

// runEventFeed passes the runs that a namespace's run events change to the
// namespace's API until it stops. A save of the namespace's settings builds
// the API again, so each change goes to the API that serves the namespace
// then.
type runEventFeed struct {
	current func() (*apiv1.API, bool)

	mu sync.Mutex
	// api is the API told last.
	api     *apiv1.API
	stopped bool
}

func (f *runEventFeed) changed(changes []*eventstore.DAGRunStatusSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return
	}
	if api, ok := f.current(); ok {
		f.api = api
	}
	f.api.DAGRunsChanged(changes)
}

// stop tells the API that the events are no longer read. A read that ends
// after it reaches the API no more.
func (f *runEventFeed) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	f.api.ForgetRunEvents()
}

// changed ends the topics of each watched namespace whose stores the cache no
// longer holds: the namespace was deleted, or its stores closed. While a topic
// of every namespace is open, it starts and stops reading the run events of
// the namespaces that came and went.
func (p *namespaceStreams) changed(namespaces []namespace.Namespace) {
	p.mu.Lock()
	ended := make(map[string]*namespaceWatch)
	for id, watch := range p.watches {
		if _, open := p.stores.Get(id); !open {
			ended[id] = watch
		}
	}
	p.mu.Unlock()
	for id, watch := range ended {
		// The cache records the namespace released once this returns, so the
		// watch stops using its stores and directories first.
		watch.halt()
		ns, registered := findNamespace(namespaces, id)
		if !registered {
			// A deleted namespace leaves the registry; its name is the one
			// the watch knew.
			p.mu.Lock()
			ns = watch.namespace
			p.mu.Unlock()
		}
		// Ending the topics waits for their fetches, so they end apart from
		// the cache's call.
		go watch.end(p.closedError(id, ns, registered))
	}
	p.followEveryNamespace(namespaces)
}

// closedError is the error that closes the topics of a namespace whose stores
// are not open, in the words the API answers a request with.
func (p *namespaceStreams) closedError(id string, ns namespace.Namespace, registered bool) error {
	name := ns.Name
	if name == "" {
		name = id
	}
	if !registered || ns.Deleting {
		return fmt.Errorf("namespace %q not found", name)
	}
	return fmt.Errorf("namespace %q is unavailable: its stores are not open yet; retry in a few seconds, and see the server log if this persists", name)
}

// namespace returns the registered namespace with the ID id.
func (p *namespaceStreams) namespace(id string) (namespace.Namespace, bool) {
	namespaces, _ := p.stores.Namespaces()
	return findNamespace(namespaces, id)
}

func findNamespace(namespaces []namespace.Namespace, id string) (namespace.Namespace, bool) {
	for _, ns := range namespaces {
		if strings.EqualFold(ns.ID, id) {
			return ns, true
		}
	}
	return namespace.Namespace{}, false
}
