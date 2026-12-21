// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// The top-level keys of a request body that select a model.
const (
	keyModel     = "model"
	keyModels    = "models"
	keyFallbacks = "fallbacks"
)

// keyBackground is the top-level key of a Responses body that asks for a
// response that runs on after its stream ends.
const keyBackground = "background"

// modelKeys are the keys that the allowed_models rule reads.
var modelKeys = []string{keyModel, keyModels, keyFallbacks}

// checkModels applies the allowed_models rule of Spec 094, "Allowed
// Requests", to a POST of route: with a non-empty list, the body is a JSON
// object with no models or fallbacks key, and the model that the path
// names, or else the body's top-level model string, is in the list. A body
// beside a path that names the model has no model key either. A body that
// can select a model the rule cannot read, by a repeated key or a key that
// differs from one it reads only in letter case, is refused too.
func checkModels(conn string, allowed []string, route allowedRoute, body []byte) *Failure {
	if len(allowed) == 0 {
		return nil
	}
	fields, err := topLevelFields(body, modelKeys)
	if err != nil {
		return Fail(ReasonModelNotAllowed, "connection %q has allowed_models, and %s", conn, err)
	}
	selectors := []string{keyModels, keyFallbacks}
	if route.Model != "" {
		selectors = modelKeys
	}
	for _, key := range selectors {
		if _, ok := fields[key]; ok {
			return Fail(ReasonModelNotAllowed, "connection %q has allowed_models, and the body has %q, which can select another model", conn, key)
		}
	}
	model := route.Model
	if model == "" {
		if raw, ok := fields[keyModel]; !ok || json.Unmarshal(raw, &model) != nil {
			return Fail(ReasonModelNotAllowed, "connection %q has allowed_models, and the body has no model string", conn)
		}
	}
	if !slices.Contains(allowed, model) {
		return Fail(ReasonModelNotAllowed, "model %q is not in allowed_models of connection %q", model, conn)
	}
	return nil
}

// checkBackground applies the background rule of Spec 094, "Allowed
// Requests", to a POST /responses body: a top-level background other than
// false or null gets request_not_allowed, since the provider would keep
// running and billing the response after its stream ends. A body that the
// rule cannot read is refused too.
func checkBackground(body []byte) *Failure {
	fields, err := topLevelFields(body, []string{keyBackground})
	if err != nil {
		return Fail(ReasonRequestNotAllowed, "%s", err)
	}
	// A pointer tells null, which leaves it nil, from false. A value that is
	// not a boolean fails to decode, and a provider may read it as true.
	var background *bool
	if raw, ok := fields[keyBackground]; ok && (json.Unmarshal(raw, &background) != nil || (background != nil && *background)) {
		return Fail(ReasonRequestNotAllowed, "a background response runs on after its stream ends, which the gateway does not allow")
	}
	return nil
}

// topLevelFields returns the top-level fields of body, a JSON object. It fails
// for a body that is not one object, that repeats a key, or that has a key
// equal to one of read only when letter case is ignored. The error never
// holds a key of the body, which the client chose in any size and text.
func topLevelFields(body []byte, read []string) (map[string]json.RawMessage, error) {
	errNotObject := errors.New("the body is not a JSON object")
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errNotObject
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, errNotObject
		}
		key, _ := tok.(string)
		if _, ok := fields[key]; ok {
			return nil, errors.New("the body repeats a top-level key")
		}
		for _, name := range read {
			if key != name && strings.EqualFold(key, name) {
				return nil, fmt.Errorf("the body has a key that differs from %q only in letter case", name)
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, errNotObject
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, errNotObject
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errNotObject
	}
	return fields, nil
}

// namesModel reports whether a request names a model: in its path, or with
// a top-level model string of its body.
func namesModel(route allowedRoute, body []byte) bool {
	if route.Model != "" {
		return true
	}
	var probe struct {
		Model *string `json:"model"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Model != nil && *probe.Model != ""
}
