// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Sentinel errors for SSE operations.
var (
	ErrStreamingNotSupported = errors.New("streaming not supported")
	ErrQueryTooLong          = errors.New("query string exceeds maximum length")
)

// Event type constants for SSE messages.
const (
	EventTypeData      = "data"
	EventTypeHeartbeat = "heartbeat"
	EventTypeConnected = "connected"
	EventTypeError     = "error"
)

// Default configuration constants for the multiplexer.
const (
	defaultMaxClients   = 1000
	heartbeatInterval   = 10 * time.Second
	defaultBaseInterval = time.Second      // Minimum polling interval
	defaultMaxInterval  = 10 * time.Second // Maximum polling interval cap
	intervalMultiplier  = 3                // interval = multiplier * fetchDuration
	smoothingFactor     = 0.3              // EMA alpha: weight for new value (0.3 = 30% new, 70% old)
)

// TopicRefreshMode controls how a topic stays fresh after its initial snapshot.
type TopicRefreshMode string

const (
	// TopicRefreshModePolling continuously refetches while subscribers are present.
	TopicRefreshModePolling TopicRefreshMode = "polling"
	// TopicRefreshModeOnDemand refetches only on explicit wakeups, with retry-backoff on errors.
	TopicRefreshModeOnDemand TopicRefreshMode = "on_demand"
)

// TopicType identifies the type of data being watched.
type TopicType string

// Topic type constants. Each has a registered fetcher function.
// Identifier formats:
//   - TopicTypeDAGRun: "dagName/dagRunId"
//   - TopicTypeSubDAGRun: "dagName/dagRunId/subDAGRunId"
//   - TopicTypeDAG: "fileName"
//   - TopicTypeDAGHistory: "fileName", or "fileName?includeBackfill=true"
//     to list the DAG's backfill runs too
//   - TopicTypeDAGRunLogs: "dagName/dagRunId"
//   - TopicTypeStepLog: "dagName/dagRunId/stepName"
//   - TopicTypeStepErrorLog: "dagName/dagRunId/stepName"
//   - TopicTypeDAGRuns: URL query string (e.g., "limit=50&offset=0")
//   - TopicTypeDAGRunActivity: URL query string (e.g., "hours=24")
//   - TopicTypeQueueItems: "queueName"
//   - TopicTypeQueues: URL query string
//   - TopicTypeDAGsList: URL query string (e.g., "page=1&perPage=100&name=mydag")
//   - TopicTypeDAGRunChanges: "all", its only identifier
//   - TopicTypeDAGRunNotices: "all" for the runs of the stream's namespace,
//     or "allnamespaces" for those of every namespace the subscriber can see
//   - TopicTypeServiceDAGs: URL query string (e.g., "workspace=ops")
//   - TopicTypeWikiPage: Wiki page path (e.g., "runbooks/deployment")
//   - TopicTypeWikiTree: URL query string (e.g., "page=1&perPage=200")
//   - TopicTypeBackfill: backfill ID
//   - TopicTypeConnectionAttention: "all", its only identifier
const (
	TopicTypeDAGRun     TopicType = "dagrun"
	TopicTypeSubDAGRun  TopicType = "subdagrun"
	TopicTypeDAG        TopicType = "dag"
	TopicTypeDAGHistory TopicType = "daghistory"
	TopicTypeDAGRunLogs TopicType = "dagrunlogs"
	// TopicTypeStepLog streams the stdout of a step.
	TopicTypeStepLog TopicType = "steplog"
	// TopicTypeStepErrorLog streams the stderr of a step.
	TopicTypeStepErrorLog TopicType = "steperrorlog"
	TopicTypeDAGRuns      TopicType = "dagruns"
	// TopicTypeDAGRunActivity streams the aggregated activity of a window
	// that ends now.
	TopicTypeDAGRunActivity TopicType = "dagrunactivity"
	TopicTypeQueueItems     TopicType = "queueitems"
	TopicTypeQueues         TopicType = "queues"
	TopicTypeDAGsList       TopicType = "dagslist"
	// TopicTypeDAGRunChanges streams the DAG files whose root runs changed
	// lately, so that a DAG list reads the activity of those DAGs again.
	TopicTypeDAGRunChanges TopicType = "dagrunchanges"
	// TopicTypeDAGRunNotices streams the latest changes of root runs that the
	// run events tell of, for clients that notify the user.
	TopicTypeDAGRunNotices TopicType = "dagrunnotices"
	// TopicTypeServiceDAGs streams the DAGs that set a restart policy, with a
	// compact state that stays the same while a service DAG keeps running.
	TopicTypeServiceDAGs TopicType = "servicedags"
	TopicTypeWikiPage    TopicType = "wikipage"
	TopicTypeWikiTree    TopicType = "wikitree"
	// TopicTypeBackfill streams one backfill: its status, the slots in each
	// state, and why it waits.
	TopicTypeBackfill TopicType = "backfill"
	// TopicTypeConnectionAttention streams how many of the connections the
	// subscriber can see need reconnecting.
	TopicTypeConnectionAttention TopicType = "connectionattention"
	// TopicTypeLegacyDoc is the deprecated alias for TopicTypeWikiPage.
	TopicTypeLegacyDoc TopicType = "doc"
	// TopicTypeLegacyDocTree is the deprecated alias for TopicTypeWikiTree.
	TopicTypeLegacyDocTree TopicType = "doctree"
)

// FetchFunc fetches data for a given identifier. The returned data is JSON
// marshaled and sent to clients with the same structure as the REST API.
type FetchFunc func(ctx context.Context, identifier string) (any, error)

// computeHash returns a short hex digest of the given data for change detection.
func computeHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:8])
}

// maxQueryLength is the maximum length of a sanitized query string used as a topic identifier.
const maxQueryLength = 4096

// SetSSEHeaders sets the standard headers required for SSE responses.
func SetSSEHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	// no-transform keeps a compressing proxy, such as a development server,
	// from holding events back in its buffer.
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

// streamResponse copies data from the response body to the client.
func streamResponse(w http.ResponseWriter, flusher http.Flusher, body io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			flusher.Flush()
		}
		if readErr != nil {
			return
		}
	}
}

// parseAndSanitizeQuery parses and sanitizes a URL query string,
// removing sensitive parameters and enforcing a maximum length.
func parseAndSanitizeQuery(rawQuery string) (string, error) {
	if rawQuery == "" {
		return "", nil
	}

	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", err
	}

	// Remove sensitive parameters that should not be part of topic identity
	values.Del("token")
	values.Del("remoteNode")

	result := values.Encode()
	if len(result) > maxQueryLength {
		return "", ErrQueryTooLong
	}
	return result, nil
}
