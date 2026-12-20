// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
)

// TopicMutationRequest updates the topic set for a multiplexed SSE session.
type TopicMutationRequest struct {
	SessionID string   `json:"sessionID"`
	Add       []string `json:"add"`
	Remove    []string `json:"remove"`
}

// localOnlyTopicTypes are the topics that a stream for a remote node refuses.
// Their data is kept by each server for itself, and a remote node would
// read it with the credential this server stores for it.
var localOnlyTopicTypes = map[TopicType]bool{
	TopicTypeConnectionAttention: true,
}

// maxTopicMutationBytes bounds the topic mutation body read before it is
// passed to a remote node.
const maxTopicMutationBytes = 1 << 20

// projectQueryParams are the stream parameters that name its project.
var projectQueryParams = []string{"project", "library"}

// MultiplexHandler serves the multiplexed SSE stream and topic mutation API.
type MultiplexHandler struct {
	mux          *Multiplexer
	nodeResolver *remotenode.Resolver
	resolveScope func(ctx context.Context, query url.Values) (string, context.Context, error)
}

// NewMultiplexHandler creates a handler for multiplexed SSE endpoints.
// resolveScope, when set, resolves the project that the parameters of a
// stream name for the caller of ctx: it returns the scope of the project's
// topics, empty for the default project, and the context that the topics
// of the stream fetch with. Its error closes the stream's project topics
// to that caller. A nil resolveScope serves every stream the default
// scope.
func NewMultiplexHandler(
	mux *Multiplexer,
	nodeResolver *remotenode.Resolver,
	resolveScope func(ctx context.Context, query url.Values) (string, context.Context, error),
) *MultiplexHandler {
	return &MultiplexHandler{
		mux:          mux,
		nodeResolver: nodeResolver,
		resolveScope: resolveScope,
	}
}

// scopeOf resolves the project that query names for the caller of ctx.
func (h *MultiplexHandler) scopeOf(ctx context.Context, query url.Values) (streamScope, context.Context) {
	scope := streamScope{query: url.Values{}}
	for _, param := range projectQueryParams {
		if values, ok := query[param]; ok {
			scope.query[param] = values
		}
	}
	if h.resolveScope == nil {
		return scope, ctx
	}
	key, scoped, err := h.resolveScope(ctx, scope.query)
	if err != nil {
		scope.err = err
		return scope, ctx
	}
	scope.key = key
	return scope, scoped
}

// HandleStream opens the multiplexed SSE stream.
func (h *MultiplexHandler) HandleStream(w http.ResponseWriter, r *http.Request) {
	SetSSEHeaders(w)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	remoteNode := r.URL.Query().Get("remoteNode")
	if remoteNode != "" && remoteNode != "local" {
		if namesLocalOnlyTopic(parseInitialTopics(r.URL.Query())) {
			writeLocalOnlyTopicError(w)
			return
		}
		h.proxyStreamToRemoteNode(w, r, remoteNode)
		return
	}

	lastEventID, err := parseLastEventID(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_last_event_id", err.Error())
		return
	}
	if lastEventID > 0 && !h.mux.acceptsLastEventID(strings.TrimSpace(r.URL.Query().Get("streamEpoch")), lastEventID) {
		lastEventID = 0
	}

	scope, ctx := h.scopeOf(r.Context(), r.URL.Query())
	result, err := h.mux.createScopedSession(ctx, w, parseInitialTopics(r.URL.Query()), lastEventID, scope)
	if err != nil {
		http.Error(w, "unable to open SSE stream", http.StatusServiceUnavailable)
		return
	}
	defer h.mux.removeSession(result.session)

	if err := result.session.writeControl(result.control); err != nil {
		return
	}
	if !h.bootstrapWithHeartbeats(r.Context(), ctx, result.session, lastEventID, result.topics) {
		h.mux.removeSessionAsync(result.session)
		return
	}
	_ = result.session.Serve(r.Context())
}

// bootstrapWithHeartbeats fetches initial topic snapshots (and runs any
// post-bootstrap authorization recheck when fetching outlasted a heartbeat)
// while keeping heartbeats flowing from the sole response-writer goroutine.
// Queued snapshots are not written to the wire until Serve runs after
// authorization succeeds, and the phase is bounded by bootstrapTimeout so a
// stalled read or recheck closes the stream instead of keeping clients waiting
// indefinitely on heartbeats.
func (h *MultiplexHandler) bootstrapWithHeartbeats(
	reqCtx context.Context,
	fetchCtx context.Context,
	session *streamSession,
	lastEventID uint64,
	topics []*multiplexTopic,
) bool {
	if len(topics) == 0 {
		return true
	}
	bootCtx, cancelBoot := context.WithTimeout(fetchCtx, h.mux.bootstrapTimeout)
	defer cancelBoot()
	done := make(chan bool, 1)
	go func() {
		started := time.Now()
		session.bootstrapTopics(bootCtx, lastEventID, topics)
		if bootCtx.Err() != nil || session.isClosed() {
			done <- false
			return
		}
		if check := h.mux.recheckStream; check != nil && time.Since(started) >= h.mux.heartbeatInterval {
			if errors.Is(h.mux.recheckSession(bootCtx, session, check), ErrUnauthenticated) {
				done <- false
				return
			}
		}
		done <- true
	}()

	ticker := time.NewTicker(session.heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case ok := <-done:
			return ok && reqCtx.Err() == nil && !session.isClosed()
		case <-reqCtx.Done():
			cancelBoot()
			return false
		case <-bootCtx.Done():
			cancelBoot()
			return false
		case <-ticker.C:
			if session.isClosed() {
				cancelBoot()
				return false
			}
			if err := session.writeHeartbeat(); err != nil {
				cancelBoot()
				return false
			}
		}
	}
}

// HandleTopicMutation adds and removes topics for an existing stream.
func (h *MultiplexHandler) HandleTopicMutation(w http.ResponseWriter, r *http.Request) {
	remoteNode := r.URL.Query().Get("remoteNode")
	if remoteNode != "" && remoteNode != "local" {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxTopicMutationBytes))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "unreadable request body")
			return
		}
		// A body this server cannot read is refused, so that the node never
		// reads topics that this check did not see.
		var req TopicMutationRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
			return
		}
		if namesLocalOnlyTopic(req.Add) {
			writeLocalOnlyTopicError(w)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.proxyTopicMutationToRemoteNode(w, r, remoteNode)
		return
	}

	var req TopicMutationRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	if req.SessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "sessionID is required")
		return
	}

	session, err := h.mux.getSession(req.SessionID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "unknown_session", "unknown_session")
		return
	}
	if err := h.checkMutationProject(r.URL.Query(), session); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	scopeErr := h.checkMutationScope(r.Context(), session)
	// The topics that a mutation adds are checked and read as the stream's
	// caller, as its other topics are, so a stream never shows what its own
	// caller may not read. The mutation's request still bounds the reads.
	ctx, cancel := context.WithCancel(session.fetchCtx)
	defer cancel()
	defer context.AfterFunc(r.Context(), cancel)()
	result, err := h.mux.mutate(ctx, session, req.Add, req.Remove, scopeErr)
	if err != nil {
		switch {
		case errors.Is(err, ErrUnknownSession):
			writeJSONError(w, http.StatusNotFound, "unknown_session", "unknown_session")
		case errors.Is(err, ErrTooManyTopics):
			writeJSONError(w, http.StatusBadRequest, "too_many_topics", err.Error())
		case errors.Is(err, ErrConflictingTopicMutation):
			writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid_topic", err.Error())
		}
		return
	}

	if len(result.added) > 0 {
		if session, sessionErr := h.mux.getSession(req.SessionID); sessionErr == nil {
			session.bootstrapTopics(ctx, 0, result.added)
		}
	}

	writeJSON(w, result.statusCode, result.response)
}

// checkMutationProject refuses a topic mutation whose parameters name a
// project other than the one its stream serves. Every topic of a stream
// belongs to the stream's project, so a mutation may only repeat it.
func (h *MultiplexHandler) checkMutationProject(query url.Values, session *streamSession) error {
	if h.resolveScope == nil {
		return nil
	}
	for _, param := range projectQueryParams {
		values, ok := query[param]
		if !ok {
			continue
		}
		stream := session.scope.query[param]
		if param == "project" {
			// No project names the default one.
			values, stream = namedProject(values), namedProject(stream)
		}
		if !slices.EqualFunc(values, stream, strings.EqualFold) {
			return fmt.Errorf("the stream of this session serves %s; open a stream with %s=%s to watch topics there",
				describeProject(session.scope.query), param, strings.Join(values, ","))
		}
	}
	return nil
}

// namedProject returns the project values of a query, with the default
// project's name for none.
func namedProject(values []string) []string {
	if len(values) == 0 || (len(values) == 1 && values[0] == "") {
		return []string{project.DefaultName}
	}
	return values
}

// describeProject names the project that the stream parameters query name.
func describeProject(query url.Values) string {
	name := query.Get("project")
	if name == "" {
		name = project.DefaultName
	}
	desc := fmt.Sprintf("project %q", name)
	if library := query.Get("library"); library != "" {
		desc += " with library=" + library
	}
	return desc
}

// checkMutationScope resolves the project of session again for the caller
// of a topic mutation, whose access may differ from the stream's, and tells
// why the mutation may not add project topics.
func (h *MultiplexHandler) checkMutationScope(ctx context.Context, session *streamSession) error {
	scope, _ := h.scopeOf(ctx, session.scope.query)
	if scope.err != nil {
		return scope.err
	}
	if session.scope.err != nil {
		return fmt.Errorf("the stream opened while %s could not be served; open a new stream", describeProject(session.scope.query))
	}
	if scope.key != session.scope.key {
		return fmt.Errorf("the stream's %s was deleted or replaced since the stream opened; open a new stream", describeProject(session.scope.query))
	}
	return nil
}

// namesLocalOnlyTopic reports whether raw names a topic of
// localOnlyTopicTypes.
func namesLocalOnlyTopic(raw []string) bool {
	for _, topic := range raw {
		if parsed, err := ParseTopic(topic); err == nil && localOnlyTopicTypes[parsed.Type] {
			return true
		}
	}
	return false
}

func writeLocalOnlyTopicError(w http.ResponseWriter) {
	writeJSONError(w, http.StatusForbidden, "forbidden", "connection topics are kept by each server and cannot be read from a remote node")
}

func parseLastEventID(r *http.Request) (uint64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("lastEventId"))
	if raw == "" {
		raw = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	if raw == "" {
		return 0, nil
	}

	var lastEventID uint64
	if _, err := fmt.Sscanf(raw, "%d", &lastEventID); err != nil {
		return 0, err
	}
	return lastEventID, nil
}

func (h *MultiplexHandler) proxyStreamToRemoteNode(w http.ResponseWriter, r *http.Request, nodeName string) {
	node, ok := h.resolveNode(w, r, nodeName)
	if !ok {
		return
	}

	// The node serves the stream with its own credential, so the caller's
	// are checked here at each heartbeat, as a local stream's are.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.mux.recheckStream != nil {
		go recheckProxy(ctx, h.mux.heartbeatInterval, h.mux.recheckStream, cancel)
	}
	req, err := newRemoteEventRequest(ctx, http.MethodGet, node, "/events/stream", r.URL.Query(), nil)
	if err != nil {
		http.Error(w, "failed to create proxy request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	node.ApplyAuth(req)

	resp, err := doRemoteEventRequest(newProxyHTTPClient(node.SkipTLSVerify), req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, "failed to connect to remote node", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		copyJSONResponse(w, resp)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	if redact := h.mux.redactRemoteDAG; redact != nil {
		if err := streamRemoteEvents(ctx, w, flusher, resp.Body, redact); err != nil && ctx.Err() == nil {
			logger.Warn(ctx, "Remote node stream ended", tag.Error(err))
		}
		return
	}
	streamResponse(w, flusher, resp.Body)
}

// recheckProxy calls check at each interval until ctx ends, and cancel once
// a check fails: a proxied stream cannot end single topics.
func recheckProxy(ctx context.Context, interval time.Duration, check func(context.Context) error, cancel func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := check(ctx); err != nil {
				cancel()
				return
			}
		}
	}
}

func (h *MultiplexHandler) proxyTopicMutationToRemoteNode(w http.ResponseWriter, r *http.Request, nodeName string) {
	node, ok := h.resolveNode(w, r, nodeName)
	if !ok {
		return
	}

	req, err := newRemoteEventRequest(r.Context(), http.MethodPost, node, "/events/stream/topics", r.URL.Query(), r.Body)
	if err != nil {
		http.Error(w, "failed to create proxy request", http.StatusInternalServerError)
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	node.ApplyAuth(req)

	resp, err := doRemoteEventRequest(newProxyHTTPClient(node.SkipTLSVerify), req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		http.Error(w, "failed to connect to remote node", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	copyJSONResponse(w, resp)
}

func (h *MultiplexHandler) resolveNode(w http.ResponseWriter, r *http.Request, nodeName string) (*remotenode.RemoteNode, bool) {
	if h.nodeResolver == nil {
		http.Error(w, "remote node resolution not available", http.StatusServiceUnavailable)
		return nil, false
	}
	node, err := h.nodeResolver.GetByName(r.Context(), nodeName)
	if err != nil {
		http.Error(w, fmt.Sprintf("unknown remote node: %s", nodeName), http.StatusBadRequest)
		return nil, false
	}
	return node, true
}

func buildRemoteStreamURL(baseURL string, query url.Values) string {
	return buildRemoteEventURL(baseURL, "/events/stream", query)
}

func buildRemoteTopicMutationURL(baseURL string, query url.Values) string {
	return buildRemoteEventURL(baseURL, "/events/stream/topics", query)
}

func buildRemoteEventURL(baseURL, route string, query url.Values) string {
	u, err := buildValidatedRemoteEventURL(baseURL, route, query)
	if err != nil {
		return strings.TrimSuffix(baseURL, "/") + route
	}
	return u.String()
}

func newRemoteEventRequest(ctx context.Context, method string, node *remotenode.RemoteNode, route string, query url.Values, body io.Reader) (*http.Request, error) {
	u, err := buildValidatedRemoteEventURL(node.APIBaseURL, route, query)
	if err != nil {
		return nil, err
	}
	return http.NewRequestWithContext(ctx, method, u.String(), body) //nolint:gosec // target URL is built from a validated remote-node base URL.
}

func buildValidatedRemoteEventURL(baseURL, route string, query url.Values) (*url.URL, error) {
	u, err := remotenode.ParseAPIBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(route, "/")
	u.RawPath = ""
	u.RawQuery = cleanRemoteEventQuery(query).Encode()
	return u, nil
}

func cleanRemoteEventQuery(query url.Values) url.Values {
	cloned := make(url.Values, len(query))
	for key, values := range query {
		copied := make([]string, len(values))
		copy(copied, values)
		cloned[key] = copied
	}
	cloned.Del("remoteNode")
	cloned.Del("token")
	return cloned
}

func doRemoteEventRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	return client.Do(req) //nolint:gosec // request URL is constrained by newRemoteEventRequest.
}

func newProxyHTTPClient(skipTLSVerify bool) *http.Client {
	return &http.Client{
		Timeout: 0,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: skipTLSVerify, //nolint:gosec
				MinVersion:         tls.VersionTLS12,
			},
			MaxIdleConns:       10,
			IdleConnTimeout:    90 * time.Second,
			DisableCompression: true,
		},
	}
}

func copyJSONResponse(w http.ResponseWriter, resp *http.Response) {
	if contentType := resp.Header.Get("Content-Type"); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func writeJSON(w http.ResponseWriter, statusCode int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, statusCode int, code, message string) {
	writeJSON(w, statusCode, map[string]string{
		"error":   code,
		"message": message,
	})
}
