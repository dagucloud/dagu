// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// dagu_watch is dagu_read that waits for its result to change:
//
//	read ──▶ version ≠ since ──▶ return the result
//	  │ equal
//	  ▼
//	watch the live-update topic of the resource, which the Web UI shares
//	  │
//	  ▼
//	read again at each refetch of the topic ──▶ changed: return the result
//	  │ timeout                                     unchanged: wait again
//	  ▼
//	return changed=false without data
//
// A watch reads only its own resource, and only when the topic refetches,
// so it costs what a browser tab showing the same resource costs. Its reads
// are spaced as the topic's refetches are, so slow storage slows a watch
// down rather than keeps it reading.

const (
	watchFieldSince              = "since"
	watchFieldWaitTimeoutSeconds = "waitTimeoutSeconds"

	watchDefaultTimeoutSeconds = 60
	watchMaxTimeoutSeconds     = 300

	// watchReadSpacing is the least time from the start of one read of a
	// watch to the next, and watchReadSpacingFactor the least multiple of
	// the read's duration.
	watchReadSpacing       = time.Second
	watchReadSpacingFactor = 3

	// latestRunAlias names the latest run of a DAG where a read takes a
	// DAG-run ID.
	latestRunAlias = "latest"
)

const watchToolDescription = "Wait until a dagu_read result changes, instead of polling dagu_read. " +
	"Watches a run (target=run with name and dagRunId, and subRunId for a child run), a DAG (target=dag), or a DAG's YAML (target=dag_spec), or the dagu:// URI of a run, child run, or DAG spec. " +
	"The result is the dagu_read result with version and changed. Without since, it returns the current result at once. " +
	"With since, the version of an earlier result, it returns once the result differs, or after waitTimeoutSeconds with changed=false and no data. " +
	"A run's result holds its own steps: a step that calls a child run changes once that child run as a whole ends or waits for a person, and a parallel step once all its child runs have. To follow a child run's own steps, watch it with subRunId."

// watchInput is a dagu_watch call: the read whose result it waits on, and
// the version of that result that the caller holds.
type watchInput struct {
	read    readInput
	since   string
	timeout time.Duration
}

func watchToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"target": {
				"type": "string",
				"enum": ["run", "dag", "dag_spec"],
				"description": "What to watch, as dagu_read reads it: run, dag, or dag_spec. Omit when uri is given."
			},
			"name": {
				"type": "string",
				"description": "DAG name. Required with target."
			},
			"dagRunId": {
				"type": "string",
				"description": "DAG-run ID of the run, or of the root run of subRunId. Required for run. latest is not taken: watch the run it names."
			},
			"subRunId": {
				"type": "string",
				"description": "Child DAG-run ID under the root run that name and dagRunId identify. Optional for run."
			},
			"uri": {
				"type": "string",
				"description": "dagu:// URI of a run, child run, or DAG spec to watch, instead of target and its fields."
			},
			"since": {
				"type": "string",
				"description": "version of an earlier dagu_watch result. Omit to get the current result and its version at once."
			},
			"waitTimeoutSeconds": {
				"type": "integer",
				"minimum": 1,
				"maximum": 300,
				"description": "Maximum seconds to wait for a change. Defaults to 60."
			}
		},
		"additionalProperties": false
	}`)
}

func (svc *Service) watchTool(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	input, inputErr := parseWatchToolInput(req.Params.Arguments, svc.namespacesEnabled())
	if inputErr != nil {
		return readErrorResult(inputErr), nil
	}

	scoped, scopeErr := svc.readScope(ctx, input.read)
	result, output, err := auditToolCall(scoped, svc.api, req, toolWatch, readAuditMetadata(input.read), func(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
		if scopeErr != nil {
			return nil, nil, scopeErr
		}
		return svc.watchRead(ctx, input)
	})
	if err != nil {
		return readErrorResult(svc.readFailure(scoped, input.read, err, scopeErr == nil)), nil
	}
	result.StructuredContent = output
	return result, nil
}

// parseWatchToolInput parses the watch tool's arguments: since and
// waitTimeoutSeconds, and the fields of the read to watch, which parse as
// dagu_read parses them.
func parseWatchToolInput(raw json.RawMessage, namespaces bool) (watchInput, *readToolError) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return watchInput{}, invalidToolInput("Tool input must be a JSON object.", "")
	}
	if namespaces {
		if msg := aliasLegacyNamespace(fields); msg != "" {
			return watchInput{}, invalidToolInput(msg, fieldNamespace)
		}
	}

	input := watchInput{timeout: watchDefaultTimeoutSeconds * time.Second}
	readFields := make(map[string]json.RawMessage, len(fields))
	for field, value := range fields {
		switch field {
		case watchFieldSince:
			if string(value) == "null" {
				continue
			}
			if err := json.Unmarshal(value, &input.since); err != nil {
				return watchInput{}, invalidToolInput("Field since must be a string.", field)
			}
			input.since = strings.TrimSpace(input.since)
		case watchFieldWaitTimeoutSeconds:
			if string(value) == "null" {
				continue
			}
			var seconds int
			if err := json.Unmarshal(value, &seconds); err != nil {
				return watchInput{}, invalidToolInput("Field waitTimeoutSeconds must be an integer.", field)
			}
			if seconds < 1 || seconds > watchMaxTimeoutSeconds {
				return watchInput{}, invalidToolInput(fmt.Sprintf("Field waitTimeoutSeconds must be between 1 and %d.", watchMaxTimeoutSeconds), field)
			}
			input.timeout = time.Duration(seconds) * time.Second
		case readFieldTarget, readFieldName, readFieldDAGRunID, readFieldSubRunID, readFieldURI, fieldNamespace, fieldLibrary:
			readFields[field] = value
		default:
			return watchInput{}, &readToolError{
				Code:    readErrorInvalidToolInput,
				Message: "Unknown field " + field + ".",
				Field:   field,
			}
		}
	}

	rawRead, err := json.Marshal(readFields)
	if err != nil {
		return watchInput{}, invalidToolInput("Tool input must be a JSON object.", "")
	}
	read, readErr := parseReadToolInput(rawRead, namespaces)
	if readErr != nil {
		return watchInput{}, readErr
	}
	if readErr := checkWatchable(read, suppliesURI(readFields)); readErr != nil {
		return watchInput{}, readErr
	}
	input.read = read
	return input, nil
}

// suppliesURI reports whether fields address the read by a URI, which
// parses as dagu_read parses it: a null or blank uri addresses nothing.
func suppliesURI(fields map[string]json.RawMessage) bool {
	var uri string
	return json.Unmarshal(fields[readFieldURI], &uri) == nil && strings.TrimSpace(uri) != ""
}

// checkWatchable refuses a read that dagu_watch does not wait on. A field
// names the cause only when the call gave its fields rather than a URI.
func checkWatchable(read readInput, uriMode bool) *readToolError {
	field := func(name string) string {
		if uriMode {
			return ""
		}
		return name
	}
	switch read.Target {
	case readTargetRun:
		if read.DAGRunID == latestRunAlias {
			return &readToolError{
				Code:    readErrorInvalidToolInput,
				Message: "dagu_watch takes the run's own dagRunId, not latest: read the run with dagu_read to get it.",
				Field:   field(readFieldDAGRunID),
				URI:     read.URI,
			}
		}
	case readTargetDAG, readTargetDAGSpec:
	default:
		if uriMode {
			return &readToolError{
				Code:    readErrorUnsupportedResource,
				Message: "dagu_watch watches the URIs of runs, child runs, and DAG specs. Read other resources with dagu_read.",
				URI:     read.URI,
			}
		}
		return &readToolError{
			Code:    readErrorUnsupportedReadTarget,
			Message: "dagu_watch watches run, dag, and dag_spec. Read other targets with dagu_read.",
			Target:  read.Target,
			Field:   readFieldTarget,
		}
	}
	if read.Library {
		return &readToolError{
			Code:    readErrorInvalidToolInput,
			Message: "dagu_watch does not watch library DAGs or their runs. Read them with dagu_read.",
			Field:   field(fieldLibrary),
			URI:     read.URI,
		}
	}
	return nil
}

// watchRead reads input.read until its result differs from input.since or
// the call times out. Between reads it waits for the topic of the resource
// to refetch, so the result is read again only when it may have changed.
func (svc *Service) watchRead(ctx context.Context, input watchInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	deadline := time.Now().Add(input.timeout)

	// A caller without the result gets it without a watch, and a read
	// that fails opens none.
	started := time.Now()
	output, version, err := svc.versionedRead(ctx, input.read)
	if err != nil {
		return nil, nil, err
	}
	if version != input.since {
		return watchResult(input, output, version, true)
	}

	watch, err := svc.watchTopic(svc.apiIn(ctx), watchedTopic(input.read))
	if err != nil {
		return nil, nil, liveUpdatesError(input.read, err)
	}
	defer watch.Close()
	// The read after the watch opens waits for no refetch: a change made
	// between the first read and the opening of the watch wakes no watch.
	refetched := true
	for {
		next := started.Add(max(watchReadSpacing, watchReadSpacingFactor*time.Since(started)))
		ready, err := awaitRead(ctx, input.read, watch, next, deadline, refetched)
		if err != nil {
			return nil, nil, err
		}
		if !ready {
			return watchResult(input, output, version, false)
		}
		started = time.Now()
		output, version, err = svc.versionedRead(ctx, input.read)
		if err != nil {
			return nil, nil, err
		}
		if version != input.since {
			return watchResult(input, output, version, true)
		}
		if !started.Before(deadline) {
			// The read at the deadline was the last.
			return watchResult(input, output, version, false)
		}
		refetched = false
	}
}

// awaitRead waits until the next read of a watch may start: no earlier than
// next, and once the topic of watch, which follows the resource that read
// reads, has refetched unless refetched reports it has. At deadline it
// reports whether the topic has refetched, whatever next, so that a wait
// shorter than the spacing still reads a change. It returns an error when
// ctx or the topic ends.
func awaitRead(ctx context.Context, read readInput, watch *sse.TopicWatch, next, deadline time.Time, refetched bool) (bool, error) {
	spacing := time.NewTimer(time.Until(next))
	defer spacing.Stop()
	expiry := time.NewTimer(time.Until(deadline))
	defer expiry.Stop()
	for spaced := false; !refetched || !spaced; {
		select {
		case <-watch.Refetched():
			refetched = true
		case <-spacing.C:
			spaced = true
		case <-expiry.C:
			select {
			case <-watch.Refetched():
				refetched = true
			default:
			}
			return refetched, nil
		case <-watch.Done():
			return false, liveUpdatesError(read, watch.Err())
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return true, nil
}

// versionedRead reads input as dagu_read does, and returns the output with
// the version of its result. Equal results have equal versions.
func (svc *Service) versionedRead(ctx context.Context, input readInput) (map[string]any, string, error) {
	_, output, err := svc.readToolImpl(ctx, input)
	if err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(output["data"])
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return output, hex.EncodeToString(sum[:8]), nil
}

// watchedTopic returns the live-update topic that the Web UI subscribes to
// for the resource that input reads.
func watchedTopic(input readInput) string {
	switch input.Target {
	case readTargetRun:
		if input.SubRunID != "" {
			return string(sse.TopicTypeSubDAGRun) + ":" + input.Name + "/" + input.DAGRunID + "/" + input.SubRunID
		}
		return string(sse.TopicTypeDAGRun) + ":" + input.Name + "/" + input.DAGRunID
	default:
		return string(sse.TopicTypeDAG) + ":" + input.Name
	}
}

// watchResult returns the result of a watch whose last read gave output.
// An unchanged result leaves out the data, which the caller holds already.
func watchResult(input watchInput, output map[string]any, version string, changed bool) (*mcpsdk.CallToolResult, map[string]any, error) {
	output["version"] = version
	output["changed"] = changed
	var message string
	switch {
	case !changed:
		delete(output, "data")
		message = fmt.Sprintf("Dagu watch completed: no change within %d seconds. Call dagu_watch again with the same since to keep waiting.", int(input.timeout/time.Second))
	case input.since == "":
		message = "Dagu watch completed with the current result. Pass its version as since to wait for a change."
	default:
		message = "Dagu watch completed: the result changed. Pass its version as since to wait for the next change."
	}
	return resultWithLinks(message, readResourceLinks(input.read.URI)...), output, nil
}

// liveUpdatesError is the error of a watch whose topic could not be opened
// or ended before the call.
func liveUpdatesError(input readInput, err error) *readToolError {
	return &readToolError{
		Code:    readErrorResourceUnavailable,
		Message: "Waiting for a change is unavailable: " + err.Error(),
		Target:  input.Target,
		URI:     resourceURIForReadError(input),
	}
}
