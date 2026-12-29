// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/google/uuid"
)

const (
	defaultMaxTopicsPerConnection = 20
	defaultWriteBufferSize        = 64 * 1024
	defaultSlowClientTimeout      = 30 * time.Second
	maxFetchRetryInterval         = 30 * time.Second
)

var (
	ErrUnknownSession           = errors.New("unknown session")
	ErrTooManyTopics            = errors.New("too many topics for one connection")
	ErrConflictingTopicMutation = errors.New("conflicting topic mutation")
	// ErrUnauthenticated is the error of a stream check whose caller the
	// stream's credentials no longer authenticate. It closes the stream.
	ErrUnauthenticated = errors.New("the credentials of this stream no longer authenticate")
)

// StreamConfig controls multiplexed SSE sessions.
type StreamConfig struct {
	MaxTopicsPerConnection int
	MaxClients             int
	HeartbeatInterval      time.Duration
	// WriteBufferSize bounds queued payload bytes, allowing one oversized message.
	// Evicted topics receive a fresh snapshot after queued messages drain.
	WriteBufferSize   int
	SlowClientTimeout time.Duration
	// WatchScope, when set, is called when the first topic of a namespace
	// scope, or of EveryNamespaceScope, opens, and the stop it returns when
	// the last one closes. Calls for one scope never overlap. Once
	// WatchScope returns, end may be called to close every topic of the
	// scope: each subscriber gets a topic error carrying err and stops
	// receiving the topic.
	WatchScope func(scope string, end func(err error)) (stop func())
	// RecheckStream, when set, checks at each heartbeat of a stream, and
	// before its first snapshots are sent once reading them outlasted a
	// heartbeat, with the context its topics fetch with, that its caller
	// may still read them. An error that wraps ErrUnauthenticated closes
	// the stream. Any other error closes the stream's topics: each gets a
	// topic error carrying it. Once it passes, the authorizer of each
	// topic of the stream is asked again.
	RecheckStream func(ctx context.Context) error
	// RedactRemoteDAG, when set, rewrites the payload of each dag topic
	// event that a remote node streams, with the context of the stream's
	// request, before the event is forwarded. An error ends the stream.
	RedactRemoteDAG func(ctx context.Context, payload []byte) ([]byte, error)
}

// TopicAuthorizer tells whether the caller of ctx may read the topic of
// identifier. It is asked when a stream subscribes to the topic, and again
// at each check of the stream that RecheckStream passes. A refusal then ends
// the topic: its subscriber gets a topic error carrying it.
type TopicAuthorizer func(ctx context.Context, identifier string) error

// TopicValidator rejects a topic identifier that the topic's fetcher cannot serve.
type TopicValidator func(ctx context.Context, identifier string) error

// TopicMutationError reports a partial subscribe failure.
type TopicMutationError struct {
	Topic   string `json:"topic"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// StreamControlEvent is sent before any data messages on a stream.
type StreamControlEvent struct {
	SessionID           string               `json:"sessionID"`
	Epoch               string               `json:"epoch,omitempty"`
	HeartbeatIntervalMs int64                `json:"heartbeatIntervalMs,omitempty"`
	Subscribed          []string             `json:"subscribed"`
	Errors              []TopicMutationError `json:"errors,omitempty"`
}

// TopicMutationResponse reports the post-mutation subscription set.
type TopicMutationResponse struct {
	Subscribed []string             `json:"subscribed"`
	Errors     []TopicMutationError `json:"errors,omitempty"`
}

type messageEnvelope struct {
	Topic   string          `json:"topic"`
	Payload json.RawMessage `json:"payload"`
}

type mutationResult struct {
	response   TopicMutationResponse
	added      []*multiplexTopic
	statusCode int
}

type createSessionResult struct {
	session *streamSession
	control StreamControlEvent
	topics  []*multiplexTopic
}

type queuedMessage struct {
	topic   string
	eventID uint64
	data    []byte
	size    int
	// event is the event type of a topic error; it is empty for a message.
	event string
}

// topicErrorCodeInvalidNamespace is the code of a topic that its namespace
// cannot serve: the caller cannot see the namespace, it does not exist, or
// its stores are not open.
const topicErrorCodeInvalidNamespace = "invalid_namespace"

// topicErrorCodeUnauthorized is the code of a topic that its authorizer
// refuses.
const topicErrorCodeUnauthorized = "unauthorized"

// eventTypeTopicError is the event that ends a subscription the server
// closed, with a TopicMutationError as its data.
const eventTypeTopicError = "topic_error"

// streamScope is the namespace a stream serves.
type streamScope struct {
	// key is the scope of the stream's namespace topics: empty for the
	// default namespace, and the namespace's ID otherwise.
	key string
	// query holds the parameters that name the stream's namespace.
	query url.Values
	// err tells why the stream's namespace cannot be served, for a request
	// that could not resolve it.
	err error
}

// EveryNamespaceScope is the scope of the topics that tell of every namespace
// the subscriber can see, whatever namespace the stream serves.
const EveryNamespaceScope = "*"

// topicID returns the key of a topic among the topics of every scope. The
// topics of the default scope keep their wire key; a scope's ID never
// forms a valid topic type, so the keys never collide.
func topicID(scope, key string) string {
	if scope == "" {
		return key
	}
	return scope + "/" + key
}

// Multiplexer manages one multiplexed SSE session per browser tab.
type Multiplexer struct {
	mu                  sync.RWMutex
	sessions            map[string]*streamSession
	topics              map[string]*multiplexTopic
	fetchers            map[TopicType]FetchFunc
	refreshModes        map[TopicType]TopicRefreshMode
	publishOnWake       map[TopicType]bool
	minIntervals        map[TopicType]time.Duration
	maxIntervals        map[TopicType]time.Duration
	settledChecks       map[TopicType]func(payload []byte) bool
	authorizers         map[TopicType]TopicAuthorizer
	validators          map[TopicType]TopicValidator
	maxClients          int
	maxTopicsPerConn    int
	heartbeatInterval   time.Duration
	writeBufferSize     int
	slowClientTimeout   time.Duration
	watcherBaseInterval time.Duration
	watcherMaxInterval  time.Duration
	metrics             *Metrics
	ctx                 context.Context
	cancel              context.CancelFunc
	epoch               string
	eventIDMu           sync.Mutex
	nextEventID         uint64
	// serviceWakes limits the wakes that the runs of service DAGs cause.
	serviceWakes *wakeLimiter

	watchScope func(scope string, end func(error)) func()
	// scopeTopics counts the topics of each scope other than the default
	// one. It is guarded by mu.
	scopeTopics map[string]int
	// scopeMu guards scopeWatches.
	scopeMu      sync.Mutex
	scopeWatches map[string]*scopeWatch

	recheckStream   func(ctx context.Context) error
	redactRemoteDAG func(ctx context.Context, payload []byte) ([]byte, error)
}

// NewMultiplexer creates a multiplexed SSE manager.
func NewMultiplexer(cfg StreamConfig, metrics *Metrics) *Multiplexer {
	ctx, cancel := context.WithCancel(context.Background())

	if cfg.MaxClients <= 0 {
		cfg.MaxClients = defaultMaxClients
	}
	if cfg.MaxTopicsPerConnection <= 0 {
		cfg.MaxTopicsPerConnection = defaultMaxTopicsPerConnection
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = heartbeatInterval
	}
	if cfg.WriteBufferSize <= 0 {
		cfg.WriteBufferSize = defaultWriteBufferSize
	}
	if cfg.SlowClientTimeout <= 0 {
		cfg.SlowClientTimeout = defaultSlowClientTimeout
	}

	return &Multiplexer{
		sessions:            make(map[string]*streamSession),
		topics:              make(map[string]*multiplexTopic),
		fetchers:            make(map[TopicType]FetchFunc),
		refreshModes:        make(map[TopicType]TopicRefreshMode),
		publishOnWake:       make(map[TopicType]bool),
		minIntervals:        make(map[TopicType]time.Duration),
		maxIntervals:        make(map[TopicType]time.Duration),
		settledChecks:       make(map[TopicType]func(payload []byte) bool),
		authorizers:         make(map[TopicType]TopicAuthorizer),
		validators:          make(map[TopicType]TopicValidator),
		maxClients:          cfg.MaxClients,
		maxTopicsPerConn:    cfg.MaxTopicsPerConnection,
		heartbeatInterval:   cfg.HeartbeatInterval,
		writeBufferSize:     cfg.WriteBufferSize,
		slowClientTimeout:   cfg.SlowClientTimeout,
		watcherBaseInterval: defaultBaseInterval,
		watcherMaxInterval:  defaultMaxInterval,
		metrics:             metrics,
		ctx:                 ctx,
		cancel:              cancel,
		epoch:               uuid.NewString(),
		serviceWakes:        newWakeLimiter(serviceWakeWindow),
		watchScope:          cfg.WatchScope,
		scopeTopics:         make(map[string]int),
		scopeWatches:        make(map[string]*scopeWatch),
		recheckStream:       cfg.RecheckStream,
		redactRemoteDAG:     cfg.RedactRemoteDAG,
	}
}

// RegisterFetcher registers a data fetcher for multiplexed topics.
func (m *Multiplexer) RegisterFetcher(topicType TopicType, fetcher FetchFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fetchers[topicType] = fetcher
}

// SetRefreshMode configures how a topic stays fresh after its initial snapshot.
func (m *Multiplexer) SetRefreshMode(topicType TopicType, mode TopicRefreshMode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mode == "" {
		delete(m.refreshModes, topicType)
		return
	}
	m.refreshModes[topicType] = mode
}

// SetPublishOnWake forces an event to be emitted for explicit wakeups even when
// the fetched payload hash is unchanged. This is useful for invalidation-only
// consumers whose canonical data may span multiple pages beyond the topic payload.
func (m *Multiplexer) SetPublishOnWake(topicType TopicType, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !enabled {
		delete(m.publishOnWake, topicType)
		return
	}
	m.publishOnWake[topicType] = true
}

// SetMinInterval sets the shortest time between two refetches of a topic of
// this type. Wakes that arrive sooner are merged into one deferred refetch, so
// bursts of run events cost one read per interval. Zero removes the limit.
func (m *Multiplexer) SetMinInterval(topicType TopicType, interval time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if interval <= 0 {
		delete(m.minIntervals, topicType)
		return
	}
	m.minIntervals[topicType] = interval
}

// SetMaxInterval sets the longest time an on-demand topic of this type goes
// without a refetch, for state that changes without a wake. Zero removes the
// limit.
func (m *Multiplexer) SetMaxInterval(topicType TopicType, interval time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if interval <= 0 {
		delete(m.maxIntervals, topicType)
		return
	}
	m.maxIntervals[topicType] = interval
}

// SetSettledCheck stops the maximum interval of a topic of this type once the
// last payload it fetched shows state that only a wake can change, such as a
// run that ended. The next fetch, after a wake, checks again.
func (m *Multiplexer) SetSettledCheck(topicType TopicType, settled func(payload []byte) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if settled == nil {
		delete(m.settledChecks, topicType)
		return
	}
	m.settledChecks[topicType] = settled
}

// RegisterAuthorizer registers an optional topic-specific authorizer.
func (m *Multiplexer) RegisterAuthorizer(topicType TopicType, authorizer TopicAuthorizer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authorizers[topicType] = authorizer
}

// RegisterValidator registers an optional topic-specific identifier validator.
func (m *Multiplexer) RegisterValidator(topicType TopicType, validator TopicValidator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.validators[topicType] = validator
}

// WakeTopic requests an immediate refetch for an active exact topic of the
// scope. A DAG or DAG history topic matches its file with or without a YAML
// extension. The empty scope holds the default namespace's topics.
func (m *Multiplexer) WakeTopic(scope string, topicType TopicType, identifier string) {
	if topicType == TopicTypeDAG || topicType == TopicTypeDAGHistory {
		m.wakeDAGFileTopics(scope, topicType, identifier)
		return
	}
	parsed, err := ParseTopic(string(topicType) + ":" + identifier)
	if err != nil {
		return
	}
	m.wakeTopicKey(topicID(scope, parsed.Key))
}

// WakeTopicType requests an immediate refetch for all active topics of the
// given type in the scope.
func (m *Multiplexer) WakeTopicType(scope string, topicType TopicType) {
	topics := m.activeTopics(topicType, func(s string) bool { return s == scope })

	var batch *persis.DAGRunListReadBatch
	if topicType == TopicTypeDAGRuns {
		batch = persis.NewDAGRunListReadBatch()
	}
	for _, topic := range topics {
		topic.requestPoll(batch)
	}
}

// WakeTopicTypeInEveryScope requests an immediate refetch for all active
// topics of the given type, whatever their scope. A refetch it causes sends
// a payload only when it changed.
func (m *Multiplexer) WakeTopicTypeInEveryScope(topicType TopicType) {
	for _, topic := range m.activeTopics(topicType, func(string) bool { return true }) {
		topic.wake(nil, false)
	}
}

// activeTopics returns the active topics of the given type in the scopes
// that inScope accepts.
func (m *Multiplexer) activeTopics(topicType TopicType, inScope func(string) bool) []*multiplexTopic {
	m.mu.RLock()
	defer m.mu.RUnlock()
	topics := make([]*multiplexTopic, 0, len(m.topics))
	for _, topic := range m.topics {
		if topic == nil || topic.topicType != topicType || !inScope(topic.scope) {
			continue
		}
		topics = append(topics, topic)
	}
	return topics
}

// wakeDAGFileTopics requests an immediate refetch for the active topics of the
// given type that name the DAG file. A run event names the file without its
// YAML extension, as ir.DAG.FileName returns it; a client or an API write can
// name it with or without one.
func (m *Multiplexer) wakeDAGFileTopics(scope string, topicType TopicType, fileName string) {
	if fileName == "" {
		return
	}
	name := fileutil.TrimYAMLFileExtension(fileName)
	m.mu.RLock()
	var topics []*multiplexTopic
	for _, topic := range m.topics {
		if topic != nil && topic.topicType == topicType && topic.scope == scope &&
			fileutil.TrimYAMLFileExtension(topicDAGFile(topic.identifier)) == name {
			topics = append(topics, topic)
		}
	}
	m.mu.RUnlock()
	for _, topic := range topics {
		topic.requestPoll(nil)
	}
}

// topicDAGFile returns the DAG file a DAG or DAG history topic names,
// without the query of a history topic.
// WakeDAGRun requests an immediate refetch for the active topics of the run
// runID in the scope. A client names the run's DAG by its name or by its file, with or
// without the YAML extension, so a topic that uses any of those wakes.
// fileName may be empty when the file is not known.
func (m *Multiplexer) WakeDAGRun(scope, name, fileName, runID string) {
	if runID == "" || (name == "" && fileName == "") {
		return
	}
	names := []string{fileutil.TrimYAMLFileExtension(name)}
	if fileName != "" {
		names = append(names, fileutil.TrimYAMLFileExtension(fileName))
	}
	m.mu.RLock()
	var topics []*multiplexTopic
	for _, topic := range m.topics {
		if topic == nil || topic.topicType != TopicTypeDAGRun || topic.scope != scope {
			continue
		}
		topicName, topicRunID, ok := strings.Cut(topic.identifier, "/")
		if ok && topicRunID == runID && slices.Contains(names, fileutil.TrimYAMLFileExtension(topicName)) {
			topics = append(topics, topic)
		}
	}
	m.mu.RUnlock()
	for _, topic := range topics {
		topic.requestPoll(nil)
	}
}

func topicDAGFile(identifier string) string {
	fileName, _, _ := strings.Cut(identifier, "?")
	return fileName
}

func (m *Multiplexer) wakeTopicKey(key string) {
	m.mu.RLock()
	topic := m.topics[key]
	m.mu.RUnlock()
	if topic == nil {
		return
	}
	var batch *persis.DAGRunListReadBatch
	if topic.topicType == TopicTypeDAGRuns {
		batch = persis.NewDAGRunListReadBatch()
	}
	topic.requestPoll(batch)
}

// Shutdown stops all multiplexed sessions and topic watchers.
func (m *Multiplexer) Shutdown() {
	m.cancel()
	m.serviceWakes.stop()
	m.stopScopes()

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, session := range m.sessions {
		session.close()
	}
	for _, topic := range m.topics {
		topic.endWatches(errStopped)
		topic.stop()
	}

	m.sessions = make(map[string]*streamSession)
	m.topics = make(map[string]*multiplexTopic)
}

func (m *Multiplexer) Context() context.Context {
	return m.ctx
}

// createSession creates a multiplexed SSE session and applies the initial topic set.
func (m *Multiplexer) createSession(ctx context.Context, w http.ResponseWriter, requested []string, lastEventID uint64) (createSessionResult, error) {
	return m.createScopedSession(ctx, w, requested, lastEventID, streamScope{})
}

// createScopedSession creates a session that serves the namespace of scope.
func (m *Multiplexer) createScopedSession(ctx context.Context, w http.ResponseWriter, requested []string, lastEventID uint64, scope streamScope) (createSessionResult, error) {
	session, err := newStreamSession(w, m, context.WithoutCancel(ctx))
	if err != nil {
		return createSessionResult{}, err
	}
	session.scope = scope

	m.mu.Lock()
	if len(m.sessions) >= m.maxClients {
		m.mu.Unlock()
		return createSessionResult{}, fmt.Errorf("max clients reached (%d)", m.maxClients)
	}
	m.sessions[session.id] = session
	m.mu.Unlock()

	if m.metrics != nil {
		m.metrics.MultiplexSessionConnected()
	}

	result, err := m.applyMutation(ctx, session, requested, nil, scope.err)
	if err != nil {
		m.removeSession(session)
		return createSessionResult{}, err
	}

	control := StreamControlEvent{
		SessionID:           session.id,
		Epoch:               m.epoch,
		HeartbeatIntervalMs: m.heartbeatInterval.Milliseconds(),
		Subscribed:          result.response.Subscribed,
		Errors:              result.response.Errors,
	}
	if m.metrics != nil {
		m.metrics.ObserveTopicsPerSession(len(control.Subscribed))
	}

	session.lastSeenEventID = lastEventID
	return createSessionResult{
		session: session,
		control: control,
		topics:  result.added,
	}, nil
}

// mutateSession applies add/remove topic mutations to an existing session.
func (m *Multiplexer) mutateSession(ctx context.Context, sessionID string, add, remove []string) (mutationResult, error) {
	session, err := m.getSession(sessionID)
	if err != nil {
		return mutationResult{}, err
	}
	return m.mutate(ctx, session, add, remove, nil)
}

// mutate applies add/remove topic mutations to session. scopeErr tells why
// the request cannot reach the session's namespace.
func (m *Multiplexer) mutate(ctx context.Context, session *streamSession, add, remove []string, scopeErr error) (mutationResult, error) {
	result, err := m.applyMutation(ctx, session, add, remove, scopeErr)
	if err != nil {
		return mutationResult{}, err
	}

	if m.metrics != nil {
		m.metrics.ObserveTopicsPerSession(len(result.response.Subscribed))
	}

	return result, nil
}

func (m *Multiplexer) getSession(sessionID string) (*streamSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	session := m.sessions[sessionID]
	if session == nil || session.isClosed() {
		if m.metrics != nil {
			m.metrics.UnknownSessionMutation()
		}
		return nil, ErrUnknownSession
	}
	return session, nil
}

func (m *Multiplexer) applyMutation(ctx context.Context, session *streamSession, add, remove []string, scopeErr error) (mutationResult, error) {
	addedParsed, err := parseTopicList(add)
	if err != nil {
		return mutationResult{}, err
	}
	removedParsed, err := parseTopicList(remove)
	if err != nil {
		return mutationResult{}, err
	}

	removeSet := make(map[string]struct{}, len(removedParsed))
	for _, parsed := range removedParsed {
		removeSet[parsed.Key] = struct{}{}
	}
	for _, parsed := range addedParsed {
		if _, exists := removeSet[parsed.Key]; exists {
			return mutationResult{}, fmt.Errorf(
				"%w: topic %q cannot be added and removed in the same request",
				ErrConflictingTopicMutation,
				parsed.Key,
			)
		}
	}

	supportedAdds, mutationErrors := m.classifyAddedTopics(ctx, addedParsed, scopeErr)

	_, createdTopics, err := m.resolveTopicsForMutation(session.scope.key, supportedAdds)
	if err != nil {
		return mutationResult{}, err
	}

	session.mutationMu.Lock()
	defer session.mutationMu.Unlock()

	if session.isClosed() {
		m.cleanupResolvedTopics(createdTopics, nil)
		return mutationResult{}, ErrUnknownSession
	}

	currentTopics := session.topicKeys()
	currentSet := make(map[string]struct{}, len(currentTopics))
	for _, topicKey := range currentTopics {
		currentSet[topicKey] = struct{}{}
	}

	finalCount := len(currentSet)
	for key := range removeSet {
		if _, exists := currentSet[key]; exists {
			finalCount--
		}
	}

	addsToApply := make([]ParsedTopic, 0, len(supportedAdds))
	for _, parsed := range supportedAdds {
		if _, exists := currentSet[parsed.Key]; exists {
			continue
		}
		addsToApply = append(addsToApply, parsed)
		finalCount++
	}
	if finalCount > m.maxTopicsPerConn {
		m.cleanupResolvedTopics(createdTopics, nil)
		return mutationResult{}, ErrTooManyTopics
	}

	for _, parsed := range removedParsed {
		m.unsubscribeTopic(session, parsed.Key)
	}

	addedTopics := make([]*multiplexTopic, 0, len(addsToApply))
	addedTopicKeys := make(map[string]struct{}, len(addsToApply))
	for _, parsed := range addsToApply {
		topic, err := m.attachTopicToSession(session, parsed.scopeIn(session.scope.key), parsed)
		if err != nil {
			m.cleanupResolvedTopics(createdTopics, addedTopicKeys)
			return mutationResult{}, err
		}
		if topic == nil {
			continue
		}

		addedTopics = append(addedTopics, topic)
		addedTopicKeys[topic.key] = struct{}{}
		if m.metrics != nil {
			m.metrics.TopicMutation("subscribe", string(parsed.Type))
		}
	}
	m.cleanupResolvedTopics(createdTopics, addedTopicKeys)

	// TODO: Split partial-mutation HTTP semantics in a dedicated API/UI cleanup.
	// Unsupported topics currently share 403 with authorization failures because
	// the frontend already treats 403 as a partial-success response.
	statusCode := http.StatusOK
	if len(mutationErrors) > 0 {
		statusCode = http.StatusForbidden
	}

	return mutationResult{
		response: TopicMutationResponse{
			Subscribed: session.topicKeys(),
			Errors:     mutationErrors,
		},
		added:      addedTopics,
		statusCode: statusCode,
	}, nil
}

// classifyAddedTopics filters requested topics by namespace, authorization,
// identifier validity, and fetcher support, collecting a mutation error for
// each rejected topic. scopeErr, when set, rejects every topic that belongs
// to a namespace.
func (m *Multiplexer) classifyAddedTopics(ctx context.Context, addedParsed []ParsedTopic, scopeErr error) ([]ParsedTopic, []TopicMutationError) {
	mutationErrors := make([]TopicMutationError, 0)
	authorizedAdds := make([]ParsedTopic, 0, len(addedParsed))
	for _, parsed := range addedParsed {
		if scopeErr != nil {
			mutationErrors = append(mutationErrors, TopicMutationError{
				Topic:   parsed.Key,
				Code:    topicErrorCodeInvalidNamespace,
				Message: scopeErr.Error(),
			})
			continue
		}
		authorizer := m.getAuthorizer(parsed.Type)
		if authorizer == nil {
			authorizedAdds = append(authorizedAdds, parsed)
			continue
		}
		if err := authorizer(ctx, parsed.Identifier); err != nil {
			mutationErrors = append(mutationErrors, TopicMutationError{
				Topic:   parsed.Key,
				Code:    topicErrorCodeUnauthorized,
				Message: err.Error(),
			})
			continue
		}
		authorizedAdds = append(authorizedAdds, parsed)
	}

	validAdds := make([]ParsedTopic, 0, len(authorizedAdds))
	for _, parsed := range authorizedAdds {
		validator := m.getValidator(parsed.Type)
		if validator == nil {
			validAdds = append(validAdds, parsed)
			continue
		}
		if err := validator(ctx, parsed.Identifier); err != nil {
			mutationErrors = append(mutationErrors, TopicMutationError{
				Topic:   parsed.Key,
				Code:    "invalid_topic",
				Message: err.Error(),
			})
			continue
		}
		validAdds = append(validAdds, parsed)
	}

	supportedAdds := make([]ParsedTopic, 0, len(validAdds))
	for _, parsed := range validAdds {
		if m.hasFetcher(parsed.Type) {
			supportedAdds = append(supportedAdds, parsed)
			continue
		}
		mutationErrors = append(mutationErrors, TopicMutationError{
			Topic:   parsed.Key,
			Code:    "unsupported_topic",
			Message: fmt.Sprintf("topic type %q is not supported by this server", parsed.Type),
		})
	}

	return supportedAdds, mutationErrors
}

// attachTopicToSession subscribes session to the topic of parsed that a
// stream of scope reaches. The topic is found or made and joined under mu,
// under which a topic also retires, so a subscription never joins a topic
// that is retiring.
func (m *Multiplexer) attachTopicToSession(session *streamSession, scope string, parsed ParsedTopic) (*multiplexTopic, error) {
	m.mu.Lock()
	topic, created, err := m.getOrCreateTopicLocked(scope, parsed)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	added := session.addTopic(topic)
	joined := added && topic.addSession(session)
	m.mu.Unlock()
	if created {
		m.syncScope(scope)
	}
	if !joined {
		if added {
			session.removeTopic(topic.key)
		}
		m.retireTopicIfUnused(topic)
		return nil, nil
	}
	return topic, nil
}

func (m *Multiplexer) getAuthorizer(topicType TopicType) TopicAuthorizer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.authorizers[topicType]
}

func (m *Multiplexer) hasAuthorizers() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.authorizers) > 0
}

func (m *Multiplexer) getValidator(topicType TopicType) TopicValidator {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.validators[topicType]
}

func (m *Multiplexer) hasFetcher(topicType TopicType) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fetchers[topicType] != nil
}

func (m *Multiplexer) resolveTopicsForMutation(scope string, parsedTopics []ParsedTopic) ([]*multiplexTopic, []*multiplexTopic, error) {
	if len(parsedTopics) == 0 {
		return nil, nil, nil
	}

	resolved := make([]*multiplexTopic, 0, len(parsedTopics))
	created := make([]*multiplexTopic, 0, len(parsedTopics))
	for _, parsed := range parsedTopics {
		topic, wasCreated, err := m.getOrCreateTopicForMutation(parsed.scopeIn(scope), parsed)
		if err != nil {
			m.cleanupResolvedTopics(created, nil)
			return nil, nil, err
		}
		resolved = append(resolved, topic)
		if wasCreated {
			created = append(created, topic)
		}
	}

	return resolved, created, nil
}

func (m *Multiplexer) cleanupResolvedTopics(topics []*multiplexTopic, keep map[string]struct{}) {
	for _, topic := range topics {
		if topic == nil {
			continue
		}
		if keep != nil {
			if _, exists := keep[topic.key]; exists {
				continue
			}
		}
		m.retireTopicIfUnused(topic)
	}
}

// getOrCreateTopicForMutation returns the topic of parsed that a stream of
// scope subscribes to, and whether it was created.
func (m *Multiplexer) getOrCreateTopicForMutation(scope string, parsed ParsedTopic) (*multiplexTopic, bool, error) {
	topic, created, err := m.getOrCreateTopic(scope, parsed)
	if err == nil {
		m.syncScope(scope)
	}
	return topic, created, err
}

func (m *Multiplexer) getOrCreateTopic(scope string, parsed ParsedTopic) (*multiplexTopic, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getOrCreateTopicLocked(scope, parsed)
}

// getOrCreateTopicLocked is getOrCreateTopic for a caller that holds mu.
func (m *Multiplexer) getOrCreateTopicLocked(scope string, parsed ParsedTopic) (*multiplexTopic, bool, error) {
	id := topicID(scope, parsed.Key)
	if topic := m.topics[id]; topic != nil {
		if !topic.isRetiring() {
			return topic, false, nil
		}
		m.dropTopicLocked(topic)
	}

	fetcher := m.fetchers[parsed.Type]
	if fetcher == nil {
		return nil, false, fmt.Errorf("no fetcher registered for topic type: %s", parsed.Type)
	}

	topic := newMultiplexTopic(
		m,
		scope,
		parsed,
		fetcher,
		m.refreshModeFor(parsed.Type),
		m.shouldPublishOnWake(parsed.Type),
	)
	topic.minInterval = m.minIntervals[parsed.Type]
	topic.maxInterval = m.maxIntervals[parsed.Type]
	topic.settledCheck = m.settledChecks[parsed.Type]
	m.topics[id] = topic
	if scope != "" {
		m.scopeTopics[scope]++
	}
	return topic, true, nil
}

// dropTopicLocked removes topic from the topics of every scope. The caller
// holds mu and calls syncScope for the topic's scope once it releases mu.
func (m *Multiplexer) dropTopicLocked(topic *multiplexTopic) {
	if m.topics[topic.id] != topic {
		return
	}
	delete(m.topics, topic.id)
	if topic.scope == "" {
		return
	}
	if m.scopeTopics[topic.scope]--; m.scopeTopics[topic.scope] <= 0 {
		delete(m.scopeTopics, topic.scope)
	}
}

// scopeWatch is the watch of one scope's wakes.
type scopeWatch struct {
	// mu serializes starting and stopping the watch, which may read the
	// scope's stores, so a slow scope holds up only its own topics.
	mu       sync.Mutex
	watching bool
	stop     func()
	// generation counts the starts, so an end tells whether it is of the
	// watch that runs.
	generation uint64
	// ending is set while an ended watch closes its scope's topics. No new
	// watch starts meanwhile, so the closing never reaches the topics of a
	// watch that runs.
	ending bool
}

// syncScope starts the watch of scope while it has topics, and stops it once
// it has none. Each change of the count of a scope's topics is followed by a
// call, and the calls for a scope are serialized and read the count as it is
// then, so the last call leaves the watch as the count requires.
func (m *Multiplexer) syncScope(scope string) {
	if scope == "" || m.watchScope == nil {
		return
	}
	w := m.scopeWatchOf(scope)
	w.mu.Lock()
	defer w.mu.Unlock()
	m.mu.RLock()
	active := m.scopeTopics[scope] > 0 && m.ctx.Err() == nil
	m.mu.RUnlock()
	switch {
	case active && !w.watching && !w.ending:
		w.generation++
		generation := w.generation
		w.stop, w.watching = m.watchScope(scope, func(err error) { m.endWatch(scope, w, generation, err) }), true
	case !active && w.watching:
		w.stopWatch()
	}
}

// scopeWatchOf returns the watch of scope. The entry of a scope stays once
// made, so that every call for the scope takes the same lock; there is one
// for each namespace ever watched.
func (m *Multiplexer) scopeWatchOf(scope string) *scopeWatch {
	m.scopeMu.Lock()
	defer m.scopeMu.Unlock()
	w, ok := m.scopeWatches[scope]
	if !ok {
		w = &scopeWatch{}
		m.scopeWatches[scope] = w
	}
	return w
}

// stopWatch stops the watch. The caller holds mu.
func (w *scopeWatch) stopWatch() {
	stop := w.stop
	w.stop, w.watching = nil, false
	if stop != nil {
		stop()
	}
}

// stopScopes stops the watch of every scope.
func (m *Multiplexer) stopScopes() {
	m.scopeMu.Lock()
	watches := slices.Collect(maps.Values(m.scopeWatches))
	m.scopeMu.Unlock()
	for _, w := range watches {
		w.mu.Lock()
		if w.watching {
			w.stopWatch()
		}
		w.mu.Unlock()
	}
}

// endWatch closes the topics of scope that its watch of generation serves,
// which ended with err. It closes topics only while that watch runs: once
// its topics are gone and it stops, a topic that joins is left to a new
// watch, which serves it or ends it in turn.
func (m *Multiplexer) endWatch(scope string, w *scopeWatch, generation uint64, err error) {
	w.mu.Lock()
	if !w.watching || w.generation != generation || w.ending {
		w.mu.Unlock()
		return
	}
	w.ending = true
	w.mu.Unlock()
	serving := func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.watching && w.generation == generation
	}
	m.endScope(scope, err, serving)
	w.mu.Lock()
	w.ending = false
	if w.watching && w.generation == generation {
		w.stopWatch()
	}
	w.mu.Unlock()
	m.syncScope(scope)
}

// endScope closes the topics of scope while serving reports true. Each
// subscriber gets a topic error that carries err.
func (m *Multiplexer) endScope(scope string, err error, serving func() bool) {
	// A subscription whose request resolved the namespace before it closed
	// may join a topic of the scope while the topics end, so the scope is
	// read again until a pass ends nothing.
	for m.endScopeTopics(scope, err, serving) {
	}
}

// endScopeTopics ends the topics of scope that exist now while serving
// reports true, and reports whether it ended any subscription or topic.
func (m *Multiplexer) endScopeTopics(scope string, err error, serving func() bool) bool {
	m.mu.RLock()
	var topics []*multiplexTopic
	for _, topic := range m.topics {
		if topic.scope == scope {
			topics = append(topics, topic)
		}
	}
	m.mu.RUnlock()
	ended := false
	for _, topic := range topics {
		if !serving() {
			return false
		}
		if topic.endWatches(err) {
			ended = true
		}
		data, marshalErr := json.Marshal(TopicMutationError{
			Topic:   topic.key,
			Code:    topicErrorCodeInvalidNamespace,
			Message: err.Error(),
		})
		if marshalErr != nil {
			continue
		}
		for _, session := range topic.sessionList() {
			session.mutationMu.Lock()
			if session.topicFor(topic.key) == topic {
				m.unsubscribeTopic(session, topic.key)
				session.enqueueTopicError(data)
				ended = true
			}
			session.mutationMu.Unlock()
		}
		m.retireTopicIfUnused(topic)
		m.mu.RLock()
		ended = ended || m.topics[topic.id] != topic
		m.mu.RUnlock()
	}
	return ended
}

// recheckSession checks with check that the caller of session may still
// read its topics. On an error other than ErrUnauthenticated, the namespace
// topics of session end with it, their queued messages unsent. Once check
// passes, each topic that its authorizer refuses ends.
func (m *Multiplexer) recheckSession(ctx context.Context, session *streamSession, check func(context.Context) error) error {
	err := check(ctx)
	switch {
	case err == nil:
		m.reauthorizeTopics(ctx, session)
	case !errors.Is(err, ErrUnauthenticated):
		m.endSessionTopics(session, err)
	}
	return err
}

// reauthorizeTopics asks the authorizer of each topic of session again, and
// ends each topic that it refuses.
func (m *Multiplexer) reauthorizeTopics(ctx context.Context, session *streamSession) {
	if !m.hasAuthorizers() {
		return
	}
	refused := make(map[*multiplexTopic]error)
	for _, key := range session.topicKeys() {
		topic := session.topicFor(key)
		if topic == nil {
			continue
		}
		authorize := m.getAuthorizer(topic.topicType)
		if authorize == nil {
			continue
		}
		if err := authorize(ctx, topic.identifier); err != nil {
			refused[topic] = err
		}
	}
	if len(refused) > 0 {
		m.endTopics(session, topicErrorCodeUnauthorized, func(topic *multiplexTopic) error { return refused[topic] })
	}
}

// endSessionTopics closes the topics of session. Each gets a topic error
// that carries err. It returns once the topics left session; those no
// session holds retire after.
func (m *Multiplexer) endSessionTopics(session *streamSession, err error) {
	m.endTopics(session, topicErrorCodeInvalidNamespace, func(*multiplexTopic) error { return err })
}

// endTopics closes each topic of session for which reason returns an error.
// The topic gets a topic error with code that carries the error. It returns
// once the topics left session; those no session holds retire after.
func (m *Multiplexer) endTopics(session *streamSession, code string, reason func(*multiplexTopic) error) {
	session.mutationMu.Lock()
	defer session.mutationMu.Unlock()
	// A retiring topic waits for its fetch in flight, which slow storage
	// may hold up, so the topics retire apart: neither the other topics
	// nor the stream's next check waits for them.
	var unused []*multiplexTopic
	for _, key := range session.topicKeys() {
		topic := session.topicFor(key)
		if topic == nil {
			continue
		}
		err := reason(topic)
		if err == nil {
			continue
		}
		data, marshalErr := json.Marshal(TopicMutationError{
			Topic:   key,
			Code:    code,
			Message: err.Error(),
		})
		if marshalErr != nil {
			continue
		}
		if topic := m.detachTopic(session, key); topic != nil {
			unused = append(unused, topic)
		}
		session.enqueueTopicError(data)
	}
	if len(unused) > 0 {
		go func() {
			for _, topic := range unused {
				m.retireTopicIfUnused(topic)
			}
		}()
	}
}

func (m *Multiplexer) refreshModeFor(topicType TopicType) TopicRefreshMode {
	if mode, ok := m.refreshModes[topicType]; ok && mode != "" {
		return mode
	}
	return TopicRefreshModePolling
}

func (m *Multiplexer) shouldPublishOnWake(topicType TopicType) bool {
	return m.publishOnWake[topicType]
}

func (m *Multiplexer) retireTopicIfUnused(topic *multiplexTopic) {
	if topic == nil {
		return
	}

	m.mu.Lock()
	current := m.topics[topic.id]
	if current != topic || !topic.markRetiringIfUnused() {
		m.mu.Unlock()
		return
	}
	m.dropTopicLocked(topic)
	m.mu.Unlock()

	topic.stop()
	m.syncScope(topic.scope)
}

func (m *Multiplexer) unsubscribeTopic(session *streamSession, topicKey string) {
	m.retireTopicIfUnused(m.detachTopic(session, topicKey))
}

// detachTopic removes the topic of topicKey from session, with its queued
// messages, and returns the topic when no session holds it any longer.
func (m *Multiplexer) detachTopic(session *streamSession, topicKey string) *multiplexTopic {
	topic := session.removeTopic(topicKey)
	if topic == nil {
		return nil
	}

	topic.removeSession(session)
	if m.metrics != nil {
		m.metrics.TopicMutation("unsubscribe", string(topic.topicType))
	}
	if topic.sessionCount() == 0 {
		return topic
	}
	return nil
}

// detachSession removes session from the multiplexer, detaches all of its
// topics, closes it, and returns any topics that became unused so the caller
// can retire them synchronously or asynchronously.
func (m *Multiplexer) detachSession(session *streamSession) []*multiplexTopic {
	if session == nil {
		return nil
	}

	session.mutationMu.Lock()
	var unused []*multiplexTopic
	for _, topicKey := range session.topicKeys() {
		if topic := m.detachTopic(session, topicKey); topic != nil {
			unused = append(unused, topic)
		}
	}

	session.close()
	session.mutationMu.Unlock()

	m.mu.Lock()
	delete(m.sessions, session.id)
	m.mu.Unlock()

	if m.metrics != nil {
		m.metrics.MultiplexSessionDisconnected()
	}
	return unused
}

func (m *Multiplexer) removeSession(session *streamSession) {
	for _, topic := range m.detachSession(session) {
		m.retireTopicIfUnused(topic)
	}
}

// removeSessionAsync detaches and closes session immediately, then retires
// unused topics off the handler goroutine so a blocked polling fetch cannot
// delay closing the HTTP response or releasing the session slot.
func (m *Multiplexer) removeSessionAsync(session *streamSession) {
	unused := m.detachSession(session)
	if len(unused) == 0 {
		return
	}
	go func() {
		for _, topic := range unused {
			m.retireTopicIfUnused(topic)
		}
	}()
}

func (m *Multiplexer) nextID() uint64 {
	m.eventIDMu.Lock()
	defer m.eventIDMu.Unlock()
	m.nextEventID++
	return m.nextEventID
}

func (m *Multiplexer) currentEventID() uint64 {
	m.eventIDMu.Lock()
	defer m.eventIDMu.Unlock()
	return m.nextEventID
}

// acceptsLastEventID reports whether lastEventID belongs to this multiplexer's
// current process epoch and event sequence. A missing or mismatched epoch, or
// an ID ahead of nextEventID, means the cursor cannot be trusted against this
// process's in-memory sequence, so the stream must bootstrap fresh snapshots.
func (m *Multiplexer) acceptsLastEventID(streamEpoch string, lastEventID uint64) bool {
	if streamEpoch != m.epoch {
		return false
	}
	return lastEventID <= m.currentEventID()
}

func parseTopicList(rawTopics []string) ([]ParsedTopic, error) {
	if len(rawTopics) == 0 {
		return nil, nil
	}

	parsed := make([]ParsedTopic, 0, len(rawTopics))
	seen := make(map[string]struct{}, len(rawTopics))
	for _, raw := range rawTopics {
		topic, err := ParseTopic(raw)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[topic.Key]; exists {
			continue
		}
		seen[topic.Key] = struct{}{}
		parsed = append(parsed, topic)
	}

	return parsed, nil
}

func newStreamSession(w http.ResponseWriter, mux *Multiplexer, fetchCtx context.Context) (*streamSession, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, ErrStreamingNotSupported
	}
	if fetchCtx == nil {
		fetchCtx = context.Background()
	}

	return &streamSession{
		id:                uuid.NewString(),
		w:                 w,
		flusher:           flusher,
		controller:        http.NewResponseController(w),
		mux:               mux,
		fetchCtx:          fetchCtx,
		topics:            make(map[string]*multiplexTopic),
		ready:             make(chan struct{}, 1),
		heartbeatInterval: mux.heartbeatInterval,
		writeBufferSize:   mux.writeBufferSize,
		slowClientTimeout: mux.slowClientTimeout,
	}, nil
}

type streamSession struct {
	id                string
	w                 http.ResponseWriter
	flusher           http.Flusher
	controller        *http.ResponseController
	mux               *Multiplexer
	fetchCtx          context.Context
	heartbeatInterval time.Duration
	writeBufferSize   int
	slowClientTimeout time.Duration

	mutationMu       sync.Mutex
	publishMu        sync.Mutex
	mu               sync.Mutex
	closed           bool
	topics           map[string]*multiplexTopic
	queue            []*queuedMessage
	queuedByTopic    map[string]*queuedMessage
	queuedBytes      int
	pendingSnapshots []*pendingSnapshot
	ready            chan struct{}
	lastSeenEventID  uint64
	// scope is the namespace the session serves. It is set before the
	// session subscribes to any topic and never changes.
	scope streamScope
}

// A pending snapshot retains only recovery metadata, never the evicted payload.
type pendingSnapshot struct {
	topic   *multiplexTopic
	retryAt time.Time
	retrier backoff.Retrier
}

func (s *streamSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *streamSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.pendingSnapshots = nil
	s.mu.Unlock()
	s.signalReady()
}

func (s *streamSession) addTopic(topic *multiplexTopic) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if _, exists := s.topics[topic.key]; exists {
		return false
	}
	s.topics[topic.key] = topic
	return true
}

func (s *streamSession) removeTopic(topicKey string) *multiplexTopic {
	s.mu.Lock()
	defer s.mu.Unlock()
	topic := s.topics[topicKey]
	delete(s.topics, topicKey)
	s.clearPendingSnapshot(topicKey)
	if queued := s.queuedByTopic[topicKey]; queued != nil {
		filtered := s.queue[:0]
		for _, msg := range s.queue {
			if msg.topic == topicKey {
				s.queuedBytes -= msg.size
				continue
			}
			filtered = append(filtered, msg)
		}
		clear(s.queue[len(filtered):])
		s.queue = filtered
		delete(s.queuedByTopic, topicKey)
	}
	return topic
}

// topicFor returns the session's topic of key.
func (s *streamSession) topicFor(key string) *multiplexTopic {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.topics[key]
}

// enqueueTopicError queues the topic error data. Backpressure never drops
// it, since the subscriber learns of the closed topic only from it.
func (s *streamSession) enqueueTopicError(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	size := len(data) + 64
	s.queue = append(s.queue, &queuedMessage{event: eventTypeTopicError, data: data, size: size})
	s.queuedBytes += size
	for s.queuedBytes > s.writeBufferSize && s.dropOldestExcept("") {
	}
	// A topic error cannot be dropped, so a stream whose errors outgrow the
	// write buffer closes, and its client opens it again.
	if s.queuedBytes > s.writeBufferSize && len(s.queue) > 1 {
		s.closed = true
		s.pendingSnapshots = nil
	}
	s.signalReady()
}

func (s *streamSession) topicKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	keys := make([]string, 0, len(s.topics))
	for topicKey := range s.topics {
		keys = append(keys, topicKey)
	}
	slices.Sort(keys)
	return keys
}

func (s *streamSession) bootstrapTopics(ctx context.Context, lastEventID uint64, topics []*multiplexTopic) {
	eligible := make([]*multiplexTopic, 0, len(topics))
	for _, topic := range topics {
		if lastEventID > 0 && !topic.changedSince(lastEventID) {
			continue
		}
		eligible = append(eligible, topic)
	}

	// A list-only bootstrap can share one day load; mixed topic batches retain their ordering.
	allDAGRuns := len(eligible) > 1 && !slices.ContainsFunc(eligible, func(topic *multiplexTopic) bool {
		return topic.topicType != TopicTypeDAGRuns
	})
	if allDAGRuns {
		ctx = persis.WithDAGRunListReadBatch(ctx, persis.NewDAGRunListReadBatch())
		type snapshotResult struct {
			payload         []byte
			attachmentID    uint64
			lastPublishedID uint64
			err             error
		}
		results := make([]snapshotResult, len(eligible))
		for i, topic := range eligible {
			results[i].attachmentID, results[i].lastPublishedID = topic.snapshotState(s)
		}

		var wg sync.WaitGroup
		for i, topic := range eligible {
			wg.Go(func() {
				results[i].payload, results[i].err = topic.fetchPayload(ctx)
			})
		}
		wg.Wait()
		for i, result := range results {
			if result.err != nil {
				continue
			}
			_ = eligible[i].sendSnapshotPayload(
				s,
				result.payload,
				result.attachmentID,
				result.lastPublishedID,
			)
		}
		return
	}

	for _, topic := range eligible {
		if err := topic.sendSnapshot(ctx, s); err != nil {
			continue
		}
	}
}

func (s *streamSession) enqueueMessage(topic string, eventID uint64, data []byte) bool {
	if len(data) == 0 {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return false
	}
	if _, exists := s.topics[topic]; !exists {
		return false
	}
	if s.queuedByTopic == nil {
		s.queuedByTopic = make(map[string]*queuedMessage)
	}
	s.clearPendingSnapshot(topic)

	size := len(data) + 64

	if existing := s.queuedByTopic[topic]; existing != nil {
		s.queuedBytes -= existing.size
		existing.eventID = eventID
		existing.data = data
		existing.size = size
		s.queuedBytes += size
		for i, msg := range s.queue {
			if msg != existing {
				continue
			}
			copy(s.queue[i:], s.queue[i+1:])
			s.queue[len(s.queue)-1] = existing
			break
		}
		for s.queuedBytes > s.writeBufferSize {
			if !s.dropOldestExcept(topic) {
				break
			}
		}
		s.signalReady()
		return true
	}

	for s.queuedBytes+size > s.writeBufferSize && s.dropOldest() {
	}

	// The write buffer bounds queued backlog, not a single message: after
	// evicting older messages, the latest state is always enqueued even when it
	// alone exceeds the buffer. Closing the session here would make unrelated
	// topics unusable and trigger a reconnect that hits the same payload again.
	msg := &queuedMessage{
		topic:   topic,
		eventID: eventID,
		data:    data,
		size:    size,
	}
	s.queue = append(s.queue, msg)
	s.queuedByTopic[topic] = msg
	s.queuedBytes += size
	s.signalReady()
	return true
}

// dropOldest drops the oldest message, and reports whether one was dropped.
// A topic error is never dropped.
func (s *streamSession) dropOldest() bool {
	return s.dropOldestExcept("")
}

func (s *streamSession) dropOldestExcept(topic string) bool {
	for i, msg := range s.queue {
		if msg.event != "" || (topic != "" && msg.topic == topic) {
			continue
		}
		s.dropQueuedMessage(i)
		return true
	}
	return false
}

func (s *streamSession) dropQueuedMessage(index int) {
	msg := s.queue[index]
	s.queue = slices.Delete(s.queue, index, index+1)
	delete(s.queuedByTopic, msg.topic)
	s.queuedBytes -= msg.size
	s.pendingSnapshots = append(s.pendingSnapshots, &pendingSnapshot{topic: s.topics[msg.topic]})
}

func (s *streamSession) clearPendingSnapshot(topic string) {
	s.pendingSnapshots = slices.DeleteFunc(s.pendingSnapshots, func(pending *pendingSnapshot) bool {
		return pending.topic.key == topic
	})
}

func (s *streamSession) nextPendingSnapshot(now time.Time) (*pendingSnapshot, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.queue) > 0 {
		return nil, time.Time{}
	}
	var retryAt time.Time
	for _, pending := range s.pendingSnapshots {
		if !pending.retryAt.After(now) {
			return pending, time.Time{}
		}
		if retryAt.IsZero() || pending.retryAt.Before(retryAt) {
			retryAt = pending.retryAt
		}
	}
	return nil, retryAt
}

func (s *streamSession) finishSnapshotRecovery(pending *pendingSnapshot, err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A replacement marker belongs to a newer eviction or subscription.
	if !slices.Contains(s.pendingSnapshots, pending) {
		return
	}
	if pending.retrier == nil {
		policy := backoff.NewExponentialBackoffPolicy(s.mux.watcherBaseInterval)
		policy.MaxInterval = maxFetchRetryInterval
		pending.retrier = backoff.NewRetrier(policy)
	}
	interval, _ := pending.retrier.Next(err)
	pending.retryAt = time.Now().Add(interval)
	if s.mux.metrics != nil {
		s.mux.metrics.FetchError(string(pending.topic.topicType))
	}
}

func (s *streamSession) popNext() *queuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed || len(s.queue) == 0 {
		return nil
	}

	msg := s.queue[0]
	s.queue[0] = nil
	s.queue = s.queue[1:]
	s.queuedBytes -= msg.size
	if msg.event != "" {
		return msg
	}
	delete(s.queuedByTopic, msg.topic)
	s.lastSeenEventID = msg.eventID
	return msg
}

func (s *streamSession) signalReady() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

func (s *streamSession) writeControl(payload StreamControlEvent) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.writeFrame(0, "control", data)
}

func (s *streamSession) writeFrame(eventID uint64, eventType string, data []byte) error {
	var buf bytes.Buffer
	if eventID > 0 {
		if _, err := fmt.Fprintf(&buf, "id: %d\n", eventID); err != nil {
			return err
		}
	}
	if eventType != "" {
		if _, err := fmt.Fprintf(&buf, "event: %s\n", eventType); err != nil {
			return err
		}
	}
	if _, err := buf.WriteString("data: "); err != nil {
		return err
	}
	if _, err := buf.Write(data); err != nil {
		return err
	}
	if _, err := buf.WriteString("\n\n"); err != nil {
		return err
	}

	if s.slowClientTimeout > 0 {
		_ = s.controller.SetWriteDeadline(time.Now().Add(s.slowClientTimeout))
	}
	if _, err := s.w.Write(buf.Bytes()); err != nil {
		if s.mux.metrics != nil {
			s.mux.metrics.BackpressureDisconnect()
		}
		return err
	}
	s.flusher.Flush()
	if s.slowClientTimeout > 0 {
		_ = s.controller.SetWriteDeadline(time.Time{})
	}
	if s.mux.metrics != nil {
		s.mux.metrics.MessageSent(eventType)
	}
	return nil
}

// writeHeartbeat sends a named heartbeat event (with no id so it does not
// overwrite the client's Last-Event-ID). Unlike an SSE comment, browsers
// deliver a named event to EventSource listeners so clients can detect a
// silently dropped stream.
func (s *streamSession) writeHeartbeat() error {
	return s.writeFrame(0, EventTypeHeartbeat, []byte("{}"))
}

func (s *streamSession) Serve(ctx context.Context) error {
	fetchCtx, cancel := context.WithCancel(s.fetchCtx)
	defer cancel()
	defer s.close()
	ticker := time.NewTicker(s.heartbeatInterval)
	defer ticker.Stop()
	retryTimer := time.NewTimer(time.Hour)
	retryTimer.Stop()
	defer retryTimer.Stop()
	var retryCh <-chan time.Time
	var recovering *pendingSnapshot
	recovered := make(chan error, 1)
	rechecking := false
	rechecked := make(chan error, 1)

	for {
		if ctx.Err() != nil || s.isClosed() {
			return nil
		}
		if recovering == nil {
			pending, retryAt := s.nextPendingSnapshot(time.Now())
			retryTimer.Stop()
			retryCh = nil
			if pending != nil {
				recovering = pending
				// Fetches must not block the sole response writer or its heartbeats.
				go func() {
					recovered <- pending.topic.sendSnapshot(fetchCtx, s)
				}()
			} else if !retryAt.IsZero() {
				retryTimer.Reset(time.Until(retryAt))
				retryCh = retryTimer.C
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-recovered:
			s.finishSnapshotRecovery(recovering, err)
			recovering = nil
		case err := <-rechecked:
			rechecking = false
			if errors.Is(err, ErrUnauthenticated) {
				return nil
			}
		case <-retryCh:
		case <-ticker.C:
			if s.isClosed() {
				return nil
			}
			if err := s.writeHeartbeat(); err != nil {
				return err
			}
			if check := s.mux.recheckStream; check != nil && !rechecking {
				rechecking = true
				// The check may read stores, so it must not block the
				// writer or its heartbeats.
				go func() {
					rechecked <- s.mux.recheckSession(fetchCtx, s, check)
				}()
			}
		case <-s.ready:
			if s.isClosed() {
				return nil
			}
			if msg := s.popNext(); msg != nil {
				event := msg.event
				if event == "" {
					event = "message"
				}
				if err := s.writeFrame(msg.eventID, event, msg.data); err != nil {
					return err
				}
				s.signalReady()
			}
		}
	}
}

type multiplexTopic struct {
	mux *Multiplexer
	// key is the topic as its subscribers name it, and id its key among
	// the topics of every scope.
	key                      string
	id                       string
	scope                    string
	topicType                TopicType
	identifier               string
	fetcher                  FetchFunc
	refreshMode              TopicRefreshMode
	publishOnWake            bool
	clientsMu                sync.RWMutex
	sessions                 map[*streamSession]struct{}
	retiring                 bool
	lastHashBySession        map[*streamSession]string
	lastPublishedIDBySession map[*streamSession]uint64
	attachmentIDBySession    map[*streamSession]uint64
	nextAttachmentID         uint64
	lastChangeEventID        uint64
	stopCh                   chan struct{}
	notifyMu                 sync.Mutex
	notifyCh                 chan struct{}
	pendingBatch             *persis.DAGRunListReadBatch
	pollPending              bool
	pendingPublish           bool // a pending wake asks to publish an unchanged payload
	wg                       sync.WaitGroup
	errorBackoff             backoff.Retrier
	backoffUntil             time.Time
	currentInterval          time.Duration
	minInterval              time.Duration
	maxInterval              time.Duration
	lastPollAt               time.Time
	// settledCheck reports from a fetched payload that the maximum interval
	// has nothing left to catch; settled holds its answer for the last
	// fetch. Only the topic's goroutine reads and writes settled.
	settledCheck func(payload []byte) bool
	settled      bool
	// watches are the in-process readers that hold the topic besides its
	// sessions. clientsMu guards them.
	watches map[*TopicWatch]struct{}
	// started reports that the topic's goroutine runs, from the arrival of
	// its first holder until the topic stops. clientsMu guards it.
	started bool
}

func newMultiplexTopic(
	mux *Multiplexer,
	scope string,
	parsed ParsedTopic,
	fetcher FetchFunc,
	refreshMode TopicRefreshMode,
	publishOnWake bool,
) *multiplexTopic {
	policy := backoff.NewExponentialBackoffPolicy(time.Second)
	policy.MaxInterval = maxFetchRetryInterval

	return &multiplexTopic{
		mux:                      mux,
		key:                      parsed.Key,
		id:                       topicID(scope, parsed.Key),
		scope:                    scope,
		topicType:                parsed.Type,
		identifier:               parsed.Identifier,
		fetcher:                  fetcher,
		refreshMode:              refreshMode,
		publishOnWake:            publishOnWake,
		sessions:                 make(map[*streamSession]struct{}),
		watches:                  make(map[*TopicWatch]struct{}),
		lastHashBySession:        make(map[*streamSession]string),
		lastPublishedIDBySession: make(map[*streamSession]uint64),
		attachmentIDBySession:    make(map[*streamSession]uint64),
		stopCh:                   make(chan struct{}),
		notifyCh:                 make(chan struct{}, 1),
		errorBackoff:             backoff.NewRetrier(policy),
		currentInterval:          mux.watcherBaseInterval,
	}
}

func (t *multiplexTopic) addSession(session *streamSession) bool {
	t.clientsMu.Lock()
	defer t.clientsMu.Unlock()

	if t.retiring {
		return false
	}
	if _, exists := t.sessions[session]; exists {
		return true
	}
	t.nextAttachmentID++
	t.sessions[session] = struct{}{}
	t.attachmentIDBySession[session] = t.nextAttachmentID
	t.startLocked()
	return true
}

// startLocked starts the topic's goroutine unless it runs already. The
// caller holds clientsMu.
func (t *multiplexTopic) startLocked() {
	if t.started {
		return
	}
	t.started = true
	t.start()
}

func (t *multiplexTopic) removeSession(session *streamSession) {
	t.clientsMu.Lock()
	defer t.clientsMu.Unlock()
	delete(t.sessions, session)
	delete(t.lastHashBySession, session)
	delete(t.lastPublishedIDBySession, session)
	delete(t.attachmentIDBySession, session)
}

func (t *multiplexTopic) snapshotState(session *streamSession) (uint64, uint64) {
	t.clientsMu.RLock()
	defer t.clientsMu.RUnlock()
	return t.attachmentIDBySession[session], t.lastPublishedIDBySession[session]
}

func (t *multiplexTopic) sessionList() []*streamSession {
	t.clientsMu.RLock()
	defer t.clientsMu.RUnlock()
	sessions := make([]*streamSession, 0, len(t.sessions))
	for session := range t.sessions {
		sessions = append(sessions, session)
	}
	return sessions
}

func (t *multiplexTopic) sessionCount() int {
	t.clientsMu.RLock()
	defer t.clientsMu.RUnlock()
	return len(t.sessions)
}

func (t *multiplexTopic) isRetiring() bool {
	t.clientsMu.RLock()
	defer t.clientsMu.RUnlock()
	return t.retiring
}

func (t *multiplexTopic) markRetiringIfUnused() bool {
	t.clientsMu.Lock()
	defer t.clientsMu.Unlock()
	if t.retiring || len(t.sessions) > 0 || len(t.watches) > 0 {
		return false
	}
	t.retiring = true
	return true
}

// changedSince reports whether a client that saw the event lastEventID may
// miss a change of the topic. A topic that has published nothing, as one
// made again after its last subscriber left, may have changed meanwhile.
func (t *multiplexTopic) changedSince(lastEventID uint64) bool {
	t.clientsMu.RLock()
	defer t.clientsMu.RUnlock()
	return t.lastChangeEventID == 0 || t.lastChangeEventID > lastEventID
}

func (t *multiplexTopic) start() {
	t.wg.Go(func() {
		timer := time.NewTimer(time.Hour)
		if !timer.Stop() {
			<-timer.C
		}
		defer timer.Stop()

		var timerCh <-chan time.Time
		// deferredWake marks a timer that stands in for a wake held back by
		// the minimum interval; idle marks one set only by the maximum
		// interval, which a wake may bring forward. deferredPublish
		// reports that a wake held back asks to publish.
		deferredWake, idle, deferredPublish := false, false, false
		// scheduleNext arms the timer for the next refetch no wake asks for.
		scheduleNext := func() {
			switch {
			case t.refreshMode == TopicRefreshModePolling:
				t.resetTimer(timer, &timerCh, t.pollInterval())
			case t.maxInterval > 0 && !t.settled:
				t.resetTimer(timer, &timerCh, t.maxInterval)
				idle = true
			default:
				t.stopTimer(timer, &timerCh)
			}
		}
		if t.refreshMode == TopicRefreshModePolling {
			t.resetTimer(timer, &timerCh, 0)
		} else {
			scheduleNext()
		}

		for {
			select {
			case <-t.mux.ctx.Done():
				return
			case <-t.stopCh:
				return
			case <-timerCh:
				timerCh = nil
				idle = false
				t.poll(deferredWake && deferredPublish && t.publishOnWake, nil)
				deferredWake, deferredPublish = false, false
				if delay, shouldRetry := t.nextRetryDelay(); shouldRetry {
					t.resetTimer(timer, &timerCh, delay)
					continue
				}
				scheduleNext()
			case <-t.notifyCh:
				batch, publish := t.takePendingWake()
				if wait := t.wakeDelay(); wait > 0 {
					// A pending timer refetches soon enough; otherwise defer
					// this wake to the end of the interval.
					if timerCh == nil || idle {
						t.resetTimer(timer, &timerCh, wait)
						deferredWake, idle = true, false
					}
					deferredPublish = deferredPublish || publish
					continue
				}
				idle = false
				t.poll(publish && t.publishOnWake, batch)
				if delay, shouldRetry := t.nextRetryDelay(); shouldRetry {
					t.resetTimer(timer, &timerCh, delay)
					continue
				}
				scheduleNext()
			}
		}
	})
}

// pollInterval is the polling period, never shorter than the minimum interval.
func (t *multiplexTopic) pollInterval() time.Duration {
	return max(t.currentInterval, t.minInterval)
}

// wakeDelay is how long a wake must wait to respect the minimum interval,
// which stretches to the adaptive interval when fetches are slow.
func (t *multiplexTopic) wakeDelay() time.Duration {
	if t.minInterval <= 0 || t.lastPollAt.IsZero() {
		return 0
	}
	return max(t.minInterval, t.currentInterval) - time.Since(t.lastPollAt)
}

func (t *multiplexTopic) stop() {
	select {
	case <-t.stopCh:
	default:
		close(t.stopCh)
	}
	t.wg.Wait()
}

// requestPoll asks for a refetch, which a topic that publishes on wake
// publishes even when its payload is unchanged.
func (t *multiplexTopic) requestPoll(batch *persis.DAGRunListReadBatch) {
	t.wake(batch, true)
}

// wake asks for a refetch, which publishes an unchanged payload only when
// publish is set and the topic publishes on wake.
func (t *multiplexTopic) wake(batch *persis.DAGRunListReadBatch, publish bool) {
	t.notifyMu.Lock()
	t.pendingBatch = batch
	t.pendingPublish = t.pendingPublish || publish
	if t.pollPending {
		t.notifyMu.Unlock()
		return
	}
	t.pollPending = true
	t.notifyMu.Unlock()
	t.notifyCh <- struct{}{}
}

// takePendingWake returns the pending wake's batch and whether it asks to
// publish an unchanged payload.
func (t *multiplexTopic) takePendingWake() (*persis.DAGRunListReadBatch, bool) {
	t.notifyMu.Lock()
	defer t.notifyMu.Unlock()
	batch, publish := t.pendingBatch, t.pendingPublish
	t.pendingBatch, t.pendingPublish = nil, false
	t.pollPending = false
	return batch, publish
}

func (t *multiplexTopic) stopTimer(timer *time.Timer, timerCh *<-chan time.Time) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	*timerCh = nil
}

func (t *multiplexTopic) resetTimer(timer *time.Timer, timerCh *<-chan time.Time, delay time.Duration) {
	t.stopTimer(timer, timerCh)
	timer.Reset(delay)
	*timerCh = timer.C
}

func (t *multiplexTopic) nextRetryDelay() (time.Duration, bool) {
	if t.backoffUntil.IsZero() {
		return 0, false
	}
	delay := max(time.Until(t.backoffUntil), 0)
	return delay, true
}

func (t *multiplexTopic) poll(forcePublish bool, batch *persis.DAGRunListReadBatch) {
	if time.Now().Before(t.backoffUntil) {
		return
	}
	t.lastPollAt = time.Now()

	t.clientsMu.RLock()
	sessions := make([]*streamSession, 0, len(t.sessions))
	for session := range t.sessions {
		sessions = append(sessions, session)
	}
	watches := make([]*TopicWatch, 0, len(t.watches))
	for w := range t.watches {
		watches = append(watches, w)
	}
	t.clientsMu.RUnlock()

	// A watch's reader reads the resource itself, so the watch learns only
	// that the topic refetched.
	for _, w := range watches {
		w.signal()
	}

	var totalSuccessFetchDuration time.Duration
	var successCount int
	var firstErr error
	// The topic settles only when every session fetched a settled payload: a
	// session whose fetch failed still holds an earlier payload.
	settled := t.settledCheck != nil
	defer func() { t.settled = settled && firstErr == nil && successCount > 0 }()

	for _, session := range sessions {
		start := time.Now()
		fetchCtx := session.fetchCtx
		if batch != nil {
			fetchCtx = persis.WithDAGRunListReadBatch(fetchCtx, batch)
		}
		payload, err := t.fetchPayload(fetchCtx)
		fetchDuration := time.Since(start)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		totalSuccessFetchDuration += fetchDuration
		if settled && !t.settledCheck(payload) {
			settled = false
		}
		successCount++
		if t.mux.metrics != nil {
			t.mux.metrics.RecordFetchDuration(string(t.topicType), fetchDuration)
		}

		hash := computeHash(payload)
		data, err := buildMessageData(t.key, payload)
		if err != nil {
			continue
		}

		session.publishMu.Lock()
		t.clientsMu.Lock()
		if _, ok := t.sessions[session]; !ok {
			t.clientsMu.Unlock()
			session.publishMu.Unlock()
			continue
		}
		if hash == t.lastHashBySession[session] && !forcePublish {
			t.clientsMu.Unlock()
			session.publishMu.Unlock()
			continue
		}
		t.lastHashBySession[session] = hash
		eventID := t.mux.nextID()
		t.lastPublishedIDBySession[session] = eventID
		t.lastChangeEventID = eventID
		t.clientsMu.Unlock()
		session.enqueueMessage(t.key, eventID, data)
		session.publishMu.Unlock()
	}

	if firstErr != nil && t.mux.metrics != nil {
		t.mux.metrics.FetchError(string(t.topicType))
	}
	if successCount == 0 && firstErr != nil {
		interval, _ := t.errorBackoff.Next(firstErr)
		t.backoffUntil = time.Now().Add(interval)
		return
	}
	if successCount == 0 {
		// Only watches hold the topic, so no failed fetch holds it back.
		t.backoffUntil = time.Time{}
		t.errorBackoff.Reset()
		return
	}

	fetchDuration := totalSuccessFetchDuration / time.Duration(successCount)
	t.backoffUntil = time.Time{}
	t.errorBackoff.Reset()
	t.currentInterval = time.Duration(
		float64(max(t.mux.watcherBaseInterval, min(intervalMultiplier*fetchDuration, t.mux.watcherMaxInterval)))*smoothingFactor +
			float64(t.currentInterval)*(1-smoothingFactor),
	)
}

func (t *multiplexTopic) sendSnapshot(ctx context.Context, session *streamSession) error {
	attachmentID, lastPublishedID := t.snapshotState(session)
	payload, err := t.fetchPayload(ctx)
	if err != nil {
		return err
	}
	return t.sendSnapshotPayload(session, payload, attachmentID, lastPublishedID)
}

func (t *multiplexTopic) sendSnapshotPayload(
	session *streamSession,
	payload []byte,
	attachmentID uint64,
	lastPublishedID uint64,
) error {
	hash := computeHash(payload)
	data, err := buildMessageData(t.key, payload)
	if err != nil {
		return err
	}

	session.publishMu.Lock()
	defer session.publishMu.Unlock()

	t.clientsMu.Lock()
	if _, ok := t.sessions[session]; !ok {
		t.clientsMu.Unlock()
		return nil
	}
	if t.attachmentIDBySession[session] != attachmentID {
		t.clientsMu.Unlock()
		return nil
	}
	if t.lastPublishedIDBySession[session] != lastPublishedID {
		t.clientsMu.Unlock()
		return nil
	}
	t.lastHashBySession[session] = hash
	eventID := t.mux.nextID()
	t.lastPublishedIDBySession[session] = eventID
	if t.lastChangeEventID == 0 {
		t.lastChangeEventID = eventID
	}
	t.clientsMu.Unlock()
	session.enqueueMessage(t.key, eventID, data)
	return nil
}

func (t *multiplexTopic) fetchPayload(ctx context.Context) (_ []byte, err error) {
	// Fetches run on background goroutines, where a panic would end the process.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("fetch for topic %s panicked: %v", t.key, r)
			logger.Error(ctx, "SSE topic fetch panicked",
				tag.Error(err),
				slog.String("stack", string(debug.Stack())),
			)
		}
	}()
	response, err := t.fetcher(ctx, t.identifier)
	if err != nil {
		return nil, err
	}
	return json.Marshal(response)
}

func buildMessageData(topic string, payload []byte) ([]byte, error) {
	return json.Marshal(messageEnvelope{
		Topic:   topic,
		Payload: json.RawMessage(payload),
	})
}

func parseInitialTopics(query map[string][]string) []string {
	rawTopics := make([]string, 0)
	for _, topic := range query["topic"] {
		if strings.TrimSpace(topic) != "" {
			rawTopics = append(rawTopics, topic)
		}
	}
	if len(rawTopics) > 0 {
		return rawTopics
	}

	for _, group := range query["topics"] {
		for topic := range strings.SplitSeq(group, ",") {
			if strings.TrimSpace(topic) != "" {
				rawTopics = append(rawTopics, topic)
			}
		}
	}
	return rawTopics
}
