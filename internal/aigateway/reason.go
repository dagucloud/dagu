// Copyright (C) 2026 Yota Hamada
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

// The reasons of the gateway.
const (
	ReasonPathNotAllowed        Reason = "path_not_allowed"
	ReasonMethodNotAllowed      Reason = "method_not_allowed"
	ReasonConnectionUnknown     Reason = "connection_unknown"
	ReasonProtocolMismatch      Reason = "protocol_mismatch"
	ReasonKeyMissing            Reason = "key_missing"
	ReasonReconnectRequired     Reason = "reconnect_required"
	ReasonRequestTooLarge       Reason = "request_too_large"
	ReasonResponseTooLarge      Reason = "response_too_large"
	ReasonTooManyStreams        Reason = "too_many_streams"
	ReasonConnectionUnavailable Reason = "connection_unavailable"
	ReasonRelayUnavailable      Reason = "relay_unavailable"
	ReasonUpstreamError         Reason = "upstream_error"
	ReasonUpstreamTimeout       Reason = "upstream_timeout"
	ReasonModelUnknown          Reason = "model_unknown"
	// ReasonCanceled is not a failure reason. It marks a request that the
	// client or the end of the attempt ended.
	ReasonCanceled Reason = "canceled"
)

// statusOf is the HTTP status of each reason, as in Spec 094.
var statusOf = map[Reason]int{
	ReasonPathNotAllowed:        http.StatusNotFound,
	ReasonMethodNotAllowed:      http.StatusMethodNotAllowed,
	ReasonConnectionUnknown:     http.StatusNotFound,
	ReasonProtocolMismatch:      http.StatusBadRequest,
	ReasonKeyMissing:            http.StatusServiceUnavailable,
	ReasonReconnectRequired:     http.StatusUnauthorized,
	ReasonModelUnknown:          http.StatusNotFound,
	ReasonRequestTooLarge:       http.StatusRequestEntityTooLarge,
	ReasonResponseTooLarge:      http.StatusBadGateway,
	ReasonTooManyStreams:        http.StatusServiceUnavailable,
	ReasonConnectionUnavailable: http.StatusServiceUnavailable,
	ReasonRelayUnavailable:      http.StatusServiceUnavailable,
	ReasonUpstreamError:         http.StatusBadGateway,
	ReasonUpstreamTimeout:       http.StatusGatewayTimeout,
	// 499 is the status that proxies use for a client that went away.
	ReasonCanceled: 499,
}

// Status returns the HTTP status that the client gets for the reason. An unknown
// reason gives 502.
func (r Reason) Status() int {
	if status, ok := statusOf[r]; ok {
		return status
	}
	return http.StatusBadGateway
}

// Retryable reports whether a later request can get another answer for the reason.
// A refusal that does not depend on time is not retryable: the gateway tells the
// client so with the header x-should-retry.
func (r Reason) Retryable() bool {
	switch r { //nolint:exhaustive // each other reason does not change with time
	case ReasonTooManyStreams, ReasonRelayUnavailable, ReasonConnectionUnavailable,
		ReasonUpstreamError, ReasonUpstreamTimeout:
		return true
	}
	return false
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

// FailureOf returns the failure that err holds. An error of the key source
// becomes the reason of its cause, and any other error connection_unavailable.
func FailureOf(err error) *Failure {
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

// ErrorBody returns the content type and the body that a client of the protocol
// gets for a failure, in the error format of its API. The message holds the name
// of the reason.
func ErrorBody(protocol connection.Protocol, f *Failure) (string, []byte) {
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
