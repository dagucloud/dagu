// Copyright (C) 2026 Yota Hamada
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
	// MaxQueryBytes is the longest query of a request.
	MaxQueryBytes = 2048
	// maxModelIDChars is the longest {id} of a path.
	maxModelIDChars = 200
)

// Route names, as the audit line writes them.
const (
	RouteMessages        = "messages"
	RouteCountTokens     = "count_tokens"
	RouteChatCompletions = "chat_completions"
	RouteResponses       = "responses"
	RouteModels          = "models"
)

// Route is an allowed request.
type Route struct {
	// Name is the name of the route, for the audit line.
	Name string
	// Path is the path of the request, after the check.
	Path string
	// Query is the query after the check, with the allowed keys only.
	Query string
}

type routeRule struct {
	method string
	name   string
	// queryKeys are the keys that the query can hold.
	queryKeys []string
}

// anthropicRoutes and openaiRoutes list the exact paths. The path of a model
// has its own check.
var (
	anthropicRoutes = map[string]routeRule{
		"/v1/messages":              {http.MethodPost, RouteMessages, []string{"beta"}},
		"/v1/messages/count_tokens": {http.MethodPost, RouteCountTokens, []string{"beta"}},
		"/v1/models":                {http.MethodGet, RouteModels, []string{"limit", "after_id", "before_id"}},
	}
	openaiRoutes = map[string]routeRule{
		"/v1/chat/completions": {http.MethodPost, RouteChatCompletions, nil},
		"/v1/responses":        {http.MethodPost, RouteResponses, nil},
		"/v1/models":           {http.MethodGet, RouteModels, nil},
	}
)

// modelsPrefix starts the path of one model.
const modelsPrefix = "/v1/models/"

// Allow checks a request of a client against the list of the protocol. It
// returns the route, or a failure with the reason path_not_allowed (the path or
// the query is not in the list) or method_not_allowed (the method is not in the
// list of the path).
func Allow(protocol connection.Protocol, method, path, rawQuery string) (Route, *Failure) {
	routes := anthropicRoutes
	if protocol != connection.ProtocolAnthropicMessages {
		routes = openaiRoutes
	}
	rule, ok := routes[path]
	if !ok && strings.HasPrefix(path, modelsPrefix) {
		if !validModelID(strings.TrimPrefix(path, modelsPrefix)) {
			return Route{}, Fail(ReasonPathNotAllowed, "the path of the model is not valid")
		}
		rule, ok = routes["/v1/models"], true
	}
	if !ok {
		return Route{}, Fail(ReasonPathNotAllowed, "the path is not in the list of the protocol %s", protocol)
	}
	if method != rule.method {
		return Route{}, Fail(ReasonMethodNotAllowed, "the method %s is not allowed for this path", method)
	}
	query, failure := checkQuery(rawQuery, rule.queryKeys)
	if failure != nil {
		return Route{}, failure
	}
	return Route{Name: rule.name, Path: path, Query: query}, nil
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
	if len(raw) > MaxQueryBytes {
		return "", Fail(ReasonPathNotAllowed, "the query has more than %d bytes", MaxQueryBytes)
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

// UpstreamPath returns the path of the call to the provider. For the protocol
// anthropic, the path of the request goes to the base URL as it is. For the
// openai protocols, the first segment /v1 is removed. basePath is the path of
// the base URL.
func UpstreamPath(protocol connection.Protocol, basePath, requestPath string) string {
	rest := requestPath
	if protocol != connection.ProtocolAnthropicMessages {
		rest = strings.TrimPrefix(requestPath, "/v1")
	}
	return strings.TrimSuffix(basePath, "/") + rest
}

// allowedRequestHeaders are the request headers that the gateway sends to the
// provider. The names are in canonical form.
var allowedRequestHeaders = []string{
	"Content-Type", "Accept", "User-Agent", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta",
}

// FilterRequestHeaders returns the headers of the allowed list. A request with
// content-encoding gives a failure. It returns the size of the kept headers,
// names and values, for the limit.
func FilterRequestHeaders(in http.Header) (http.Header, int, *Failure) {
	if in.Get("Content-Encoding") != "" {
		return nil, 0, Fail(ReasonPathNotAllowed, "a request with content-encoding is not allowed")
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

// FilterResponseHeaders returns the response headers that reach the client: all
// but the hop-by-hop headers, the headers that connection names, set-cookie and
// the headers that start with proxy-.
func FilterResponseHeaders(in http.Header) http.Header {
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
