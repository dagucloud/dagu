// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package aigateway is the model gateway of Spec 094. It has the rules of the
// gateway: the allowed requests, the failure reasons and the limits, and the
// code that calls the provider, which a local run runs in its own process.
//
// No type of this package holds a key in a form that a log or an error can
// show. The key exists in memory only while a request goes to the provider.
package aigateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// Reason is a name of the table of failure reasons of Spec 094, "Failure
// Reasons".
type Reason string

// The reasons of a refusal or a failure of the gateway.
const (
	ReasonRelayUnauthorized     Reason = "relay_unauthorized"
	ReasonHostNotAllowed        Reason = "host_not_allowed"
	ReasonRequestNotAllowed     Reason = "request_not_allowed"
	ReasonPathNotAllowed        Reason = "path_not_allowed"
	ReasonMethodNotAllowed      Reason = "method_not_allowed"
	ReasonConnectionForbidden   Reason = "connection_forbidden"
	ReasonConnectionUnknown     Reason = "connection_unknown"
	ReasonProtocolMismatch      Reason = "protocol_mismatch"
	ReasonKeyMissing            Reason = "key_missing"
	ReasonReconnectRequired     Reason = "reconnect_required"
	ReasonModelNotAllowed       Reason = "model_not_allowed"
	ReasonRequestTooLarge       Reason = "request_too_large"
	ReasonResponseTooLarge      Reason = "response_too_large"
	ReasonTooManyStreams        Reason = "too_many_streams"
	ReasonConnectionUnavailable Reason = "connection_unavailable"
	ReasonRelayUnavailable      Reason = "relay_unavailable"
	ReasonUpstreamError         Reason = "upstream_error"
	ReasonUpstreamTimeout       Reason = "upstream_timeout"
	// ReasonTurnLimit refuses a model turn of an attempt that has taken
	// its limit of model turns, max_tool_iterations of Spec 091.
	ReasonTurnLimit Reason = "max_tool_iterations"
	// ReasonCanceled is not a failure reason. It marks a request that the
	// client or the end of the attempt ended.
	ReasonCanceled Reason = "canceled"
)

// The reasons that an answer of the provider gives the attempt that sent the
// request. The answer passes with its own status.
const (
	ReasonKeyRejected  Reason = "key_rejected"
	ReasonModelUnknown Reason = "model_unknown"
	ReasonRateLimited  Reason = "rate_limited"
	// ReasonProviderError is the reason of any other answer with a status of
	// 400 or more.
	ReasonProviderError Reason = "provider_error"
)

// Kind is the kind of an attempt that fails with a reason (Spec 091).
type Kind string

// The kinds of Spec 094, "Failure Reasons".
const (
	KindError        Kind = "error"
	KindAuthRequired Kind = "auth_required"
	KindRateLimited  Kind = "rate_limited"
)

// statusOf is the HTTP status of each refusal, as in Spec 094.
var statusOf = map[Reason]int{
	ReasonRelayUnauthorized:     http.StatusUnauthorized,
	ReasonHostNotAllowed:        http.StatusForbidden,
	ReasonRequestNotAllowed:     http.StatusBadRequest,
	ReasonPathNotAllowed:        http.StatusNotFound,
	ReasonMethodNotAllowed:      http.StatusMethodNotAllowed,
	ReasonConnectionForbidden:   http.StatusForbidden,
	ReasonConnectionUnknown:     http.StatusNotFound,
	ReasonProtocolMismatch:      http.StatusBadRequest,
	ReasonKeyMissing:            http.StatusServiceUnavailable,
	ReasonReconnectRequired:     http.StatusUnauthorized,
	ReasonModelNotAllowed:       http.StatusBadRequest,
	ReasonRequestTooLarge:       http.StatusRequestEntityTooLarge,
	ReasonResponseTooLarge:      http.StatusBadGateway,
	ReasonTooManyStreams:        http.StatusServiceUnavailable,
	ReasonConnectionUnavailable: http.StatusServiceUnavailable,
	ReasonRelayUnavailable:      http.StatusServiceUnavailable,
	ReasonUpstreamError:         http.StatusBadGateway,
	ReasonUpstreamTimeout:       http.StatusGatewayTimeout,
	ReasonTurnLimit:             http.StatusBadRequest,
	// 499 is the status that proxies use for a client that went away.
	ReasonCanceled: 499,
}

// kindOf holds the reasons whose kind is not error.
var kindOf = map[Reason]Kind{
	ReasonReconnectRequired: KindAuthRequired,
	ReasonKeyRejected:       KindAuthRequired,
	ReasonRateLimited:       KindRateLimited,
}

// retryable holds the reasons of a refusal that a later request can pass,
// which a refusal tells the client with no x-should-retry: false.
var retryable = map[Reason]bool{
	ReasonTooManyStreams:        true,
	ReasonRelayUnavailable:      true,
	ReasonConnectionUnavailable: true,
	ReasonUpstreamError:         true,
	ReasonUpstreamTimeout:       true,
}

// isRetryable reports whether err is a refusal that a later request can
// pass.
func isRetryable(err error) bool {
	failure, ok := errors.AsType[*Failure](err)
	return ok && retryable[failure.Reason]
}

// Status returns the HTTP status that the client gets for the reason. An unknown
// reason gives 502.
func (r Reason) Status() int {
	if status, ok := statusOf[r]; ok {
		return status
	}
	return http.StatusBadGateway
}

// Kind returns the kind of an attempt that fails with the reason.
func (r Reason) Kind() Kind {
	if kind, ok := kindOf[r]; ok {
		return kind
	}
	return KindError
}

// Failure is a refusal or a failure of the gateway. It has a reason, and a
// message that never holds a key or a header value.
type Failure struct {
	Reason  Reason
	Message string
}

// Fail returns a Failure with the formatted message.
func Fail(reason Reason, format string, args ...any) *Failure {
	return &Failure{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

func (f *Failure) Error() string {
	if f.Message == "" {
		return string(f.Reason)
	}
	return string(f.Reason) + ": " + f.Message
}

// Is matches a failure with the same reason.
func (f *Failure) Is(target error) bool {
	other, ok := target.(*Failure)
	return ok && other.Reason == f.Reason
}

// failureOf returns the failure that err holds. An error of the key source
// becomes the reason of its cause, and any other error connection_unavailable.
func failureOf(err error) *Failure {
	if err == nil {
		return nil
	}
	if failure, ok := errors.AsType[*Failure](err); ok {
		return failure
	}
	switch {
	case errors.Is(err, broker.ErrReconnectRequired):
		return &Failure{Reason: ReasonReconnectRequired, Message: err.Error()}
	case errors.Is(err, broker.ErrKeyMissing):
		return &Failure{Reason: ReasonKeyMissing, Message: err.Error()}
	case errors.Is(err, connection.ErrNotFound), errors.Is(err, connection.ErrNotModelConnection):
		return &Failure{Reason: ReasonConnectionUnknown, Message: err.Error()}
	}
	return &Failure{Reason: ReasonConnectionUnavailable, Message: err.Error()}
}

// refusal returns the answer that a client of the protocol gets for a
// refusal: its status, its headers, and a body in the error format of the
// protocol's API, whose message holds the reason.
func refusal(protocol connection.Protocol, f *Failure) (int, http.Header, []byte) {
	contentType, body := errorBody(protocol, f)
	status := f.Reason.Status()
	header := http.Header{
		"Content-Type":  {contentType},
		"Cache-Control": {"no-store"},
	}
	if status >= http.StatusBadRequest && !retryable[f.Reason] {
		header.Set("X-Should-Retry", "false")
	}
	if status == http.StatusUnauthorized {
		header.Set("Www-Authenticate", `Bearer realm="dagu"`)
	}
	return status, header, body
}

// errorBody returns the content type and the body that a client of the protocol
// gets for a failure, in the error format of its API. The message holds the name
// of the reason.
func errorBody(protocol connection.Protocol, f *Failure) (string, []byte) {
	message := f.Error()
	var body any
	switch protocol {
	case connection.ProtocolOpenAIChat, connection.ProtocolOpenAIResponses:
		body = map[string]any{"error": map[string]any{
			"message": message, "type": "dagu_relay_error", "code": string(f.Reason),
		}}
	case connection.ProtocolAnthropicMessages:
		body = map[string]any{"type": "error", "error": map[string]any{
			"type": "dagu_relay_error", "message": message,
		}}
	case connection.ProtocolGeminiGenerateContent:
		status := f.Reason.Status()
		body = map[string]any{"error": map[string]any{
			"code": status, "message": message, "status": googleCode(status),
		}}
	default:
		body = map[string]any{"type": "error", "error": map[string]any{
			"type": "dagu_relay_error", "message": message,
		}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		data = []byte(`{"error":"` + string(f.Reason) + `"}`)
	}
	return "application/json", data
}
