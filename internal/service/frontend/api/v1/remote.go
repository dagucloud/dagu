// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/remotenode"
)

const (
	remoteProxyTimeout = 30 * time.Second
	// remoteNamespaceDeleteTimeout outlasts a namespace delete's wait for every
	// process to release the namespace, and the removal after it.
	remoteNamespaceDeleteTimeout = time.Minute
)

// withRemoteNode is a middleware that checks if the request has a "remoteNode" query parameter.
// If it does, it proxies the request to the specified remote node. filter, when
// set, rewrites the body of each successful response other than a download;
// an *Error that it returns is the answer, and any other error answers 502
// without the body.
func withRemoteNode(resolver *remotenode.Resolver, apiBasePath string, filter func(*http.Request, []byte) ([]byte, error)) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			remoteNodeName := r.URL.Query().Get("remoteNode")
			if remoteNodeName == "" || remoteNodeName == "local" {
				next.ServeHTTP(w, r)
				return
			}
			// Local permission checks match the path as written, and the proxy
			// forwards it in clean form, so a path like /api/v1//license/... would
			// reach the remote node without them.
			if !isCleanPath(r.URL.Path) {
				WriteErrorResponse(w, &Error{
					HTTPStatus: http.StatusBadRequest,
					Code:       api.ErrorCodeBadRequest,
					Message:    "invalid request path",
				})
				return
			}

			if resolver == nil {
				WriteErrorResponse(w, &Error{
					HTTPStatus: http.StatusServiceUnavailable,
					Code:       api.ErrorCodeInternalError,
					Message:    "remote node resolution is not available",
				})
				return
			}

			node, err := resolver.GetByName(r.Context(), remoteNodeName)
			if err != nil {
				if errors.Is(err, remotenode.ErrRemoteNodeNotFound) {
					WriteErrorResponse(w, &Error{
						HTTPStatus: http.StatusBadRequest,
						Code:       api.ErrorCodeBadRequest,
						Message:    fmt.Sprintf("remote node %s not found", remoteNodeName),
					})
				} else {
					WriteErrorResponse(w, &Error{
						HTTPStatus: http.StatusInternalServerError,
						Code:       api.ErrorCodeInternalError,
						Message:    fmt.Sprintf("failed to resolve remote node %s", remoteNodeName),
					})
				}
				return
			}
			// If the parameter is present, we need to handle the request differently
			// Call the handleRemoteNodeProxy function to proxy the request
			remoteNodeHandler := &remoteNodeProxy{
				remoteNode:     node,
				apiBasePath:    apiBasePath,
				logIdleTimeout: remoteProxyTimeout,
			}
			if isDownload(r, apiBasePath) {
				// The remote node may stream a download before it has read the
				// request body. Without full duplex, writing the response would
				// consume the rest of the body that the proxy is still forwarding.
				if err := http.NewResponseController(w).EnableFullDuplex(); err != nil && !errors.Is(err, http.ErrNotSupported) {
					logger.Error(r.Context(), "Failed to stream a download request body", tag.Error(err))
				}
			}
			resp, err := remoteNodeHandler.proxy(r)
			if err != nil {
				// If there was an error, write the error response
				WriteErrorResponse(w, err)
				return
			}

			defer func() {
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
			}()

			if isDownload(r, apiBasePath) && resp.StatusCode == http.StatusOK {
				if contentType := resp.Header.Get("Content-Type"); contentType != "" {
					w.Header().Set("Content-Type", contentType)
				}
				if disposition := resp.Header.Get("Content-Disposition"); disposition != "" {
					w.Header().Set("Content-Disposition", disposition)
				}
				if cacheControl := resp.Header.Get("Cache-Control"); cacheControl != "" {
					w.Header().Set("Cache-Control", cacheControl)
				}
				if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
					w.Header().Set("Content-Encoding", encoding)
					w.Header().Add("Vary", "Accept-Encoding")
				}
				w.WriteHeader(resp.StatusCode)
				if _, err := io.Copy(flushWriter{w}, resp.Body); err != nil {
					logger.Error(r.Context(), "Failed to proxy a download", tag.Error(err))
					panic(http.ErrAbortHandler)
				}
				return
			}

			reader, closeReader, err := remoteNodeResponseReader(resp)
			if err != nil {
				WriteErrorResponse(w, &Error{
					Code:       api.ErrorCodeBadGateway,
					HTTPStatus: http.StatusBadGateway,
					Message:    fmt.Sprintf("failed to create gzip reader: %s", err.Error()),
				})
				return
			}
			defer closeReader()

			respData, err := io.ReadAll(reader)
			if err != nil {
				WriteErrorResponse(w, &Error{
					Code:       api.ErrorCodeBadGateway,
					HTTPStatus: http.StatusBadGateway,
					Message:    fmt.Sprintf("failed to read response body: %s", err.Error()),
				})
				return
			}

			logger.Info(r.Context(), "Received response from remote node",
				slog.Int("status-code", resp.StatusCode),
				slog.Int64("content-length", resp.ContentLength),
				slog.String("content-type", resp.Header.Get("Content-Type")),
				slog.Int("data-length", len(respData)))

			// Preserve structured errors returned by the remote API.
			if resp.StatusCode < 200 || resp.StatusCode > 299 {
				var remoteErr api.Error
				if len(respData) == 0 || json.Unmarshal(respData, &remoteErr) != nil || remoteErr.Code == "" {
					WriteErrorResponse(w, &Error{
						Code:       api.ErrorCodeBadGateway,
						HTTPStatus: resp.StatusCode,
						Message:    fmt.Sprintf("remote node responded with status %d", resp.StatusCode),
					})
					return
				}
			}
			if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
				respData, err = currentGrants(r, respData)
				if err == nil && filter != nil {
					respData, err = filter(r, respData)
				}
				if apiErr, ok := errors.AsType[*Error](err); ok {
					WriteErrorResponse(w, apiErr)
					return
				}
				if err != nil {
					logger.Warn(r.Context(), "Failed to filter a remote node response", tag.Error(err))
					WriteErrorResponse(w, &Error{
						Code:       api.ErrorCodeBadGateway,
						HTTPStatus: http.StatusBadGateway,
						Message:    "failed to process remote node response",
					})
					return
				}
			}

			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
				// A file download names its version and file name in headers.
				for _, key := range []string{"ETag", "Content-Disposition"} {
					if value := resp.Header.Get(key); value != "" {
						w.Header().Set(key, value)
					}
				}
			}
			w.WriteHeader(resp.StatusCode)
			if _, err = w.Write(respData); err != nil {
				logger.Error(r.Context(), "Failed to write response", tag.Error(err))
			}
		}

		return http.HandlerFunc(fn)
	}
}

// redactRemoteResponse applies the caller's read policy to the remote responses
// that carry the values of a DAG or the text of a sync item. The remote node
// answers as its stored credential, which may read what the caller may not. A
// validation response carries values too and needs no policy, since validation
// is forwarded only for a caller who may read them.
func (a *API) redactRemoteResponse(r *http.Request, body []byte) ([]byte, error) {
	switch operation, _ := r.Context().Value(remoteNodeOperationKey{}).(string); operation {
	case "GetDAGDetails", "GetDAGSpec", "GetDAGRunSpec":
		return a.RedactRemoteDAGEnv(r.Context(), body)
	case "GetSyncItemDiff":
		return body, a.requireRemoteSyncItemText(r.Context(), body)
	}
	return body, nil
}

// requireRemoteSyncItemText is requireSyncItemText for the sync item diff that
// a remote node answered. A diff does not say that the item was never synced,
// so each status that such an item can have counts as one.
func (a *API) requireRemoteSyncItemText(ctx context.Context, body []byte) error {
	var diff api.SyncItemDiffResponse
	if err := json.Unmarshal(body, &diff); err != nil {
		return err
	}
	neverSynced := diff.Status == api.SyncStatusUntracked || diff.Status == api.SyncStatusConflict
	return a.requireSyncItemText(ctx, gitsync.SyncItemKind(valueOf(diff.Kind)), neverSynced)
}

// RedactRemoteDAGEnv masks the env values of a remote node's DAG response, in
// its dag and in the dag of each of its localDags, and drops the const values
// of its referenceScope, unless the caller of ctx may read them. It keeps the
// fields it does not know, which a newer remote node may add.
func (a *API) RedactRemoteDAGEnv(ctx context.Context, body []byte) ([]byte, error) {
	if a.requireDeveloperInScope(ctx) == nil {
		return body, nil
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	if err := maskRawDAGEnv(response); err != nil {
		return nil, err
	}
	if raw, ok := response["localDags"]; ok {
		var locals []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &locals); err != nil {
			return nil, err
		}
		for _, local := range locals {
			if err := maskRawDAGEnv(local); err != nil {
				return nil, err
			}
		}
		masked, err := json.Marshal(locals)
		if err != nil {
			return nil, err
		}
		response["localDags"] = masked
	}
	if err := dropRawConstValues(response); err != nil {
		return nil, err
	}
	return json.Marshal(response)
}

// dropRawConstValues removes the values of the consts under the
// "referenceScope" key of object, as readableReferenceScope does.
func dropRawConstValues(object map[string]json.RawMessage) error {
	raw, ok := object["referenceScope"]
	if !ok {
		return nil
	}
	var scope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &scope); err != nil {
		return err
	}
	rawConsts, ok := scope["consts"]
	if !ok {
		return nil
	}
	var consts []map[string]json.RawMessage
	if err := json.Unmarshal(rawConsts, &consts); err != nil {
		return err
	}
	for _, c := range consts {
		delete(c, "defaultValue")
	}
	kept, err := json.Marshal(consts)
	if err != nil {
		return err
	}
	scope["consts"] = kept
	object["referenceScope"], err = json.Marshal(scope)
	return err
}

// maskRawDAGEnv masks the env values of the DAG under the "dag" key of object.
func maskRawDAGEnv(object map[string]json.RawMessage) error {
	raw, ok := object["dag"]
	if !ok {
		return nil
	}
	var dag map[string]json.RawMessage
	if err := json.Unmarshal(raw, &dag); err != nil {
		return err
	}
	rawEnv, ok := dag["env"]
	if !ok {
		return nil
	}
	var env []string
	if err := json.Unmarshal(rawEnv, &env); err != nil {
		return err
	}
	if len(env) == 0 {
		return nil
	}
	masked, err := json.Marshal(maskEnvValues(env))
	if err != nil {
		return err
	}
	dag["env"] = masked
	object["dag"], err = json.Marshal(dag)
	return err
}

// remoteNodeResponseReader returns resp's body with its Content-Encoding
// removed, and a function that releases the decoder.
func remoteNodeResponseReader(resp *http.Response) (io.Reader, func(), error) {
	switch resp.Header.Get("Content-Encoding") {
	case "gzip":
		gzReader, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, nil, err
		}
		return gzReader, func() { _ = gzReader.Close() }, nil
	case "deflate":
		flateReader := flate.NewReader(resp.Body)
		return flateReader, func() { _ = flateReader.Close() }, nil
	}
	return resp.Body, func() {}, nil
}

type remoteNodeProxy struct {
	remoteNode  *remotenode.RemoteNode
	apiBasePath string
	// logIdleTimeout bounds each wait for log download bytes from the remote
	// node. Zero disables it.
	logIdleTimeout time.Duration
}

// handleRemoteNodeProxy checks if 'remoteNode' is present in the query parameters.
// If yes, it proxies the request to the remote node and returns the remote response.
// If not, it returns nil, indicating to proceed locally.
func (h *remoteNodeProxy) proxy(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && isStepLogDownload(r, h.apiBasePath) {
		// Browser credentials are local; the remote uses its configured authentication.
		r = r.Clone(r.Context())
		r.Method = http.MethodGet
		r.Body = http.NoBody
		r.ContentLength = 0
		r.Header.Del("Content-Length")
		r.Header.Del("Content-Type")
		r.Header.Del("Transfer-Encoding")
		return h.doRequest(nil, r)
	}
	if grantRequestOperations[remoteNodeOperation(r)] {
		var err error
		if r, err = withLegacyGrants(r); err != nil {
			return nil, err
		}
	}
	legacyPath, hasLegacyPath := legacyProxyPath(r.URL.Path, h.apiBasePath)
	if !hasLegacyPath {
		return h.doRequest(r.Body, r)
	}

	body, err := os.CreateTemp("", "dagu-wiki-proxy-*")
	if err != nil {
		return nil, fmt.Errorf("failed to buffer request body: %w", err)
	}
	defer func() {
		_ = body.Close()
		_ = os.Remove(body.Name())
	}()
	bodySize, err := io.Copy(body, r.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to buffer request body: %w", err)
	}
	request := r.Clone(r.Context())
	request.ContentLength = bodySize
	resp, err := h.doRequest(io.NewSectionReader(body, 0, bodySize), request)
	if err != nil || resp.StatusCode != http.StatusNotFound || strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		return resp, err
	}
	_ = resp.Body.Close()

	legacyRequest := r.Clone(r.Context())
	legacyURL := *r.URL
	legacyURL.Path = legacyPath
	legacyRequest.URL = &legacyURL
	legacyRequest.ContentLength = bodySize
	return h.doRequest(io.NewSectionReader(body, 0, bodySize), legacyRequest)
}

// legacyProxyPath returns the path that a remote node of an older release
// serves in place of requestPath, which it answers with 404: the wiki under
// its old name, docs, and the namespaces under theirs, projects.
func legacyProxyPath(requestPath, apiBasePath string) (string, bool) {
	suffix, ok := strings.CutPrefix(requestPath, strings.TrimRight(apiBasePath, "/"))
	if !ok {
		return "", false
	}

	legacySuffix := ""
	switch {
	case suffix == "/namespaces" || strings.HasPrefix(suffix, "/namespaces/"):
		legacySuffix = "/projects" + strings.TrimPrefix(suffix, "/namespaces")
	case suffix == "/wiki":
		legacySuffix = "/docs"
	case strings.HasPrefix(suffix, "/wiki/page"):
		legacySuffix = "/docs/doc" + strings.TrimPrefix(suffix, "/wiki/page")
	case strings.HasPrefix(suffix, "/wiki/"):
		legacySuffix = "/docs/" + strings.TrimPrefix(suffix, "/wiki/")
	case strings.HasPrefix(suffix, "/search/wiki"):
		legacySuffix = "/search/docs" + strings.TrimPrefix(suffix, "/search/wiki")
	case suffix == "/events/wiki-tree":
		legacySuffix = "/events/docs-tree"
	case strings.HasPrefix(suffix, "/events/wiki/"):
		legacySuffix = "/events/docs/" + strings.TrimPrefix(suffix, "/events/wiki/")
	default:
		return "", false
	}
	return strings.TrimRight(apiBasePath, "/") + legacySuffix, true
}

// A remote node of a release with projects names namespace grants
// projectGrants, and the namespace of each grant project.
const (
	legacyGrantsField    = "projectGrants"
	legacyGrantNamespace = "project"
	grantsField          = "namespaceGrants"
	grantNamespace       = "namespace"
)

// grantResponseOperations are the operations whose responses carry namespace
// grants.
var grantResponseOperations = map[string]bool{
	"GetCurrentUser":          true,
	"ListUsers":               true,
	"CreateUser":              true,
	"GetUser":                 true,
	"UpdateUser":              true,
	"ListAPIKeys":             true,
	"CreateAPIKey":            true,
	"GetAPIKey":               true,
	"UpdateAPIKey":            true,
	"ListServiceAccounts":     true,
	"CreateServiceAccount":    true,
	"GetServiceAccount":       true,
	"UpdateServiceAccount":    true,
	"CreateServiceAccountKey": true,
	"UpdateServiceAccountKey": true,
}

// grantRequestOperations are the operations whose request bodies carry
// namespace grants.
var grantRequestOperations = map[string]bool{
	"CreateUser":           true,
	"UpdateUser":           true,
	"CreateAPIKey":         true,
	"UpdateAPIKey":         true,
	"CreateServiceAccount": true,
	"UpdateServiceAccount": true,
}

// remoteNodeOperation returns the OpenAPI operation ID of a remote node
// request, or an empty string when it matches none.
func remoteNodeOperation(r *http.Request) string {
	operation, _ := r.Context().Value(remoteNodeOperationKey{}).(string)
	return operation
}

// withLegacyGrants returns r with the namespace grants of its body under their
// legacy name too. A current node takes both names when they hold the same
// grants. A body it cannot read as grants is forwarded as it is.
func withLegacyGrants(r *http.Request) (*http.Request, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read request body: %w", err)
	}
	if converted, ok := addLegacyGrants(data); ok {
		data = converted
	}
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(data))
	r.ContentLength = int64(len(data))
	return r, nil
}

// addLegacyGrants returns body with a copy of its namespace grants under the
// legacy names, and whether it has grants to copy.
func addLegacyGrants(body []byte) ([]byte, bool) {
	var request map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil || request[legacyGrantsField] != nil {
		return nil, false
	}
	// A null list leaves the grants of an update unchanged, unlike an empty one.
	var grants []api.NamespaceGrant
	if json.Unmarshal(request[grantsField], &grants) != nil || grants == nil {
		return nil, false
	}
	legacy := make([]api.LegacyNamespaceGrant, len(grants))
	for i, grant := range grants {
		legacy[i] = api.LegacyNamespaceGrant{Project: grant.Namespace, Role: grant.Role}
	}
	var err error
	if request[legacyGrantsField], err = json.Marshal(legacy); err != nil {
		return nil, false
	}
	converted, err := json.Marshal(request)
	return converted, err == nil
}

// currentGrants returns body, the response to r, with the namespace grants of
// a remote node of a release with projects under their current names. Other
// responses are returned unchanged.
func currentGrants(r *http.Request, body []byte) ([]byte, error) {
	if !grantResponseOperations[remoteNodeOperation(r)] || !bytes.Contains(body, []byte(`"`+legacyGrantsField+`"`)) {
		return body, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var response any
	if err := decoder.Decode(&response); err != nil {
		return nil, err
	}
	renameLegacyGrants(response)
	return json.Marshal(response)
}

// renameLegacyGrants renames the legacy grants of each object in value, where
// the object has no grants under the current name.
func renameLegacyGrants(value any) {
	switch value := value.(type) {
	case map[string]any:
		if legacy, ok := value[legacyGrantsField]; ok {
			delete(value, legacyGrantsField)
			if _, ok := value[grantsField]; !ok {
				grants, _ := legacy.([]any)
				for _, grant := range grants {
					if grant, ok := grant.(map[string]any); ok {
						if namespace, ok := grant[legacyGrantNamespace]; ok {
							grant[grantNamespace] = namespace
							delete(grant, legacyGrantNamespace)
						}
					}
				}
				value[grantsField] = legacy
			}
		}
		for _, child := range value {
			renameLegacyGrants(child)
		}
	case []any:
		for _, child := range value {
			renameLegacyGrants(child)
		}
	}
}

// doRequest performs the actual proxying of the request to the remote node.
func (h *remoteNodeProxy) doRequest(body io.Reader, r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	q.Del("remoteNode")
	if names, ok := q[namespaceParam]; ok {
		// A remote node of a release with projects reads the namespace as
		// project.
		q[legacyNamespaceParam] = slices.Clone(names)
	}

	remoteURL, err := buildRemoteNodeProxyURL(h.remoteNode.APIBaseURL, r.URL.EscapedPath(), h.apiBasePath, q)
	if err != nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			HTTPStatus: http.StatusBadRequest,
			Message:    err.Error(),
		}
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, remoteURL, body) //nolint:gosec // remoteURL is built from a validated remote-node base URL.
	if err != nil {
		return nil, fmt.Errorf("failed to create new request: %w", err)
	}
	req.ContentLength = r.ContentLength

	// Apply authentication from node configuration
	h.remoteNode.ApplyAuth(req)

	// Copy headers from the original request (skip Authorization since we set it above)
	for k, v := range r.Header {
		if k == "Authorization" {
			continue
		}
		for _, vv := range v {
			req.Header.Add(k, vv)
		}
	}

	// Set the Accept-Encoding header to handle gzip and deflate responses
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	// Add application/json content type
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	// Create a custom transport that skips certificate verification
	transport := &http.Transport{
		DisableCompression: true,
		TLSClientConfig: &tls.Config{
			// Allow insecure TLS connections if the remote node is configured to skip verification
			// This may be necessary for some enterprise setups
			InsecureSkipVerify: h.remoteNode.SkipTLSVerify, // nolint:gosec
			MinVersion:         tls.VersionTLS12,
		},
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   remoteProxyTimeout,
	}
	if isNamespaceDelete(r, h.apiBasePath) {
		client.Timeout = remoteNamespaceDeleteTimeout
	}

	if isDownload(r, h.apiBasePath) {
		// Encoded bodies are forwarded unchanged, so the remote may only use
		// encodings the client accepts.
		if encodings := r.Header.Values("Accept-Encoding"); len(encodings) > 0 {
			req.Header["Accept-Encoding"] = slices.Clone(encodings)
		} else {
			req.Header.Set("Accept-Encoding", "identity")
		}
		// Downloads have no total duration limit; connection setup and
		// stalled transfers remain bounded.
		client.Timeout = 0
		dialer := &net.Dialer{Timeout: remoteProxyTimeout}
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil || h.logIdleTimeout <= 0 {
				return conn, err
			}
			return idleTimeoutConn{Conn: conn, timeout: h.logIdleTimeout}, nil
		}
		transport.TLSHandshakeTimeout = remoteProxyTimeout
		transport.ResponseHeaderTimeout = remoteProxyTimeout
	}

	resp, err := doRemoteNodeProxyRequest(client, req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request to remote node: %w", err)
	}

	if resp == nil {
		return nil, fmt.Errorf("received nil response from remote node")
	}

	return resp, nil
}

// isCleanPath reports whether p has no empty, "." or ".." segments. A single
// trailing slash is allowed.
func isCleanPath(p string) bool {
	clean := path.Clean(p)
	if p != "/" && strings.HasSuffix(p, "/") {
		clean += "/"
	}
	return clean == p
}

// buildRemoteNodeProxyURL joins the remote node's API base URL and the part of
// escapedPath after the local API base path. The path stays escaped as
// received, so the remote node routes it to the operation that the local
// permission check named.
func buildRemoteNodeProxyURL(baseURL, escapedPath, apiBasePath string, query url.Values) (string, error) {
	escapedBase := (&url.URL{Path: apiBasePath}).EscapedPath()
	suffix, ok := strings.CutPrefix(escapedPath, escapedBase)
	if !ok {
		return "", fmt.Errorf("invalid URL path: %s", escapedPath)
	}

	u, err := remotenode.ParseAPIBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	u.RawPath = strings.TrimRight(u.EscapedPath(), "/") + "/" + strings.TrimLeft(suffix, "/")
	if u.Path, err = url.PathUnescape(u.RawPath); err != nil {
		return "", fmt.Errorf("invalid URL path: %s", escapedPath)
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func doRemoteNodeProxyRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	return client.Do(req) //nolint:gosec // request URL is constrained by buildRemoteNodeProxyURL.
}

// idleTimeoutConn fails a read that waits longer than timeout for data.
type idleTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c idleTimeoutConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

// flushWriter flushes after every write so a proxied log download reaches the
// client while the remote transfer is still in progress. Writers that cannot
// flush are written to without flushing.
type flushWriter struct {
	w http.ResponseWriter
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		return n, err
	}
	if err := http.NewResponseController(f.w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		return n, err
	}
	return n, nil
}
