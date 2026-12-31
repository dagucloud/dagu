// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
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

	openapiv1 "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v3/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v3/internal/queue"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/sse"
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

// externalAuthzServer is a server with the external authorization hook on,
// and the PDP it asks.
type externalAuthzServer struct {
	srv     *Server
	baseURL string
	client  *http.Client
	priv    ed25519.PrivateKey

	mu sync.Mutex
	// allowed holds the questions that the PDP allows, written as
	// "subject action type:id".
	allowed map[string]bool
	// asked holds the questions that the PDP got, in order.
	asked []string
}

// startExternalAuthzServer serves a server with the external authorization
// hook on until the test ends. Its PDP allows the questions in allowed.
// configure, when set, changes the setup before the server is built.
func startExternalAuthzServer(t *testing.T, configure func(*ServerConfig), allowed ...string) *externalAuthzServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	keysFile := filepath.Join(t.TempDir(), "keys.pem")
	require.NoError(t, os.WriteFile(keysFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600))

	s := &externalAuthzServer{priv: priv, allowed: make(map[string]bool)}
	for _, question := range allowed {
		s.allowed[question] = true
	}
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
		decision := s.allowed[question]
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"decision": decision})
	}))
	t.Cleanup(pdp.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	setup := namespaceSetup(t, ctx, externalAuthzServerConfig(keysFile, pdp.URL), Stores{})
	if configure != nil {
		configure(&setup)
	}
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

	s.srv = srv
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

// send sends a request with body and the identity token tok, none when tok
// is empty.
func (s *externalAuthzServer) send(t *testing.T, method, path, tok string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.baseURL+path, body)
	require.NoError(t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("X-Identity-Token", tok)
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	return resp
}

// deny makes the PDP deny question from now on.
func (s *externalAuthzServer) deny(question string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.allowed, question)
}

// questions returns the questions that the PDP got, in order.
func (s *externalAuthzServer) questions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func TestServerExternalAuthzGatesSurfaces(t *testing.T) {
	s := startExternalAuthzServer(t, func(setup *ServerConfig) {
		setup.Config.Server.SSE.HeartbeatInterval = 50 * time.Millisecond
	}, "alice server.read server:dagu", "carol stream.read namespace:default", "carol mcp.use server:dagu")
	ctx, baseURL := t.Context(), s.baseURL
	token := func(sub string) string { return s.token(t, sub) }
	send := func(method, path, tok string) *http.Response { return s.send(t, method, path, tok, nil) }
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

	// The right to use MCP does not include that to set up or test an identity.
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0.0.0"}, nil).Connect(ctx,
		&mcpsdk.StreamableClientTransport{
			Endpoint: baseURL + "/mcp", DisableStandaloneSSE: true,
			HTTPClient: &http.Client{Transport: identityTokenTransport(token("carol"))},
		}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	for _, action := range []string{"setup_identity", "test_identity"} {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{
			Name: "dagu_execute", Arguments: map[string]any{"action": action, "name": "etl"},
		})
		require.NoError(t, err)
		output, _ := result.StructuredContent.(map[string]any)
		assert.Equal(t, "unauthorized", output["code"], "%s: %v", action, output)
	}

	// An open stream is asked again at each heartbeat and closes once the
	// policy no longer allows it.
	stream := send(http.MethodGet, "/api/v1/events/stream", token("carol"))
	defer func() { _ = stream.Body.Close() }()
	require.Equal(t, http.StatusOK, stream.StatusCode)
	s.deny("carol stream.read namespace:default")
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

// identityTokenTransport sends its value as the identity token of each request.
type identityTokenTransport string

func (token identityTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Identity-Token", string(token))
	return http.DefaultTransport.RoundTrip(req)
}

func TestServerExternalAuthzFailsAtStart(t *testing.T) {
	cfg := externalAuthzServerConfig(filepath.Join(t.TempDir(), "missing.pem"), "http://127.0.0.1:1")
	_, err := NewServer(namespaceSetup(t, context.Background(), cfg, Stores{}))
	require.ErrorContains(t, err, "auth.external.token.public_keys_file")
}

// With external authorization, the notices of every namespace need
// stream.read on the server: a grant on the stream's namespace gives the
// notices of that namespace alone. The PDP is asked when a stream subscribes
// to the topic, as it opens or later, and never when the topic reads again.
func TestServerExternalAuthzNoticesOfEveryNamespace(t *testing.T) {
	t.Parallel()
	var billing namespace.Namespace
	s := startExternalAuthzServer(t, withRunNotices(t, &billing),
		"carol stream.read namespace:default",
		"dave stream.read namespace:default", "dave stream.read server:dagu")

	carol := s.openStream(t, "carol", "dagrunnotices:allnamespaces", "dagrunnotices:all")
	control := streamControl(t, carol)
	assert.Equal(t, []string{"dagrunnotices:all"}, control.Subscribed)
	require.Len(t, control.Errors, 1)
	assert.Equal(t, "dagrunnotices:allnamespaces", control.Errors[0].Topic)
	assert.Equal(t, "unauthorized", control.Errors[0].Code)

	body, err := json.Marshal(sse.TopicMutationRequest{SessionID: control.SessionID, Add: []string{"dagrunnotices:allnamespaces"}})
	require.NoError(t, err)
	resp := s.send(t, http.MethodPost, "/api/v1/events/stream/topics?namespace=default", s.token(t, "carol"), bytes.NewReader(body))
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	var mutation sse.TopicMutationResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&mutation))
	assert.Equal(t, []string{"dagrunnotices:all"}, mutation.Subscribed)
	require.Len(t, mutation.Errors, 1)
	assert.Equal(t, "unauthorized", mutation.Errors[0].Code)

	dave := s.openStream(t, "dave", "dagrunnotices:allnamespaces")
	assert.Equal(t, []string{"dagrunnotices:allnamespaces"}, streamControl(t, dave).Subscribed)
	nextFrame(t, dave, tellsOfRun(t, "dagrunnotices:allnamespaces", ""))

	// Each change reads the topics again.
	s.changeRun(t, billing, "billed")
	nextFrame(t, dave, tellsOfRun(t, "dagrunnotices:allnamespaces", "billed"))
	s.changeRun(t, namespace.Namespace{Name: namespace.DefaultName}, "cleaned")
	nextFrame(t, dave, tellsOfRun(t, "dagrunnotices:allnamespaces", "cleaned"))
	cleaned := tellsOfRun(t, "dagrunnotices:all", "cleaned")
	nextFrame(t, carol, func(frame streamFrame) bool {
		assert.NotContains(t, frame.data, "billed", "a notice of another namespace reached a stream without the grant")
		return cleaned(frame)
	})

	assert.Equal(t, []string{
		"carol stream.read namespace:default",
		"carol stream.read server:dagu",
		"carol stream.read namespace:default",
		"carol stream.read server:dagu",
		"dave stream.read namespace:default",
		"dave stream.read server:dagu",
	}, s.questions())
}

// The notices of every namespace are asked about again at each heartbeat:
// once the PDP takes stream.read on the server away, the topic ends with the
// code unauthorized, and the stream and its other topics go on.
func TestServerExternalAuthzNoticesOfEveryNamespaceEnd(t *testing.T) {
	t.Parallel()
	var billing namespace.Namespace
	s := startExternalAuthzServer(t, func(setup *ServerConfig) {
		withRunNotices(t, &billing)(setup)
		setup.Config.Server.SSE.HeartbeatInterval = 50 * time.Millisecond
	}, "dave stream.read namespace:default", "dave stream.read server:dagu")

	dave := s.openStream(t, "dave", "dagrunnotices:allnamespaces", "dagrunnotices:all")
	assert.Equal(t, []string{"dagrunnotices:all", "dagrunnotices:allnamespaces"}, streamControl(t, dave).Subscribed)
	s.changeRun(t, billing, "billed")
	nextFrame(t, dave, tellsOfRun(t, "dagrunnotices:allnamespaces", "billed"))

	s.deny("dave stream.read server:dagu")
	frame := nextFrame(t, dave, func(frame streamFrame) bool { return frame.event == "topic_error" })
	var ended sse.TopicMutationError
	require.NoError(t, json.Unmarshal([]byte(frame.data), &ended))
	assert.Equal(t, "dagrunnotices:allnamespaces", ended.Topic)
	assert.Equal(t, "unauthorized", ended.Code)
	assert.Equal(t, "the notices of every namespace need stream.read on the server: the external authorization policy denies it", ended.Message)

	s.changeRun(t, billing, "billed again")
	s.changeRun(t, namespace.Namespace{Name: namespace.DefaultName}, "cleaned")
	cleaned := tellsOfRun(t, "dagrunnotices:all", "cleaned")
	nextFrame(t, dave, func(frame streamFrame) bool {
		assert.NotContains(t, frame.data, "billed again", "the notices of every namespace went on after the grant ended")
		return cleaned(frame)
	})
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
		defaults := setup.NamespaceStores.Default()
		setup.DAGRunRepository, setup.ProcRepository, setup.QueueStore = defaults.DAGRunRepository, defaults.ProcRepository, defaults.QueueStore
		fillSharedQueue(t, setup.Config, "", "own", defaults.DAGRunRepository)
		fillSharedQueue(t, setup.Config, billing.ID, "other", stores.DAGRunRepository)
	}), "carol queues.read namespace:default", "carol stream.read namespace:default")
	tok := s.token(t, "carol")
	// read decodes the JSON that carol gets from path into out, and checks
	// that it tells nothing of billing's runs.
	read := func(path string, out any) {
		t.Helper()
		resp := s.send(t, http.MethodGet, path, tok, nil)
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
// answers 404 without naming the namespaces that have one, whether it
// addresses the default namespace or another: the policy was asked about the
// addressed namespace alone. MCP, whose mcp.use the policy allows on the
// server, still names them.
func TestServerExternalAuthzMissingDAG(t *testing.T) {
	t.Parallel()
	var billing namespace.Namespace
	s := startExternalAuthzServer(t, withBilling(t, &billing, func(setup *ServerConfig, stores *persisfile.NamespaceStores) {
		defaults := setup.NamespaceStores.Default()
		setup.DAGRepository = defaults.DAGRepository
		addDAG(t, stores, "etl")
		addDAG(t, defaults, "cleanup")
	}), "carol workflows.read workflow:default/etl", "carol workflows.read workflow:billing/cleanup", "carol mcp.use server:dagu")
	tok := s.token(t, "carol")
	// assertMissing checks that carol's read of path answers 404 with message
	// and no details.
	assertMissing := func(path, message string) {
		t.Helper()
		resp := s.send(t, http.MethodGet, path, tok, nil)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusNotFound, resp.StatusCode, path)
		var notFound openapiv1.Error
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&notFound))
		assert.Equal(t, message, notFound.Message, path)
		assert.Nil(t, notFound.Details, path)
	}

	assertMissing("/api/v1/dags/etl?namespace=default", "DAG etl not found in namespace default")
	assertMissing("/api/v1/dags/cleanup?namespace=billing", "DAG cleanup not found in namespace billing")
	restQuestions := []string{"carol workflows.read workflow:default/etl", "carol workflows.read workflow:billing/cleanup"}
	assert.Equal(t, restQuestions, s.questions())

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
	for _, question := range s.questions()[len(restQuestions):] {
		assert.Equal(t, "carol mcp.use server:dagu", question)
	}
}

// With external authorization, a files request for a file that is a DAG
// asks about that DAG as the requests of DAGs do, beside its namespace, and
// so does a request that makes a new DAG file. A script asks about the
// namespace alone.
func TestServerExternalAuthzFilesOfDAG(t *testing.T) {
	t.Parallel()
	const spec = "steps:\n  - run: echo hi\n"
	s := startExternalAuthzServer(t, func(setup *ServerConfig) {
		setup.Config.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
		defaults := setup.NamespaceStores.Default()
		setup.DAGRepository = defaults.DAGRepository
		addDAG(t, defaults, "etl")
	}, "alice workflows.write namespace:default", "alice workflows.write workflow:default/report")
	tok := s.token(t, "alice")
	hash := sha256.Sum256([]byte(spec))
	etlHash := hex.EncodeToString(hash[:])
	status := func(method, path, body string) int {
		t.Helper()
		resp := s.send(t, method, "/api/v1/files/content?"+path, tok, strings.NewReader(body))
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "path=etl.yaml", ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodPut, "path=etl.yaml", `{"content":"steps: []","hash":"`+etlHash+`"}`))
	assert.Equal(t, http.StatusForbidden, status(http.MethodDelete, "path=etl.yaml&hash="+etlHash, ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodPut, "path=new.yaml", `{"content":"steps:\n  - run: echo new\n"}`))
	assert.Equal(t, http.StatusOK, status(http.MethodPut, "path=report.yaml", `{"content":"steps:\n  - run: echo report\n"}`))
	assert.Equal(t, http.StatusOK, status(http.MethodPut, "path=load.sh", `{"content":"echo load"}`))

	namespaceQuestion := "alice workflows.write namespace:default"
	assert.Equal(t, []string{
		namespaceQuestion, "alice workflows.write workflow:default/etl",
		namespaceQuestion, "alice workflows.write workflow:default/etl",
		namespaceQuestion, "alice workflows.write workflow:default/etl",
		namespaceQuestion, "alice workflows.write workflow:default/new",
		namespaceQuestion, "alice workflows.write workflow:default/report",
		namespaceQuestion,
	}, s.questions())
	data, err := os.ReadFile(filepath.Join(s.srv.config.Paths.DAGsDir, "etl.yaml"))
	require.NoError(t, err)
	assert.Equal(t, spec, string(data))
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

// withRunNotices gives a server what the notices of runs read, the run
// events and the default namespace's DAGs, and a namespace billing beside
// the default one.
func withRunNotices(t *testing.T, billing *namespace.Namespace) func(*ServerConfig) {
	return withBilling(t, billing, func(setup *ServerConfig, _ *persisfile.NamespaceStores) {
		events, err := fileeventstore.New(filepath.Join(t.TempDir(), "events"))
		require.NoError(t, err)
		setup.Stores.Event = eventstore.New(events)
		setup.DAGRepository = setup.NamespaceStores.Default().DAGRepository
	})
}

// fillSharedQueue puts two runs of the DAG etl of the namespace with the ID
// id, "" for the default one, in the queue shared, recording them in runs:
// <prefix>-running holds a slot, and <prefix>-queued waits.
func fillSharedQueue(t *testing.T, cfg *config.Config, id, prefix string, runs *persis.DAGRunRepository) {
	t.Helper()
	ctx := t.Context()
	running := ir.DAGRunRef{Name: "etl", ID: prefix + "-running"}
	queued := ir.DAGRunRef{Name: "etl", ID: prefix + "-queued"}
	addRun(t, runs, running.Name, running.ID, ir.Queued)
	addRun(t, runs, queued.Name, queued.ID, ir.Queued)
	shared := persisfile.NewServerStores(cfg).QueueStore
	require.NoError(t, shared.ForNamespace(id, nil, []string{sharedQueue}).Enqueue(ctx, sharedQueue, queue.QueuePriorityLow, queued))
	_, err := shared.Admit(ctx, sharedQueue, queue.AdmittedRun{NamespaceID: id, DAGRun: running})
	require.NoError(t, err)
}

// changeRun tells the API of ns that the run runID of its DAG etl
// succeeded, as the run events of ns would, and wakes the topics of the
// notices that the change reaches.
func (s *externalAuthzServer) changeRun(t *testing.T, ns namespace.Namespace, runID string) {
	t.Helper()
	target, ok := s.srv.namespaceAPIs.get(ns)
	require.True(t, ok, "the stores of namespace %q are not open", ns.Name)
	scope, ok := s.srv.topicScope(target)
	require.True(t, ok)
	target.DAGRunsChanged([]*eventstore.DAGRunStatusSnapshot{{Name: "etl", DAGFile: "etl", DAGRunID: runID, Status: ir.Succeeded}})
	s.srv.sseMultiplexer.WakeTopicType(scope, sse.TopicTypeDAGRunNotices)
	s.srv.sseMultiplexer.WakeTopicType(sse.EveryNamespaceScope, sse.TopicTypeDAGRunNotices)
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

// tellsOfRun matches a message of topic whose notices tell of the run
// runID, or any message of topic when runID is empty.
func tellsOfRun(t *testing.T, topic, runID string) func(streamFrame) bool {
	return func(frame streamFrame) bool {
		if frame.event != "message" {
			return false
		}
		var message struct {
			Topic   string                  `json:"topic"`
			Payload openapiv1.DAGRunNotices `json:"payload"`
		}
		require.NoError(t, json.Unmarshal([]byte(frame.data), &message))
		return message.Topic == topic && (runID == "" || slices.ContainsFunc(message.Payload.Changes, func(change openapiv1.DAGRunNotice) bool {
			return change.Run.DagRunId == runID
		}))
	}
}
