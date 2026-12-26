// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filebackfill "github.com/dagucloud/dagu/v2/internal/persis/file/backfill"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
)

// Server represents a test HTTP server instance
type Server struct {
	Helper

	// transport carries the requests of all clients of the server, so they
	// reuse connections instead of opening one per request.
	transport *http.Transport
}

// runStopTimeout bounds how long a test's cleanup waits for its runs to stop.
const runStopTimeout = 30 * time.Second

// stopRuns stops the run processes a test started and waits for them to exit.
// One that does not writes the stack of each goroutine to stderr, which tells
// where it hangs. configFile is on the command line of each of them.
func stopRuns(t *testing.T, ctx context.Context, runs *launcher.ProcessRegistry, configFile string) {
	t.Helper()
	stopped := runs.Propagate(ctx, syscall.SIGTERM)
	select {
	case <-stopped:
		return
	case <-time.After(runStopTimeout):
		t.Logf("run processes still running %v after SIGTERM", runStopTimeout)
	}
	if err := exec.Command("pkill", "-ABRT", "-P", strconv.Itoa(os.Getpid()), "-f", configFile).Run(); err != nil { //nolint:gosec // the arguments are the test's own
		t.Logf("no stacks of the run processes: %v", err)
		return
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
	}
}

// ReserveServerListener binds a loopback listener and closes it during test cleanup.
func ReserveServerListener(t *testing.T) (net.Listener, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = listener.Close()
	})
	port := listener.Addr().(*net.TCPAddr).Port
	return listener, fmt.Sprintf("%d", port)
}

// SetupServer creates and starts a test server instance
func SetupServer(t *testing.T, opts ...HelperOption) Server {
	t.Helper()

	// Frontend server tests exercise API paths that launch DAG subprocesses.
	// Force them onto a binary built from the current source tree rather than
	// relying on whatever happens to exist in .local/bin.
	opts = append(opts, WithBuiltExecutable())

	// Create a listener and keep it alive until the server binds.
	// This prevents race conditions where parallel tests could steal the port
	// between finding it and binding to it. The server and its clients use the
	// literal IPv4 loopback address: "localhost" can resolve to ::1 for
	// clients while the listener holds only 127.0.0.1, so a request could reach
	// another test's socket that owns the same port number on ::1.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err, "failed to create listener")

	port := listener.Addr().(*net.TCPAddr).Port

	opts = append(opts, WithServerConfig(
		&config.Server{
			Host: "127.0.0.1",
			Port: port,
			Permissions: map[config.Permission]bool{
				config.PermissionWriteDAGs: true,
				config.PermissionRunDAGs:   true,
			},
		},
	))

	helper := Setup(t, opts...)
	for _, setup := range helper.beforeServe {
		setup(helper)
	}

	// Run processes outlive the server that starts them. A test's runs end
	// before its home is removed, so none of them runs on into a later test.
	runs := launcher.NewProcessRegistry()
	helper.Context = launcher.ContextWithProcessRegistry(helper.Context, runs)
	t.Cleanup(func() { stopRuns(t, helper.Context, runs, helper.Config.Paths.ConfigFileUsed) })

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	srv := Server{Helper: helper, transport: transport}

	server, err := srv.newFrontendServer(t, listener)
	if err != nil {
		_ = listener.Close()
		t.Fatalf("server failed to initialize: %v", err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(srv.Context)
	}()

	waitForServerStart(t, srv.healthURL(), serveErr)

	return srv
}

// newFrontendServer constructs the HTTP server with the provided listener.
func (srv *Server) newFrontendServer(t *testing.T, listener net.Listener) (*frontend.Server, error) {
	cc := coordinator.New(srv.ServiceRegistry, CoordinatorClientConfig(srv.Config.Paths.DataDir))

	serverStores := file.NewServerStores(srv.Config)
	namespaces, err := srv.followNamespaces(t, serverStores)
	if err != nil {
		return nil, err
	}
	// Pass the pre-bound listener to the server to avoid port race conditions
	serverOpts := []frontend.ServerOption{
		frontend.WithListener(listener),
		frontend.WithAPIOption(apiv1.WithDAGRunLeaseStore(srv.DAGRunLeaseStore)),
		frontend.WithAPIOption(apiv1.WithWorkerHeartbeatStore(srv.WorkerHeartbeatStore)),
	}
	if namespaces != nil {
		webhooks := frontendfile.NewWebhookNamespaces(srv.Config, serverStores, namespaceregistry.New(srv.Config.Paths.DataDir), namespaces)
		serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithWebhookNamespaces(webhooks)))
		if serverStores.QueueStore != nil {
			serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithSharedQueues(serverStores.QueueStore)))
		}
	}
	serverOpts = append(serverOpts, srv.ServerOptions...)
	settings, err := file.NewNamespaceSettings(srv.Config, serverStores, namespace.DefaultName)
	if err != nil {
		return nil, fmt.Errorf("failed to open the default namespace's settings: %w", err)
	}
	stores, err := frontendfile.NewStores(srv.Context, srv.Config, serverStores, settings)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize server stores: %w", err)
	}
	pauses := store.NewSchedulerPauseStore(srv.Backend.Collection(persis.CollectionSchedulerProcess))
	periods := store.NewPeriodStore(
		srv.Backend.Collection(persis.CollectionSchedulerState),
		srv.Backend.Collection(persis.CollectionSchedulerProcess),
		pauses,
	)
	// While namespaces are on, the server's manager serves the default
	// namespace, as the one of dagu server does.
	manager := srv.DAGRunMgr
	if srv.Config.NamespacesEnabled {
		manager = runtime.NewManager(srv.DAGRunRepository, srv.ProcRepository, srv.Config, runtime.WithManagerNamespace(namespace.Namespace{Name: namespace.DefaultName}))
	}
	server, err := frontend.NewServer(frontend.ServerConfig{
		Context:              srv.Context,
		Config:               srv.Config,
		DAGRepository:        srv.DAGRepository,
		DAGRunRepository:     srv.DAGRunRepository,
		ArtifactRepository:   srv.ArtifactRepository,
		ProcRepository:       srv.ProcRepository,
		QueueStore:           srv.QueueStore,
		DAGRunManager:        manager,
		CoordinatorClient:    cc,
		ServiceRegistry:      srv.ServiceRegistry,
		DAGRunLeaseStore:     srv.DAGRunLeaseStore,
		WorkerHeartbeatStore: srv.WorkerHeartbeatStore,
		SchedulerPauseStore:  pauses,
		RestartBackoffStore:  serverStores.RestartBackoffStore,
		BackfillStore:        filebackfill.New(filebackfill.Dir(srv.Config.Paths.DataDir)),
		PeriodStore:          periods,
		Stores:               stores,
		NamespaceStores:      namespaces,
	}, serverOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create server: %w", err)
	}

	return server, nil
}

// followNamespaces keeps the stores of every registered namespace open while
// namespaces are on, and returns them. It returns nil while namespaces are off.
// The cache stops before the test's directories are removed.
func (srv *Server) followNamespaces(t *testing.T, server *file.ServerStores) (*file.NamespaceStoreCache, error) {
	if !srv.Config.NamespacesEnabled {
		return nil, nil
	}
	open := func(ctx context.Context, p namespace.Namespace) (*file.NamespaceStores, error) {
		return file.NewNamespaceStores(ctx, srv.Config, server, p, file.NamespaceStoreOptions{})
	}
	defaults, err := open(srv.Context, namespace.Namespace{Name: namespace.DefaultName})
	if err != nil {
		return nil, fmt.Errorf("failed to open the default namespace's stores: %w", err)
	}
	cache := file.NewNamespaceStoreCache(namespaceregistry.New(srv.Config.Paths.DataDir), defaults, open, server.NamespaceReleases)
	ctx, cancel := context.WithCancel(srv.Context)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cache, nil
}

func (srv *Server) healthURL() string {
	healthPath := pathutil.BuildMountedAPIEndpointPath(
		srv.Config.Server.BasePath,
		srv.Config.Server.APIBasePath,
		"health",
	)
	return fmt.Sprintf("http://%s:%d%s", srv.Config.Server.Host, srv.Config.Server.Port, healthPath)
}

// Client returns an HTTP client for the server. Each client keeps its own
// cookies; all clients of a server share its connections.
func (srv *Server) Client() *APIClient {
	client := resty.New()
	if srv.transport != nil {
		client.SetTransport(srv.transport)
	}
	return &APIClient{
		server: srv,
		client: client,
	}
}

// APIClient handles HTTP requests to the test server
type APIClient struct {
	server *Server
	client *resty.Client
}

// baseURL returns the base URL for the server
func (c *APIClient) baseURL() string {
	return fmt.Sprintf("http://%s:%d", c.server.Config.Server.Host, c.server.Config.Server.Port)
}

// Request represents an HTTP request being prepared
type Request struct {
	client         *APIClient
	method         string
	path           string
	body           any
	expectedStatus int
	headers        map[string]string
}

// Get prepares a GET request
func (c *APIClient) Get(path string) *Request {
	return &Request{
		client: c,
		method: http.MethodGet,
		path:   path,
	}
}

// Post prepares a POST request with the given body
func (c *APIClient) Post(path string, body any) *Request {
	return &Request{
		client: c,
		method: http.MethodPost,
		path:   path,
		body:   body,
	}
}

// Delete prepares a DELETE request
func (c *APIClient) Delete(path string) *Request {
	return &Request{
		client: c,
		method: http.MethodDelete,
		path:   path,
	}
}

// Patch prepares a PATCH request with the given body
func (c *APIClient) Patch(path string, body any) *Request {
	return &Request{
		client: c,
		method: http.MethodPatch,
		path:   path,
		body:   body,
	}
}

// Put prepares a PUT request with the given body
func (c *APIClient) Put(path string, body any) *Request {
	return &Request{
		client: c,
		method: http.MethodPut,
		path:   path,
		body:   body,
	}
}

// ExpectStatus sets the expected HTTP status code
func (r *Request) ExpectStatus(code int) *Request {
	r.expectedStatus = code
	return r
}

// WithHeader adds a header to the request
func (r *Request) WithHeader(key, value string) *Request {
	if r.headers == nil {
		r.headers = make(map[string]string)
	}
	r.headers[key] = value
	return r
}

// WithBearerToken adds a Bearer token to the Authorization header
func (r *Request) WithBearerToken(token string) *Request {
	return r.WithHeader("Authorization", "Bearer "+token)
}

// WithBasicAuth adds Basic authentication to the request
func (r *Request) WithBasicAuth(username, password string) *Request {
	return r.WithHeader("Authorization", "Basic "+basicAuth(username, password))
}

// basicAuth returns the base64 encoded basic auth string
func basicAuth(username, password string) string {
	auth := username + ":" + password
	return base64.StdEncoding.EncodeToString([]byte(auth))
}

// Send executes the request and returns the response
func (r *Request) Send(t *testing.T) *Response {
	t.Helper()

	req := r.client.client.R()
	url := r.client.baseURL() + r.path

	// Apply custom headers
	for key, value := range r.headers {
		req.SetHeader(key, value)
	}

	var res *resty.Response
	var err error

	switch r.method {
	case http.MethodGet:
		res, err = req.Get(url)
	case http.MethodPost:
		jsonBody, jsonErr := json.Marshal(r.body)
		require.NoError(t, jsonErr, "failed to marshal request body")

		res, err = req.
			SetBody(jsonBody).
			SetHeader("Content-Type", "application/json").
			Post(url)
	case http.MethodPatch:
		jsonBody, jsonErr := json.Marshal(r.body)
		require.NoError(t, jsonErr, "failed to marshal request body")

		res, err = req.
			SetBody(jsonBody).
			SetHeader("Content-Type", "application/json").
			Patch(url)
	case http.MethodPut:
		if raw, ok := r.body.([]byte); ok {
			// A byte slice is sent as it is, for the routes that take a file.
			res, err = req.
				SetBody(raw).
				SetHeader("Content-Type", "application/octet-stream").
				Put(url)
			break
		}
		jsonBody, jsonErr := json.Marshal(r.body)
		require.NoError(t, jsonErr, "failed to marshal request body")

		res, err = req.
			SetBody(jsonBody).
			SetHeader("Content-Type", "application/json").
			Put(url)
	case http.MethodDelete:
		res, err = req.Delete(url)
	default:
		t.Fatalf("unsupported HTTP method: %s", r.method)
	}

	require.NoError(t, err, "failed to make %s request", r.method)

	if r.expectedStatus != 0 {
		t.Logf("expected status code: %d, actual status code: %d", r.expectedStatus, res.StatusCode())
		require.Equal(t, r.expectedStatus, res.StatusCode(), "unexpected status code; body: %s", res.Body())
	}

	return &Response{
		Body:     string(res.Body()),
		Response: res,
	}
}

// Response represents an HTTP response
type Response struct {
	Body     string
	Response *resty.Response
}

// Unmarshal parses the response body into the provided value
func (r *Response) Unmarshal(t *testing.T, v any) {
	t.Helper()
	err := json.Unmarshal([]byte(r.Body), v)
	require.NoError(t, err, "failed to unmarshal response body")
}

// waitForServerStart polls the health endpoint until the server is ready.
// serverStartTimeout bounds the wait for a test server to answer its health
// check, which only catches a server that hangs: one that fails reports it
// at once. The first server of a test process parses the API specification,
// and a CI runner busy with race-enabled test binaries has stretched that
// past 30 seconds.
const serverStartTimeout = 2 * time.Minute

func waitForServerStart(t *testing.T, url string, serveErr <-chan error) {
	t.Helper()

	const retryDelay = 100 * time.Millisecond

	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(serverStartTimeout)
	var lastErr error

	for time.Now().Before(deadline) {
		select {
		case err := <-serveErr:
			if err != nil {
				t.Fatalf("server failed before health endpoint became ready: %v", err)
			}
			t.Fatal("server stopped before health endpoint became ready")
		default:
		}

		resp, err := client.Get(url)
		switch {
		case err == nil && resp != nil && resp.StatusCode == http.StatusOK:
			_ = resp.Body.Close()
			return
		case resp != nil:
			statusCode := resp.StatusCode
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("unexpected status %d", statusCode)
		default:
			lastErr = err
		}
		time.Sleep(retryDelay)
	}

	t.Fatalf("server health endpoint did not become ready within %s: %v", serverStartTimeout, lastErr)
}
