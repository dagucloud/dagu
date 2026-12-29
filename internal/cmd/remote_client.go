// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/namespace"
)

const defaultRemoteTimeout = 30 * time.Second

// maxRemoteErrorReadBytes bounds the error body read from a remote server so a
// misbehaving server cannot force an arbitrary allocation. A refused inventory
// import lists every rule it breaks, so the bound holds about 200,000 rules.
const maxRemoteErrorReadBytes = 16 << 20

// maxRemoteErrorBodyBytes bounds the message printed from an error body that
// is not a JSON error.
const maxRemoteErrorBodyBytes = 64 * 1024

const (
	// namespaceQueryParam is the query parameter that names the namespace of
	// a request.
	namespaceQueryParam = "namespace"
	// legacyNamespaceQueryParam names it to a server of a release with
	// projects. A later server takes it with the same value as namespace.
	legacyNamespaceQueryParam = "project"
)

type remoteClient struct {
	baseURL string
	apiKey  string
	// basicAuth, when set, authenticates in place of the API key.
	basicAuth *config.AuthBasic
	client    *http.Client
	// namespace is the namespace whose DAGs, runs, connections, and nodes the
	// requests address. A request names it unless it is the default
	// namespace, which a server without namespaces serves alone.
	namespace string
	// served, unless nil, confirms that the server serves namespace before
	// a request first names it.
	served *namespaceCheck
}

// namespaceCheck confirms once that the server of a remote context lists a
// namespace for the context's API key. A server without namespaces ignores
// the parameter that names one, and would act on its default namespace.
type namespaceCheck struct {
	// context names the remote context, and source the flag or the
	// variable that names the namespace.
	context, source string
	once            sync.Once
	err             error
}

type remoteError struct {
	StatusCode int
	Message    string
	// Rules are the broken rules a refused inventory change lists.
	Rules []api.InventoryRuleError
	// Refused are the carried steps that a refused start of selected steps
	// lists.
	Refused []api.CarriedStepCheck
}

func (e *remoteError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("remote request failed with status %d", e.StatusCode)
	}
	return e.Message
}

func (e *remoteError) NotFound() bool {
	return e != nil && e.StatusCode == http.StatusNotFound
}

type remoteHistoryQuery struct {
	Name     string
	From     *int64
	To       *int64
	Statuses []int
	RunID    string
	Labels   []string
}

func newRemoteClient(ctx *cliContext) (*remoteClient, error) {
	if ctx == nil {
		return nil, errors.New("remote context is required")
	}
	timeout := defaultRemoteTimeout
	if ctx.TimeoutSeconds > 0 {
		timeout = time.Duration(ctx.TimeoutSeconds) * time.Second
	}
	baseURL := strings.TrimRight(ctx.ServerURL, "/")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: ctx.SkipTLSVerify} //nolint:gosec
	return &remoteClient{
		baseURL: baseURL,
		apiKey:  ctx.APIKey,
		client: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}, nil
}

func (c *remoteClient) Test(ctx context.Context) error {
	_, err := c.getCurrentUser(ctx)
	return err
}

func (c *remoteClient) getCurrentUser(ctx context.Context) (*api.UserResponse, error) {
	var out api.UserResponse
	if err := c.serverWide().do(ctx, http.MethodGet, "/auth/me", nil, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *remoteClient) getDAGByFileName(ctx context.Context, fileName string) (*api.DAGFile, error) {
	var out api.GetDAGDetails200JSONResponse
	err := c.do(ctx, http.MethodGet, "/dags/"+url.PathEscape(fileName), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	if out.Dag == nil || out.Dag.Name == "" {
		return nil, fmt.Errorf("remote DAG %q response is missing DAG identity", fileName)
	}
	return &api.DAGFile{FileName: fileName, Dag: api.DAG{Name: out.Dag.Name}}, nil
}

func (c *remoteClient) listDAGs(ctx context.Context, params map[string]string) ([]api.DAGFile, error) {
	var out struct {
		Dags []api.DAGFile `json:"dags"`
	}
	if err := c.do(ctx, http.MethodGet, "/dags", nil, &out, params); err != nil {
		return nil, err
	}
	return out.Dags, nil
}

func (c *remoteClient) resolveDAG(ctx context.Context, arg string) (*api.DAGFile, error) {
	if isLikelyLocalDAGArg(arg) {
		return nil, fmt.Errorf("remote contexts only operate on DAGs already deployed on the server; use the remote DAG fileName instead of %q", arg)
	}
	dag, err := c.getDAGByFileName(ctx, arg)
	if err == nil {
		return dag, nil
	}
	var rerr *remoteError
	if !errors.As(err, &rerr) || !rerr.NotFound() {
		return nil, err
	}
	dags, err := c.listDAGs(ctx, map[string]string{"name": arg})
	if err != nil {
		return nil, err
	}
	if len(dags) == 0 {
		return nil, fmt.Errorf("remote DAG %q was not found", arg)
	}
	if len(dags) > 1 {
		return nil, fmt.Errorf("remote DAG name %q is ambiguous; use the exact fileName", arg)
	}
	return &dags[0], nil
}

func isLikelyLocalDAGArg(arg string) bool {
	if fileutil.IsYAMLFile(arg) {
		return true
	}
	if strings.Contains(arg, "/") {
		return true
	}
	// A bare backslash can be a valid character in a remote file ID, so only
	// unambiguous Windows path prefixes read as local.
	if strings.HasPrefix(arg, `\\`) {
		return true
	}
	return len(arg) > 2 && arg[1] == ':' && arg[2] == '\\'
}

func (c *remoteClient) startDAG(ctx context.Context, fileName string, body api.ExecuteDAGJSONBody) (*api.ExecuteDAG200JSONResponse, error) {
	var out api.ExecuteDAG200JSONResponse
	if err := c.do(ctx, http.MethodPost, "/dags/"+url.PathEscape(fileName)+"/start", body, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *remoteClient) enqueueDAG(ctx context.Context, fileName string, body api.EnqueueDAGDAGRunJSONBody) (*api.EnqueueDAGDAGRun200JSONResponse, error) {
	var out api.EnqueueDAGDAGRun200JSONResponse
	if err := c.do(ctx, http.MethodPost, "/dags/"+url.PathEscape(fileName)+"/enqueue", body, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *remoteClient) listDAGRuns(ctx context.Context, query remoteHistoryQuery) ([]api.DAGRunSummary, error) {
	params := url.Values{}
	if query.From != nil {
		params.Set("fromDate", fmt.Sprintf("%d", *query.From))
	}
	if query.To != nil {
		params.Set("toDate", fmt.Sprintf("%d", *query.To))
	}
	if len(query.Statuses) > 0 {
		for _, status := range query.Statuses {
			params.Add("status", fmt.Sprintf("%d", status))
		}
	}
	if query.RunID != "" {
		params.Set("dagRunId", query.RunID)
	}
	if len(query.Labels) > 0 {
		params.Set("labels", strings.Join(query.Labels, ","))
	}

	var out struct {
		DagRuns []api.DAGRunSummary `json:"dagRuns"`
	}
	path := "/dag-runs"
	if query.Name != "" {
		path = "/dag-runs/" + url.PathEscape(query.Name)
	}
	if err := c.doWithQueryValues(ctx, http.MethodGet, path, nil, &out, params); err != nil {
		return nil, err
	}
	return out.DagRuns, nil
}

func (c *remoteClient) getDAGRunDetails(ctx context.Context, name, dagRunID string) (*api.DAGRunDetails, error) {
	var out api.GetDAGRunDetails200JSONResponse
	if err := c.do(ctx, http.MethodGet, dagRunPath(name, dagRunID), nil, &out, nil); err != nil {
		return nil, err
	}
	return &out.DagRunDetails, nil
}

func (c *remoteClient) getSubDAGRunDetails(ctx context.Context, name, dagRunID, subDAGRunID string) (*api.DAGRunDetails, error) {
	var out struct {
		DagRunDetails api.DAGRunDetails `json:"dagRunDetails"`
	}
	path := dagRunPath(name, dagRunID) + subDAGRunPath(subDAGRunID)
	if err := c.do(ctx, http.MethodGet, path, nil, &out, nil); err != nil {
		return nil, err
	}
	return &out.DagRunDetails, nil
}

func (c *remoteClient) stopAllDAGRuns(ctx context.Context, fileName string) error {
	return c.do(ctx, http.MethodPost, "/dags/"+url.PathEscape(fileName)+"/stop-all", nil, nil, nil)
}

func (c *remoteClient) stopDAGRun(ctx context.Context, name, dagRunID string) error {
	return c.do(ctx, http.MethodPost, dagRunPath(name, dagRunID)+"/stop", nil, nil, nil)
}

func (c *remoteClient) retryDAGRun(ctx context.Context, name, dagRunID string, body api.RetryDAGRunJSONBody) error {
	return c.do(ctx, http.MethodPost, dagRunPath(name, dagRunID)+"/retry", body, nil, nil)
}

// setStepHold holds or releases a step of the DAG-run, or, unless subDAGRunID is
// empty, of that sub DAG-run of it.
func (c *remoteClient) setStepHold(ctx context.Context, name, dagRunID, subDAGRunID, stepName string, held bool) error {
	path := dagRunPath(name, dagRunID)
	if subDAGRunID != "" {
		path += subDAGRunPath(subDAGRunID)
	}
	return c.do(ctx, http.MethodPut, path+"/steps/"+url.PathEscape(stepName)+"/hold", api.SetStepHoldRequest{Hold: &held}, nil, nil)
}

func (c *remoteClient) rescheduleDAGRun(ctx context.Context, name, dagRunID string, body api.RescheduleDAGRunJSONBody) (*api.RescheduleDAGRun200JSONResponse, error) {
	var out api.RescheduleDAGRun200JSONResponse
	if err := c.do(ctx, http.MethodPost, dagRunPath(name, dagRunID)+"/reschedule", body, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *remoteClient) dequeueDAGRun(ctx context.Context, name, dagRunID string) error {
	return c.do(ctx, http.MethodGet, dagRunPath(name, dagRunID)+"/dequeue", nil, nil, nil)
}

func (c *remoteClient) listQueueItems(ctx context.Context, queueName string, limit int, cursor string) (*api.QueuedDAGRunsPageResponse, error) {
	var out api.QueuedDAGRunsPageResponse
	params := map[string]string{}
	if limit > 0 {
		params["limit"] = fmt.Sprintf("%d", limit)
	}
	if cursor != "" {
		params["cursor"] = cursor
	}
	if err := c.do(ctx, http.MethodGet, "/queues/"+url.PathEscape(queueName)+"/items", nil, &out, params); err != nil {
		return nil, err
	}
	return &out, nil
}

func dagRunPath(name, dagRunID string) string {
	return "/dag-runs/" + url.PathEscape(name) + "/" + url.PathEscape(dagRunID)
}

// subDAGRunPath is the path of a sub DAG-run below that of its root DAG-run.
func subDAGRunPath(subDAGRunID string) string {
	return "/sub-dag-runs/" + url.PathEscape(subDAGRunID)
}

func (c *remoteClient) do(ctx context.Context, method, path string, body any, out any, query map[string]string) error {
	values := url.Values{}
	for key, value := range query {
		if value != "" {
			values.Set(key, value)
		}
	}
	return c.doWithQueryValues(ctx, method, path, body, out, values)
}

func (c *remoteClient) doWithQueryValues(ctx context.Context, method, path string, body any, out any, query url.Values) error {
	fullURL, err := c.requestURL(ctx, path, query)
	if err != nil {
		return err
	}

	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case c.basicAuth != nil:
		req.SetBasicAuth(c.basicAuth.Username, c.basicAuth.Password)
	case c.apiKey != "":
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeRemoteError(resp)
	}
	if out == nil {
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			return err
		}
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// requestURL returns the URL of a request to path with query, which names
// the client's namespace unless that is the default one.
func (c *remoteClient) requestURL(ctx context.Context, path string, query url.Values) (string, error) {
	if c.namesNamespace() {
		if err := c.checkNamespace(ctx); err != nil {
			return "", err
		}
		query = maps.Clone(query)
		if query == nil {
			query = url.Values{}
		}
		query.Set(namespaceQueryParam, c.namespace)
		query.Set(legacyNamespaceQueryParam, c.namespace)
	}
	fullURL := c.baseURL + path
	if encoded := query.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}
	return fullURL, nil
}

// namesNamespace reports whether the client's requests name its namespace.
// The default one goes unnamed, which a server without namespaces serves.
func (c *remoteClient) namesNamespace() bool {
	return c.namespace != "" && !strings.EqualFold(c.namespace, namespace.DefaultName)
}

// checkNamespace confirms once that the server lists the client's namespace
// for the context's API key, and is nil for a namespace that requests do not
// name. Every request that names the namespace runs it first. A command runs
// it itself where that would come too late: before a change to the whole
// server made for the namespace, or before a request whose error it does not
// report.
func (c *remoteClient) checkNamespace(ctx context.Context) error {
	check := c.served
	if check == nil || !c.namesNamespace() {
		return nil
	}
	check.once.Do(func() {
		var out api.NamespaceListResponse
		err := c.serverWide().do(ctx, http.MethodGet, "/namespaces", nil, &out, nil)
		if rerr, ok := errors.AsType[*remoteError](err); ok && rerr.NotFound() {
			check.err = fmt.Errorf("the server of context %s has no namespaces, and %s names %q; pass --%s %s only if you mean the DAGs of that server",
				check.context, check.source, c.namespace, namespaceFlag.name, namespace.DefaultName)
			return
		}
		if err != nil {
			check.err = fmt.Errorf("failed to check namespace %q on context %s: %w", c.namespace, check.context, err)
			return
		}
		if !slices.ContainsFunc(out.Namespaces, func(n api.Namespace) bool { return strings.EqualFold(n.Name, c.namespace) }) {
			check.err = fmt.Errorf("namespace %q does not exist on context %s, or the context's API key cannot see it; %s names it",
				c.namespace, check.context, check.source)
		}
	})
	return check.err
}

// serverWide returns c without its namespace, for a request to a path that
// belongs to the whole server, on which a server refuses the namespace
// parameter.
func (c *remoteClient) serverWide() *remoteClient {
	whole := *c
	whole.namespace, whole.served = "", nil
	return &whole
}

func decodeRemoteError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxRemoteErrorReadBytes))
	if len(data) == 0 {
		return &remoteError{StatusCode: resp.StatusCode, Message: resp.Status}
	}
	var apiErr struct {
		Code    string                   `json:"code"`
		Message string                   `json:"message"`
		Errors  []api.InventoryRuleError `json:"errors"`
		Details struct {
			RefusedSteps []api.CarriedStepCheck `json:"refusedSteps"`
		} `json:"details"`
	}
	if err := json.Unmarshal(data, &apiErr); err == nil {
		switch {
		case apiErr.Message != "":
			return &remoteError{StatusCode: resp.StatusCode, Message: apiErr.Message, Rules: apiErr.Errors, Refused: apiErr.Details.RefusedSteps}
		case apiErr.Code != "":
			// A server error hides its cause and sends only its code.
			return &remoteError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("%s (%s)", resp.Status, apiErr.Code)}
		}
	}
	msg := strings.TrimSpace(string(data))
	if len(data) > maxRemoteErrorBodyBytes {
		// The cap can split a UTF-8 codepoint; cut on a rune boundary and
		// mark the message as truncated.
		msg = stringutil.TruncUTF8Bytes(msg, maxRemoteErrorBodyBytes-len("…")) + "…"
	}
	return &remoteError{StatusCode: resp.StatusCode, Message: msg}
}
