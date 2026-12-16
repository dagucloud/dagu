// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// Spec 094, "Allowed requests". The gateway refuses each request that is not in
// the list of the protocol.

const (
	// maxQueryBytes is the longest query of a request.
	maxQueryBytes = 2048
	// maxModelIDChars is the longest {id} of a path.
	maxModelIDChars = 200
)

// Route names, as the audit line writes them.
const (
	routeMessages        = "messages"
	routeCountTokens     = "count_tokens"
	routeChatCompletions = "chat_completions"
	routeResponses       = "responses"
	routeModels          = "models"
	// The operations of the Gemini API.
	routeGenerateContent       = "generate_content"
	routeStreamGenerateContent = "stream_generate_content"
)

// answerRoutes are the routes that ask the model for an answer, so that a
// request of one can be a model turn of an agent.
var answerRoutes = []string{
	routeMessages, routeChatCompletions, routeResponses, routeGenerateContent, routeStreamGenerateContent,
}

// allowedRoute is an allowed request.
type allowedRoute struct {
	// Name is the name of the route, for the audit line.
	Name string
	// Path is the path of the request, after the check.
	Path string
	// Query is the query after the check, with the allowed keys only.
	Query string
	// Model is the model that the path names, or "" for a path that names
	// none.
	Model string
}

type routeRule struct {
	method string
	name   string
	// queryKeys are the keys that the query can hold.
	queryKeys []string
}

// routeTable is the list of one protocol: its exact paths; the path of its
// models list, under which the path of one model, models/{id}, takes the
// rule of the list; and the operations whose path names their model,
// modelPath/{model}:<operation>, keyed by operation.
type routeTable struct {
	rules     map[string]routeRule
	models    string
	modelPath string
	modelOps  map[string]routeRule
}

// protocolRoutes are the allowed requests of each protocol that the gateway
// serves. The path is the path of the operation in Spec 093, "Terms", which
// the gateway appends to the protocol's base URL.
var protocolRoutes = map[connection.Protocol]routeTable{
	connection.ProtocolAnthropicMessages: {models: "/v1/models", rules: map[string]routeRule{
		"/v1/messages":              {http.MethodPost, routeMessages, []string{"beta"}},
		"/v1/messages/count_tokens": {http.MethodPost, routeCountTokens, []string{"beta"}},
		"/v1/models":                {http.MethodGet, routeModels, []string{"limit", "after_id", "before_id"}},
	}},
	connection.ProtocolOpenAIChat: {models: "/models", rules: map[string]routeRule{
		"/chat/completions": {http.MethodPost, routeChatCompletions, nil},
		"/models":           {http.MethodGet, routeModels, nil},
	}},
	connection.ProtocolOpenAIResponses: {models: "/models", rules: map[string]routeRule{
		"/responses": {http.MethodPost, routeResponses, nil},
		"/models":    {http.MethodGet, routeModels, nil},
	}},
	connection.ProtocolGeminiGenerateContent: {modelPath: "/v1beta/models", modelOps: map[string]routeRule{
		"generateContent":       {http.MethodPost, routeGenerateContent, nil},
		"streamGenerateContent": {http.MethodPost, routeStreamGenerateContent, []string{"alt"}},
		"countTokens":           {http.MethodPost, routeCountTokens, nil},
	}},
}

// allow checks a request of a client against the list of the protocol. It
// returns the route, or a failure with the reason path_not_allowed (the path or
// the query is not in the list) or method_not_allowed (the method is not in the
// list of the path). A protocol that the gateway does not serve yet gives
// protocol_mismatch.
func allow(protocol connection.Protocol, method, path, rawQuery string) (allowedRoute, *Failure) {
	table, ok := protocolRoutes[protocol]
	if !ok {
		return allowedRoute{}, Fail(ReasonProtocolMismatch, "the gateway serves no operation of %s yet", protocol)
	}
	rule, ok := table.rules[path]
	model := ""
	switch {
	case ok:
	case table.models != "" && strings.HasPrefix(path, table.models+"/"):
		model = strings.TrimPrefix(path, table.models+"/")
		if !validModelID(model) {
			return allowedRoute{}, Fail(ReasonPathNotAllowed, "the path of the model is not valid")
		}
		rule, ok = table.rules[table.models], true
	case table.modelPath != "" && strings.HasPrefix(path, table.modelPath+"/"):
		var operation string
		model, operation, _ = strings.Cut(strings.TrimPrefix(path, table.modelPath+"/"), ":")
		// The model is one segment of the path.
		if rule, ok = table.modelOps[operation]; ok && (!validModelID(model) || strings.Contains(model, "/")) {
			return allowedRoute{}, Fail(ReasonPathNotAllowed, "the path of the model is not valid")
		}
	}
	if !ok {
		return allowedRoute{}, Fail(ReasonPathNotAllowed, "%s %s is not an operation of %s", method, path, protocol)
	}
	if method != rule.method {
		return allowedRoute{}, Fail(ReasonMethodNotAllowed, "the method %s is not allowed for %s", method, path)
	}
	query, failure := checkQuery(rawQuery, rule.queryKeys)
	if failure != nil {
		return allowedRoute{}, failure
	}
	return allowedRoute{Name: rule.name, Path: path, Query: query, Model: model}, nil
}

// asksForAnswer reports whether method and path name an allowed operation
// of protocol that asks the model for an answer. The query does not change
// the operation.
func asksForAnswer(protocol connection.Protocol, method, path string) bool {
	route, failure := allow(protocol, method, path, "")
	return failure == nil && slices.Contains(answerRoutes, route.Name)
}

// validModelID checks the {id} of the path of a model: at most 200 characters
// from A-Za-z0-9._:/- and no "..".
func validModelID(id string) bool {
	if id == "" || len(id) > maxModelIDChars || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == ':', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// checkQuery returns the query when each key is in the list, and the query has at
// most 2048 bytes. The result is the encoded form of the values that the client
// sent.
func checkQuery(raw string, allowed []string) (string, *Failure) {
	if raw == "" {
		return "", nil
	}
	if len(raw) > maxQueryBytes {
		return "", Fail(ReasonPathNotAllowed, "the query has more than %d bytes", maxQueryBytes)
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return "", Fail(ReasonPathNotAllowed, "the query is not valid")
	}
	for key := range values {
		if !slices.Contains(allowed, key) {
			return "", Fail(ReasonPathNotAllowed, "the query key %q is not allowed", key)
		}
	}
	return values.Encode(), nil
}

// upstreamPath returns the path of the call to the provider: the path of the
// request appended to basePath, the path of the base URL.
func upstreamPath(basePath, requestPath string) string {
	return strings.TrimSuffix(basePath, "/") + requestPath
}

// allowedRequestHeaders are the request headers that the gateway sends to the
// provider. The names are in canonical form.
var allowedRequestHeaders = []string{
	"Content-Type", "Accept", "User-Agent", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta",
}

// filterRequestHeaders returns the headers of the allowed list. A request with
// a content-encoding field, even an empty one, gives a failure. It returns the
// size of the kept headers, names and values, for the limit.
func filterRequestHeaders(in http.Header) (http.Header, int, *Failure) {
	if len(in.Values("Content-Encoding")) > 0 {
		return nil, 0, Fail(ReasonRequestNotAllowed, "a request with content-encoding is not allowed")
	}
	out := http.Header{}
	size := 0
	for _, name := range allowedRequestHeaders {
		for _, value := range in.Values(name) {
			out.Add(name, value)
			size += len(name) + len(value)
		}
	}
	return out, size, nil
}

// hopByHop are the response headers that belong to one connection.
var hopByHop = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade", "Set-Cookie",
}

// filterResponseHeaders returns the response headers that reach the client: all
// but the hop-by-hop headers, the headers that connection names, set-cookie and
// the headers that start with proxy-.
func filterResponseHeaders(in http.Header) http.Header {
	named := map[string]bool{}
	for _, value := range in.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			named[http.CanonicalHeaderKey(strings.TrimSpace(token))] = true
		}
	}
	out := http.Header{}
	for name, values := range in {
		canonical := http.CanonicalHeaderKey(name)
		if slices.Contains(hopByHop, canonical) || named[canonical] || strings.HasPrefix(canonical, "Proxy-") {
			continue
		}
		out[canonical] = slices.Clone(values)
	}
	return out
}
