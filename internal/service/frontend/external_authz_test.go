// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
)

func externalAuthzServerConfig(keysFile, pdpURL string) *config.Config {
	return &config.Config{
		DefaultExecMode: config.ExecutionModeLocal,
		Server: config.Server{
			APIBasePath: "/api/v1",
			Auth: config.Auth{
				Mode: config.AuthModeNone,
				External: config.AuthExternal{
					Enabled: true,
					Token: config.ExternalIdentityToken{
						Header: "X-Identity-Token", Issuer: "gw", Audience: "dagu",
						MaxAge: time.Minute, PublicKeysFile: keysFile,
					},
					AuthZEN: config.ExternalAuthZEN{BaseURL: pdpURL, Timeout: time.Second},
				},
			},
			AccessLog: config.AccessLogNone,
			Terminal:  config.TerminalConfig{MaxSessions: 5},
			SSE: config.SSEConfig{
				MaxTopicsPerConnection: 20,
				MaxClients:             100,
				HeartbeatInterval:      time.Hour,
			},
		},
		UI:       config.UI{MaxDashboardPageLimit: 100},
		Webhooks: config.WebhooksConfig{MaxPayloadSize: config.DefaultWebhookMaxPayloadSize},
	}
}

func TestServerExternalAuthzGatesSurfaces(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	keysFile := filepath.Join(t.TempDir(), "keys.pem")
	require.NoError(t, os.WriteFile(keysFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600))

	var mu sync.Mutex
	// Namespaces are off, so the PDP gets the resource type project, as
	// releases before namespaces sent it.
	allowed := map[string]bool{
		"alice server.read server:dagu":     true,
		"carol stream.read project:default": true,
		"carol mcp.use server:dagu":         true,
	}
	pdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Subject  struct{ ID string }
			Action   struct{ Name string }
			Resource struct{ Type, ID string }
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		question := req.Subject.ID + " " + req.Action.Name + " " + req.Resource.Type + ":" + req.Resource.ID
		mu.Lock()
		decision := allowed[question]
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"decision": decision})
	}))
	t.Cleanup(pdp.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	cfg := externalAuthzServerConfig(keysFile, pdp.URL)
	cfg.Server.SSE.HeartbeatInterval = 50 * time.Millisecond
	srv, err := NewServer(ServerConfig{Context: ctx, Config: cfg}, WithListener(listener),
		WithLicenseManager(license.NewTestManager(license.FeatureSSO, license.FeatureRBAC)))
	require.NoError(t, err)
	parseSharedSpec(t, srv)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Error("server did not shut down")
		}
	})

	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	baseURL := "http://" + listener.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := client.Get(baseURL + "/api/v1/health")
		if err != nil {
			return false
		}
		return resp.Body.Close() == nil
	}, 10*time.Second, 20*time.Millisecond, "server never started serving")

	token := func(sub string) string {
		now := time.Now()
		signed, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"iss": "gw", "aud": "dagu", "sub": sub,
			"iat": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
		}).SignedString(priv)
		require.NoError(t, err)
		return signed
	}
	send := func(method, path, tok string) *http.Response {
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path, nil)
		require.NoError(t, err)
		if tok != "" {
			req.Header.Set("X-Identity-Token", tok)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		return resp
	}
	status := func(method, path, tok string) int {
		resp := send(method, path, tok)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	// errorCode returns the code of the JSON error that a request gets.
	errorCode := func(method, path, tok string) string {
		resp := send(method, path, tok)
		defer func() { _ = resp.Body.Close() }()
		var body struct{ Code string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		return body.Code
	}

	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/health", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/dags", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/dags", token("alice")+"x"))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/dags", token("alice")))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/openapi.json", token("alice")))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/openapi.json", token("bob")))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/events/stream", ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/events/stream", token("alice")))
	assert.Equal(t, "forbidden", errorCode(http.MethodGet, "/api/v1/events/stream", token("alice")))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/events/stream", token("carol")))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodPost, "/mcp", ""))
	assert.Equal(t, "unauthorized", errorCode(http.MethodPost, "/mcp", ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodPost, "/mcp", token("alice")))
	assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, status(http.MethodPost, "/mcp", token("carol")))

	// An open stream is asked again at each heartbeat and closes once the
	// policy no longer allows it.
	stream := send(http.MethodGet, "/api/v1/events/stream", token("carol"))
	defer func() { _ = stream.Body.Close() }()
	require.Equal(t, http.StatusOK, stream.StatusCode)
	mu.Lock()
	delete(allowed, "carol stream.read project:default")
	mu.Unlock()
	closed := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, stream.Body)
		closed <- err
	}()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the stream stayed open after its grant was revoked")
	}
}

func TestServerExternalAuthzFailsAtStart(t *testing.T) {
	cfg := externalAuthzServerConfig(filepath.Join(t.TempDir(), "missing.pem"), "http://127.0.0.1:1")
	_, err := NewServer(ServerConfig{Context: context.Background(), Config: cfg})
	require.ErrorContains(t, err, "auth.external.token.public_keys_file")
}

// With external authorization, a queue of config.yaml lists the runs of the
// namespace that the policy was asked about and counts those of the others,
// as for a caller whose roles reach that namespace alone: over REST, and in
// the queues topic of a stream of that namespace. The PDP is asked each
// request's own question and nothing more.
func TestServerExternalAuthzSharedQueue(t *testing.T) {
	t.Parallel()
	var billing namespace.Namespace
	s := startExternalAuthzServer(t, withBilling(t, &billing, func(setup *ServerConfig, stores *persisfile.NamespaceStores) {
		setup.Config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: sharedQueue, MaxActiveRuns: 2}}}
		fillSharedQueue(t, setup.Config, "", "own", setup.DAGRunRepository)
		fillSharedQueue(t, setup.Config, billing.ID, "other", stores.DAGRunRepository)
	}), "carol queues.read namespace:default", "carol stream.read namespace:default")
	tok := s.token(t, "carol")
	// read decodes the JSON that carol gets from path into out, and checks
	// that it tells nothing of billing's runs.
	read := func(path string, out any) {
		t.Helper()
		resp := s.send(t, http.MethodGet, path, tok)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode, path)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "other-", path)
		require.NoError(t, json.Unmarshal(body, out))
	}
	assertQueue := func(q openapiv1.Queue) {
		t.Helper()
		require.Len(t, q.Running, 1)
		assert.Equal(t, "own-running", q.Running[0].DagRunId)
		assert.Equal(t, 1, q.QueuedCount)
		assert.Equal(t, new(1), q.HiddenRunningCount)
		assert.Equal(t, new(1), q.HiddenQueuedCount)
	}

	var list openapiv1.ListQueues200JSONResponse
	read("/api/v1/queues?namespace=default", &list)
	require.Len(t, list.Queues, 1)
	assertQueue(list.Queues[0])
	var shared openapiv1.GetQueue200JSONResponse
	read("/api/v1/queues/"+sharedQueue+"?namespace=default", &shared)
	assertQueue(openapiv1.Queue(shared))
	var items openapiv1.ListQueueItems200JSONResponse
	read("/api/v1/queues/"+sharedQueue+"/items?namespace=default", &items)
	require.Len(t, items.Items, 1)
	assert.Equal(t, "own-queued", items.Items[0].DagRunId)
	assert.Equal(t, new(1), items.HiddenQueuedCount)

	stream := s.openStream(t, "carol", "queues:")
	assert.Equal(t, []string{"queues:"}, streamControl(t, stream).Subscribed)
	frame := nextFrame(t, stream, func(frame streamFrame) bool { return frame.event == "message" })
	assert.NotContains(t, frame.data, "other-")
	var message struct {
		Payload openapiv1.ListQueues200JSONResponse
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &message))
	require.Len(t, message.Payload.Queues, 1)
	assertQueue(message.Payload.Queues[0])

	assert.Equal(t, []string{
		"carol queues.read namespace:default",
		"carol queues.read namespace:default",
		"carol queues.read namespace:default",
		"carol stream.read namespace:default",
	}, s.questions())
}

// With external authorization, a request for a DAG that its namespace lacks
// answers 404 without naming the namespaces that have one: the policy was
// asked about the addressed namespace alone. MCP, whose mcp.use the policy
// allows on the server, still names them.
func TestServerExternalAuthzMissingDAG(t *testing.T) {
	t.Parallel()
	var billing namespace.Namespace
	s := startExternalAuthzServer(t, withBilling(t, &billing, func(_ *ServerConfig, stores *persisfile.NamespaceStores) {
		addDAG(t, stores, "etl")
	}), "carol workflows.read workflow:default/etl", "carol mcp.use server:dagu")
	tok := s.token(t, "carol")

	resp := s.send(t, http.MethodGet, "/api/v1/dags/etl?namespace=default", tok)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	var notFound openapiv1.Error
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&notFound))
	assert.Equal(t, "DAG etl not found in namespace default", notFound.Message)
	assert.Nil(t, notFound.Details)
	assert.Equal(t, []string{"carol workflows.read workflow:default/etl"}, s.questions())

	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0.0.0"}, nil).Connect(t.Context(),
		&mcpsdk.StreamableClientTransport{
			Endpoint: s.baseURL + "/mcp", DisableStandaloneSSE: true,
			HTTPClient: &http.Client{Transport: identityTokenTransport(tok)},
		}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{
		Name: "dagu_read", Arguments: map[string]any{"target": "dag", "name": "etl"},
	})
	require.NoError(t, err)
	output, _ := result.StructuredContent.(map[string]any)
	assert.Equal(t, "DAG etl not found in namespace default; namespaces with a DAG of that name: billing", output["message"])
	// Each MCP request asks mcp.use, and nothing else.
	for _, question := range s.questions()[1:] {
		assert.Equal(t, "carol mcp.use server:dagu", question)
	}
}

// sharedQueue is the queue that config.yaml defines, which every namespace
// shares.
const sharedQueue = "shared"

// externalAuthzServer is a server with namespaces and the external
// authorization hook on, and what its PDP got.
type externalAuthzServer struct {
	baseURL string
	client  *http.Client
	priv    ed25519.PrivateKey

	mu sync.Mutex
	// asked holds the questions that the PDP got, in order.
	asked []string
}

// startExternalAuthzServer serves a server with namespaces and the external
// authorization hook on until the test ends. Its PDP allows the questions in
// allowed, written as "subject action type:id". configure changes the setup
// before the server is built.
func startExternalAuthzServer(t *testing.T, configure func(*ServerConfig), allowed ...string) *externalAuthzServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	keysFile := filepath.Join(t.TempDir(), "keys.pem")
	require.NoError(t, os.WriteFile(keysFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600))

	s := &externalAuthzServer{priv: priv}
	pdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Subject  struct{ ID string }
			Action   struct{ Name string }
			Resource struct{ Type, ID string }
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		question := req.Subject.ID + " " + req.Action.Name + " " + req.Resource.Type + ":" + req.Resource.ID
		s.mu.Lock()
		s.asked = append(s.asked, question)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"decision": slices.Contains(allowed, question)})
	}))
	t.Cleanup(pdp.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	setup := namespaceSetup(t, ctx, externalAuthzServerConfig(keysFile, pdp.URL))
	configure(&setup)
	// The queue paths read the queues of config.yaml, as on a served server.
	srv, err := NewServer(setup, WithListener(listener),
		WithLicenseManager(license.NewTestManager(license.FeatureSSO, license.FeatureRBAC)),
		WithAPIOption(apiv1.WithSharedQueues(persisfile.NewServerStores(setup.Config).QueueStore)))
	require.NoError(t, err)
	parseSharedSpec(t, srv)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Error("server did not shut down")
		}
	})

	s.client = &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	s.baseURL = "http://" + listener.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := s.client.Get(s.baseURL + "/api/v1/health")
		if err != nil {
			return false
		}
		return resp.Body.Close() == nil
	}, 10*time.Second, 20*time.Millisecond, "server never started serving")
	return s
}

// namespaceSetup turns namespaces on in cfg, places its state in a test
// directory, and returns the setup of a server that serves the default
// namespace, registered as the first start registers it.
func namespaceSetup(t *testing.T, ctx context.Context, cfg *config.Config) ServerConfig {
	t.Helper()
	root := t.TempDir()
	cfg.NamespacesEnabled = true
	cfg.Core.SkipExamples = true
	cfg.Paths = config.PathsConfig{
		DataDir:            filepath.Join(root, "data"),
		DAGsDir:            filepath.Join(root, "dags"),
		NamespacesDir:      filepath.Join(root, "namespaces"),
		LogDir:             filepath.Join(root, "logs"),
		ServiceRegistryDir: filepath.Join(root, "service-registry"),
		UsersDir:           filepath.Join(root, "users"),
		APIKeysDir:         filepath.Join(root, "apikeys"),
		RemoteNodesDir:     filepath.Join(root, "remote-nodes"),
		WorkspacesDir:      filepath.Join(root, "workspaces"),
	}
	server := persisfile.NewServerStores(cfg)
	open := func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
	}
	defaultNamespace := namespace.Namespace{Name: namespace.DefaultName}
	defaults, err := open(ctx, defaultNamespace)
	require.NoError(t, err)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err = registry.EnsureDefault(ctx)
	require.NoError(t, err)
	return ServerConfig{
		Context:          ctx,
		Config:           cfg,
		DAGRepository:    defaults.DAGRepository,
		DAGRunRepository: defaults.DAGRunRepository,
		ProcRepository:   defaults.ProcRepository,
		QueueStore:       defaults.QueueStore,
		DAGRunManager: runtime.NewManager(defaults.DAGRunRepository, defaults.ProcRepository, cfg,
			runtime.WithManagerNamespace(defaultNamespace)),
		Stores:          Stores{Namespaces: registry},
		NamespaceStores: persisfile.NewNamespaceStoreCache(registry, defaults, open, server.NamespaceReleases),
	}
}

// withBilling gives a server a namespace billing beside the default one, and
// has fill set the server up, with the stores of billing, before it starts.
func withBilling(t *testing.T, billing *namespace.Namespace, fill func(*ServerConfig, *persisfile.NamespaceStores)) func(*ServerConfig) {
	return func(setup *ServerConfig) {
		var err error
		*billing, err = setup.Stores.Namespaces.Create(t.Context(), namespace.CreateInput{Name: "billing"})
		require.NoError(t, err)
		// The server serves billing from its start.
		require.NoError(t, setup.NamespaceStores.Refresh(t.Context()))
		stores, ok := setup.NamespaceStores.Get(billing.ID)
		require.True(t, ok)
		fill(setup, stores)
	}
}

// addDAG writes a DAG file called name in the DAG directory of stores.
func addDAG(t *testing.T, stores *persisfile.NamespaceStores, name string) {
	t.Helper()
	dir := stores.Paths.DAGsDir
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".yaml"), []byte("steps:\n  - run: echo hi\n"), 0o600))
}

// fillSharedQueue puts two runs of the DAG etl of the namespace with the ID
// id, "" for the default one, in the queue shared, recording them in runs:
// <prefix>-running holds a slot, and <prefix>-queued waits.
func fillSharedQueue(t *testing.T, cfg *config.Config, id, prefix string, runs *persis.DAGRunRepository) {
	t.Helper()
	ctx := t.Context()
	running := ir.DAGRunRef{Name: "etl", ID: prefix + "-running"}
	queued := ir.DAGRunRef{Name: "etl", ID: prefix + "-queued"}
	for _, ref := range []ir.DAGRunRef{running, queued} {
		attempt, err := runs.CreateAttempt(ctx, &ir.DAG{Name: ref.Name}, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Status: ir.Queued,
		}))
		require.NoError(t, attempt.Close(ctx))
	}
	shared := persisfile.NewServerStores(cfg).QueueStore
	require.NoError(t, shared.ForNamespace(id, nil, []string{sharedQueue}).Enqueue(ctx, sharedQueue, queue.QueuePriorityLow, queued))
	_, err := shared.Admit(ctx, sharedQueue, queue.AdmittedRun{NamespaceID: id, DAGRun: running})
	require.NoError(t, err)
}

// identityTokenTransport sends its value as the identity token of each request.
type identityTokenTransport string

func (token identityTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Identity-Token", string(token))
	return http.DefaultTransport.RoundTrip(req)
}

// token returns an identity token that names sub.
func (s *externalAuthzServer) token(t *testing.T, sub string) string {
	t.Helper()
	now := time.Now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "gw", "aud": "dagu", "sub": sub,
		"iat": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
	}).SignedString(s.priv)
	require.NoError(t, err)
	return signed
}

// send sends a request with the identity token tok.
func (s *externalAuthzServer) send(t *testing.T, method, path, tok string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.baseURL+path, nil)
	require.NoError(t, err)
	req.Header.Set("X-Identity-Token", tok)
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	return resp
}

// questions returns the questions that the PDP got, in order.
func (s *externalAuthzServer) questions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// streamFrame is one event of an event stream.
type streamFrame struct {
	event string
	data  string
}

// openStream opens, as sub, the event stream of the default namespace with
// topics, and returns its events until the test ends.
func (s *externalAuthzServer) openStream(t *testing.T, sub string, topics ...string) <-chan streamFrame {
	t.Helper()
	query := url.Values{"namespace": {namespace.DefaultName}, "topic": topics}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.baseURL+"/api/v1/events/stream?"+query.Encode(), nil)
	require.NoError(t, err)
	req.Header.Set("X-Identity-Token", s.token(t, sub))
	// A compressed response would hold events back in the compressor.
	req.Header.Set("Accept-Encoding", "identity")
	// The stream outlives the timeout of s.client.
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)

	frames := make(chan streamFrame)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(resp.Body)
		var frame streamFrame
		for scanner.Scan() {
			switch line := scanner.Text(); {
			case line == "" && frame.data != "":
				select {
				case frames <- frame:
				case <-t.Context().Done():
					return
				}
				frame = streamFrame{}
			case strings.HasPrefix(line, "event: "):
				frame.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				frame.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return frames
}

// streamControl returns the control event that a stream of frames opens
// with.
func streamControl(t *testing.T, frames <-chan streamFrame) sse.StreamControlEvent {
	t.Helper()
	frame := nextFrame(t, frames, func(streamFrame) bool { return true })
	require.Equal(t, "control", frame.event)
	var control sse.StreamControlEvent
	require.NoError(t, json.Unmarshal([]byte(frame.data), &control))
	return control
}

// nextFrame returns the next frame of a stream that match accepts. The test
// fails when the stream ends or sends none in time.
func nextFrame(t *testing.T, frames <-chan streamFrame, match func(streamFrame) bool) streamFrame {
	t.Helper()
	timeout := time.After(streamWaitTimeout(t))
	for {
		select {
		case frame, ok := <-frames:
			require.True(t, ok, "the stream ended")
			if match(frame) {
				return frame
			}
		case <-timeout:
			require.FailNow(t, "the stream sent no awaited event in time")
		}
	}
}
