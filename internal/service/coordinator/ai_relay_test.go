// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v3/internal/aigateway"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/broker"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	runtestutil "github.com/dagucloud/dagu/v3/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

const (
	relayKey = "sk-ant-relay-key-0123456789"
	// engRelayKey is the key of the model connections of namespace eng.
	engRelayKey = "sk-ant-eng-relay-key-0123456789"
	// relayCertificateHeader names, in a test call, the worker certificate
	// that the test server puts on the call.
	relayCertificateHeader = "x-test-worker-certificate"
)

// relayRun is an attempt that worker-1 runs of chat-dag in the default
// namespace, served by a coordinator over gRPC. Its step ask, and the step
// ask of its local DAG child, use the model connection anthropic-main,
// whose provider is fake; namespace eng has a connection of that name with
// a key of its own. Its step plain uses no connection, its step other
// uses the model connection elsewhere of namespace eng, and its step oauth
// uses work, an OAuth2 connection. Its harness.run steps use anthropic-main and
// openai-team, which serves openai-chat and openai-responses at the same
// provider: review with claude, and pi in its fallback; draft with opencode;
// and code with codex. Its local DAG handlers has a claude step onExit and
// an exit handler, also named onExit, of claude too, both on mixed, which
// serves anthropic-messages and openai-chat. The attempt was dispatched with
// the claim token claim-1 and accepted with the worker certificate cert-a.
type relayRun struct {
	handler  *coordinator.Handler
	relays   coordinator.ModelRelayClient
	provider *fakeProvider
	leases   dispatch.DAGRunLeaseStore
	attempt  dagrun.Attempt
	run      coordinator.WorkerAttempt
	// addr is the address of the coordinator.
	addr string
	// log holds what the coordinator logs for a stream.
	log *lockedBuffer
}

// relayOptions change the run of a test.
type relayOptions struct {
	limits aigateway.Limits
	// namespace puts the attempt, and the DAGs that the coordinator fetches,
	// in the stores of the runs that it addresses: those of namespace eng
	// for a scope with an ID, else those of the default namespace's library
	// DAGs. The default namespace's own runs then hold an ended attempt of
	// the same IDs, and the handler has no DAG repository of its own.
	namespace      dispatch.NamespaceScope
	runStatus      ir.Status
	stepStatus     ir.NodeStatus
	connectionsOff bool
	leaseStore     func(dispatch.DAGRunLeaseStore) dispatch.DAGRunLeaseStore
	recheck        time.Duration
	openTimeout    time.Duration
	answer         http.HandlerFunc
	// agent makes the DAG an agent DAG, whose agent may run a step again.
	agent bool
	// refuseLocalURLs keeps the refusal of a base URL on the coordinator's
	// host, where the fake provider listens.
	refuseLocalURLs bool
	// inherited adds the step inherit, of codex with no connection of its
	// own, and the step fetch, which runs fetched-child of the DAG
	// repository, whose step review, of claude, names no connection either
	// and whose llm.connection is anthropic-main.
	inherited bool
}

// fakeProvider is an Anthropic provider that records the key of each request
// and answers with answer, by default a stream of two events whose text
// echoes the key.
type fakeProvider struct {
	server *httptest.Server
	answer http.HandlerFunc

	mu   sync.Mutex
	keys []string
	// canceled closes when the context of a request ends before its answer.
	canceled chan struct{}
	once     sync.Once
}

func (p *fakeProvider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

func (p *fakeProvider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.keys = append(p.keys, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Api-Key"))
	p.mu.Unlock()
	answer := p.answer
	if answer == nil {
		answer = streamAnswer(nil)
	}
	answer(w, r)
	if r.Context().Err() != nil {
		p.once.Do(func() { close(p.canceled) })
	}
}

// streamAnswer answers two server-sent events whose text echoes the key. The
// second waits until release closes; a nil release does not wait. The
// handler returns early when its request ends.
func streamAnswer(release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"text":"one `+r.Header.Get("X-Api-Key")+`"}`+"\n\n")
		w.(http.Flusher).Flush()
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, `data: {"text":"two"}`+"\n\n")
	}
}

// relayTestLimits are the limits of Spec 094 with short timeouts.
func relayTestLimits() aigateway.Limits {
	return aigateway.Limits{
		MaxRequestBytes: 16 << 20, MaxResponseBytes: 256 << 20, MaxHeaderBytes: 32 << 10,
		MaxStreamsPerRun: 8, MaxStreams: 128, ConnectTimeout: 2 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, TotalTimeout: time.Minute,
	}
}

func newRelayRun(t *testing.T, opts relayOptions) *relayRun {
	t.Helper()
	ctx := context.Background()
	provider := &fakeProvider{answer: opts.answer, canceled: make(chan struct{})}
	provider.server = httptest.NewServer(http.HandlerFunc(provider.serve))
	t.Cleanup(provider.server.Close)

	dataDir := t.TempDir()
	_, err := namespaceregistry.New(dataDir).Create(ctx, namespace.CreateInput{Name: "eng"})
	require.NoError(t, err)
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}})
	conns, err := stores.ConnectionStore()
	require.NoError(t, err)
	anthropic := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: provider.server.URL, Auth: connection.AuthXAPIKey},
	}
	openAI := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIChat:      {BaseURL: provider.server.URL, Auth: connection.AuthXAPIKey},
		connection.ProtocolOpenAIResponses: {BaseURL: provider.server.URL, Auth: connection.AuthXAPIKey},
	}
	for key, endpoints := range map[connection.Key]map[connection.Protocol]connection.ModelEndpoint{
		{Namespace: namespace.DefaultName, Name: "anthropic-main"}: anthropic,
		{Namespace: "eng", Name: "anthropic-main"}:                 anthropic,
		{Namespace: "eng", Name: "elsewhere"}:                      anthropic,
		{Namespace: namespace.DefaultName, Name: "openai-team"}:    openAI,
		{Namespace: namespace.DefaultName, Name: "mixed"}: {
			connection.ProtocolAnthropicMessages: anthropic[connection.ProtocolAnthropicMessages],
			connection.ProtocolOpenAIChat:        openAI[connection.ProtocolOpenAIChat],
		},
	} {
		conn, err := conns.Create(ctx, &connection.Connection{
			Namespace: key.Namespace, Name: key.Name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
			Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
		})
		require.NoError(t, err)
		modelKey := relayKey
		if key.Namespace == "eng" {
			modelKey = engRelayKey
		}
		_, err = conns.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			st.Status = connection.TokenStatusConnected
			st.ModelCredential = &connection.ModelCredential{Key: modelKey, Endpoints: endpoints}
			return nil
		})
		require.NoError(t, err)
	}
	app, err := conns.CreateApp(ctx, &connection.App{
		Name: "Example", Provider: connection.ProviderOAuth2, Kind: connection.AppKindBYO,
		ClientID: "client", ClientSecret: "secret", ClientType: connection.ClientTypeWeb,
		Endpoints: &connection.Endpoints{Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	_, err = conns.Create(ctx, &connection.Connection{
		Namespace: namespace.DefaultName, Name: "work", Provider: connection.ProviderOAuth2, App: app.ID,
		Grant: connection.GrantAuthorizationCode, BoundHosts: []string{"api.example.com"},
	})
	require.NoError(t, err)
	keys, err := broker.New(broker.Config{Store: conns, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)

	chat := func(name, conn string) ir.Step {
		return ir.Step{Name: name, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}, LLM: &ir.LLMConfig{Connection: conn, Model: "claude-sonnet-4-6"}}
	}
	harness := func(name string, config map[string]any) ir.Step {
		return ir.Step{Name: name, ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: config}}
	}
	dag := &ir.DAG{
		Name: "chat-dag",
		LLM:  &ir.LLMConfig{Connection: "openai-team", Model: "gpt-5"},
		// The load declares the connection of each attempt of a CLI with an
		// adapter.
		Connections: []ir.ConnectionRef{
			{Name: "anthropic-main", Consumers: []string{connection.ChatCompletion.Name, "claude"}},
			{Name: "openai-team", Consumers: []string{"pi", "opencode", "codex"}},
		},
		Steps: []ir.Step{
			chat("ask", "anthropic-main"), chat("plain", ""), chat("other", "elsewhere"), chat("oauth", "work"),
			harness("review", map[string]any{
				"provider": "claude", "connection": "anthropic-main", "model": "claude-sonnet-4-6",
				"fallback": []any{map[string]any{"provider": "pi", "connection": "openai-team", "model": "gpt-5"}},
			}),
			harness("draft", map[string]any{"provider": "opencode", "connection": "openai-team", "model": "gpt-5"}),
			harness("code", map[string]any{"provider": "codex", "connection": "openai-team", "model": "gpt-5"}),
		},
		LocalDAGs: map[string]*ir.DAG{
			"child": {Name: "child", Steps: []ir.Step{chat("ask", "anthropic-main")}},
			"handlers": {
				Name:        "handlers",
				LLM:         &ir.LLMConfig{Connection: "mixed", Model: "claude-sonnet-4-6"},
				Connections: []ir.ConnectionRef{{Name: "mixed", Consumers: []string{"claude"}}},
				Steps:       []ir.Step{harness("onExit", map[string]any{"provider": "claude", "connection": "mixed"})},
				HandlerOn:   ir.HandlerOn{Exit: new(harness("onExit", map[string]any{"provider": "claude", "connection": "mixed"}))},
			},
		},
	}
	if opts.agent {
		dag.Type = ir.TypeAgent
	}
	var dagRepository *persis.DAGRepository
	if opts.inherited {
		// The load declares llm.connection for each CLI that can take it,
		// whatever the policy of the process.
		dag.InheritedConnections = []ir.ConnectionRef{{Name: "openai-team", Consumers: []string{"codex"}}}
		dag.Steps = append(dag.Steps,
			harness("inherit", map[string]any{"provider": "codex"}),
			ir.Step{Name: "fetch", SubDAG: &ir.SubDAG{Name: "fetched-child"}})
		dagRepository = runtestutil.NewFileDAGRepository(filepath.Join(t.TempDir(), "dags"))
		require.NoError(t, dagRepository.Create(ctx, "fetched-child", []byte(`
name: fetched-child
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - name: review
    action: harness.run
    with: {provider: claude, prompt: Review.}
`)))
	}
	now := time.Now().UTC()
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	runStatus, stepStatus := ir.Running, ir.NodeRunning
	if opts.runStatus != ir.NotStarted {
		runStatus = opts.runStatus
	}
	if opts.stepStatus != ir.NodeNotStarted {
		stepStatus = opts.stepStatus
	}
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: runStatus,
		Nodes: []*ir.Node{{Step: dag.Steps[0], Status: stepStatus}},
	}))
	var leases dispatch.DAGRunLeaseStore = store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun:     ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:       ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", CertificateID: "cert-a", Namespace: opts.namespace,
		ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	handlerLeases := leases
	if opts.leaseStore != nil {
		handlerLeases = opts.leaseStore(leases)
	}

	limits := opts.limits
	if limits == (aigateway.Limits{}) {
		limits = relayTestLimits()
	}
	gateway, err := aigateway.New(aigateway.Config{Keys: keys, Limits: limits})
	require.NoError(t, err)
	files, err := coordinator.WritePeerInit(filepath.Join(t.TempDir(), "peer"))
	require.NoError(t, err)
	ca, err := coordinator.LoadPeerCA(files[0], files[1])
	require.NoError(t, err)
	pair, err := tls.LoadX509KeyPair(files[0], files[1])
	require.NoError(t, err)
	cfg := coordinator.HandlerConfig{
		ConnectionStore:     conns,
		ConnectionTokens:    keys,
		ConnectionsEnabled:  !opts.connectionsOff,
		ModelGateway:        gateway,
		DAGRepository:       dagRepository,
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    handlerLeases,
		StaleLeaseThreshold: time.Minute,
		PeerCA:              ca,
	}
	if opts.namespace != (dispatch.NamespaceScope{}) {
		name := namespace.DefaultName
		if opts.namespace.ID != "" {
			name = "eng"
		}
		cfg.Namespaces = oneNamespace{scope: opts.namespace, stores: &coordinator.NamespaceStores{
			Name: name, DAGRunRepository: repo, DAGRepository: dagRepository,
		}}
		cfg.DAGRepository = nil
		cfg.DAGRunRepository = runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
		ended, err := cfg.DAGRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: attempt.ID()})
		require.NoError(t, err)
		require.NoError(t, ended.Open(ctx))
		require.NoError(t, ended.Write(ctx, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: "run-1", AttemptID: ended.ID(), AttemptKey: attemptKey, Status: ir.Succeeded,
		}))
		require.NoError(t, ended.Close(ctx))
	}
	handler := coordinator.NewHandler(cfg)
	if opts.recheck > 0 {
		coordinator.SetRelayRecheckIntervalForTest(handler, opts.recheck)
	}
	if opts.openTimeout > 0 {
		coordinator.SetRelayOpenTimeoutForTest(handler, opts.openTimeout)
	}
	if !opts.refuseLocalURLs {
		coordinator.AllowRelayLocalURLsForTest(handler)
	}

	log := &lockedBuffer{}
	server, addr := startMockServer(t, handler,
		grpc.ChainStreamInterceptor(loggerInterceptor(log), certificateInterceptor(pair.Leaf)))
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	member := serviceregistry.HostInfo{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{member}}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	return &relayRun{
		handler: handler, relays: client.(coordinator.ModelRelayClient), provider: provider, leases: leases, attempt: attempt,
		run:  coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: attemptKey, AttemptID: attempt.ID()},
		addr: addr, log: log,
	}
}

// loggerInterceptor makes the logger of a call write to w.
func loggerInterceptor(w io.Writer) grpc.StreamServerInterceptor {
	log := logger.NewLogger(logger.WithWriter(w), logger.WithFormat("text"), logger.WithQuiet())
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return handler(srv, &contextStream{ServerStream: ss, ctx: logger.WithLogger(ss.Context(), log)})
	}
}

// certificateInterceptor puts on a call the worker certificate that its
// relayCertificateHeader names, issued by the peer CA whose certificate is
// caCert.
func certificateInterceptor(caCert *x509.Certificate) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		md, _ := metadata.FromIncomingContext(ss.Context())
		if ids := md.Get(relayCertificateHeader); len(ids) > 0 {
			leaf := &x509.Certificate{Subject: pkix.Name{CommonName: ids[0]}, NotAfter: time.Now().Add(time.Hour)}
			ctx := peer.NewContext(ss.Context(), &peer.Peer{AuthInfo: credentials.TLSInfo{
				State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, caCert}}},
			}})
			ss = &contextStream{ServerStream: ss, ctx: ctx}
		}
		return handler(srv, ss)
	}
}

type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *contextStream) Context() context.Context { return s.ctx }

// relayCall is what a worker's request names. Its zero value, from
// relayRun.call, is a request of the step ask with the claim token.
type relayCall struct {
	run         coordinator.WorkerAttempt
	claimToken  string
	certificate string
	dag         string
	step        string
	connection  string
	protocol    connection.Protocol
	// path is the path of the request, an operation of protocol.
	path   string
	header http.Header
	body   string
}

func (r *relayRun) call() relayCall {
	return relayCall{
		run: r.run, claimToken: "claim-1", dag: "chat-dag", step: "ask", connection: "anthropic-main",
		protocol: connection.ProtocolAnthropicMessages, path: "/v1/messages", header: http.Header{"X-Api-Key": {"placeholder"}},
		body: `{"model":"claude-sonnet-4-6","messages":[]}`,
	}
}

// opener opens the relay streams of a worker that carries a certificate,
// and keeps every message that the coordinator sends.
type opener struct {
	client      coordinator.ModelRelayClient
	certificate string
	received    *bytes.Buffer
	mu          *sync.Mutex
}

func (o opener) RelayModelRequest(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
	if o.certificate != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, relayCertificateHeader, o.certificate)
	}
	stream, err := o.client.RelayModelRequest(ctx, owner)
	if err != nil {
		return nil, err
	}
	return &recordingStream{CoordinatorService_RelayModelRequestClient: stream, o: o}, nil
}

type recordingStream struct {
	coordinatorv1.CoordinatorService_RelayModelRequestClient
	o opener
}

func (s *recordingStream) Recv() (*coordinatorv1.RelayServerMessage, error) {
	msg, err := s.CoordinatorService_RelayModelRequestClient.Recv()
	if msg != nil {
		data, _ := proto.Marshal(msg)
		s.o.mu.Lock()
		s.o.received.Write(data)
		s.o.mu.Unlock()
	}
	return msg, err
}

// relayClient is a worker's chat client of one call, and what it received.
type relayClient struct {
	transport *aigateway.Transport
	http      *http.Client
	received  func() string
	stepLog   *bytes.Buffer
}

func (r *relayRun) worker(c relayCall) relayClient {
	o := opener{client: r.relays, certificate: c.certificate, received: &bytes.Buffer{}, mu: &sync.Mutex{}}
	relay := coordinator.NewModelRelay(o, serviceregistry.HostInfo{}, c.run, c.claimToken)
	stepLog := &bytes.Buffer{}
	transport := aigateway.NewTransport(relay, aigateway.Subject{DAGName: c.dag, StepName: c.step},
		&connection.Connection{Name: c.connection}, c.protocol, stepLog)
	return relayClient{
		transport: transport,
		http:      &http.Client{Transport: transport},
		received: func() string {
			o.mu.Lock()
			defer o.mu.Unlock()
			return o.received.String()
		},
		stepLog: stepLog,
	}
}

// post sends the request of c with ctx and returns the answer, whose body
// the caller closes.
func (c relayClient) post(t *testing.T, ctx context.Context, call relayCall) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://model-gateway.invalid"+call.path, strings.NewReader(call.body))
	require.NoError(t, err)
	req.Header = call.header.Clone()
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	require.NoError(t, err)
	return resp
}

// A worker's request reaches the provider with the connection's key, and its
// answer streams back event by event with the key masked. No message of the
// coordinator carries the key.
func TestModelRelay(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	run := newRelayRun(t, relayOptions{answer: streamAnswer(release)})
	call := run.call()
	client := run.worker(call)

	resp := client.post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	reader := bufio.NewReader(resp.Body)
	first, err := reader.ReadString('\n')
	require.NoError(t, err, "the first event arrives before the provider ends the answer")
	assert.Equal(t, `data: {"text":"one `+strings.Repeat("*", len(relayKey))+`"}`+"\n", first)
	close(release)
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "\n"+`data: {"text":"two"}`+"\n\n", string(rest))
	require.NoError(t, client.transport.Failure())

	assert.Equal(t, []string{"POST /v1/messages " + relayKey}, run.provider.requests())
	assert.NotContains(t, client.received(), relayKey)
	assert.Empty(t, client.stepLog.String())
}

// A child DAG that the attempt's DAG names, which the worker runs in its own
// process, uses the attempt's lease and claim token, and its step passes the
// identity checks.
func TestModelRelayChild(t *testing.T) {
	t.Parallel()
	run := newRelayRun(t, relayOptions{})
	call := run.call()
	call.dag = "child"
	resp := run.worker(call).post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Len(t, run.provider.requests(), 1)
}

// A run of another namespace, or of a library DAG, uses the connection of
// the step's name in the namespace that its lease names, which started the
// run. Its attempt and the DAGs that it reaches are read there too: the
// default namespace's own runs hold an ended attempt of the same IDs, which
// the checks would refuse.
func TestModelRelayNamespace(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		scope   dispatch.NamespaceScope
		key     string
		project string
	}{
		"namespace":                      {scope: dispatch.NamespaceScope{ID: "eng-id"}, key: engRelayKey, project: "eng"},
		"library DAG of the namespace":   {scope: dispatch.NamespaceScope{ID: "eng-id", Library: true}, key: engRelayKey, project: "eng"},
		"library DAG of the default one": {scope: dispatch.NamespaceScope{Library: true}, key: relayKey, project: namespace.DefaultName},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, relayOptions{namespace: tt.scope, inherited: true})
			own, child, fetched := run.call(), run.call(), run.call()
			child.dag = "child"
			fetched.dag, fetched.step = "fetched-child", "review"
			for _, call := range []relayCall{own, child, fetched} {
				resp := run.worker(call).post(t, t.Context(), call)
				_ = resp.Body.Close()
				assert.Equal(t, http.StatusOK, resp.StatusCode, call.dag)
			}

			want := "POST /v1/messages " + tt.key
			assert.Equal(t, []string{want, want, want}, run.provider.requests())
			assert.Contains(t, run.log.String(), "project="+tt.project)
		})
	}
}

// Each identity check of Spec 094 passes a worker that proves the attempt,
// and refuses each other request with its reason before the provider gets
// it.
func TestModelRelayIdentity(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		opts    relayOptions
		change  func(*relayCall)
		reason  aigateway.Reason // empty passes
		message string
	}{
		"claim token": {},
		"worker certificate": {
			change: func(c *relayCall) { c.claimToken, c.certificate = "", "cert-a" },
		},
		"no proof": {
			change:  func(c *relayCall) { c.claimToken = "" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "must send the attempt's claim token",
		},
		"wrong claim token": {
			change:  func(c *relayCall) { c.claimToken = "claim-2" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"certificate of another worker": {
			change:  func(c *relayCall) { c.claimToken, c.certificate = "", "cert-b" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"no lease": {
			change:  func(c *relayCall) { c.run.AttemptKey = "chat-dag:run-9" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"lease of another attempt": {
			change:  func(c *relayCall) { c.run.AttemptID = "attempt-2" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"dispatched to another worker": {
			change:  func(c *relayCall) { c.run.WorkerID = "worker-2" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"ended attempt": {
			opts:    relayOptions{runStatus: ir.Succeeded},
			reason:  aigateway.ReasonConnectionForbidden,
			message: "the attempt has the final status",
		},
		"ended step": {
			opts:    relayOptions{stepStatus: ir.NodeSucceeded},
			reason:  aigateway.ReasonConnectionForbidden,
			message: `the step "ask" has the final status`,
		},
		// The default namespace's connection is no fallback for a run of
		// another namespace.
		"connection of the default namespace": {
			opts:    relayOptions{namespace: dispatch.NamespaceScope{ID: "eng-id"}},
			change:  func(c *relayCall) { c.dag, c.step, c.connection = "handlers", "onExit", "mixed" },
			reason:  aigateway.ReasonConnectionUnknown,
			message: `connection "mixed" does not resolve in the run's namespace`,
		},
		"connections off": {
			opts:    relayOptions{connectionsOff: true},
			reason:  aigateway.ReasonConnectionForbidden,
			message: "connections are not enabled on the coordinator",
		},
		"DAG outside the run": {
			change:  func(c *relayCall) { c.dag = "stranger" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: `DAG "stranger" is not the DAG of the attempt`,
		},
		"unknown step": {
			change:  func(c *relayCall) { c.step = "missing" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: `the DAG "chat-dag" has no step "missing"`,
		},
		"step without the connection": {
			change:  func(c *relayCall) { c.step = "plain" },
			reason:  aigateway.ReasonConnectionForbidden,
			message: `the step "plain" does not name the connection "anthropic-main"`,
		},
		"connection of another namespace": {
			change:  func(c *relayCall) { c.step, c.connection = "other", "elsewhere" },
			reason:  aigateway.ReasonConnectionUnknown,
			message: `connection "elsewhere" does not resolve in the run's namespace`,
		},
		"connection that is not a model connection": {
			change:  func(c *relayCall) { c.step, c.connection = "oauth", "work" },
			reason:  aigateway.ReasonConnectionUnknown,
			message: `connection "work" is not a model connection`,
		},
		// The agent of an agent DAG runs an action again before the worker
		// reports the new run, so the status still holds the last one.
		"agent runs an ended step again": {
			opts: relayOptions{agent: true, stepStatus: ir.NodeSucceeded},
		},
		"base URL on the coordinator's host": {
			opts:    relayOptions{refuseLocalURLs: true},
			reason:  aigateway.ReasonConnectionForbidden,
			message: "is local to the host that dials it",
		},
		"protocol mismatch": {
			change:  func(c *relayCall) { c.protocol = connection.ProtocolOpenAIChat },
			reason:  aigateway.ReasonProtocolMismatch,
			message: `the step "ask" does not use connection "anthropic-main" in openai-chat`,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, tt.opts)
			call := run.call()
			if tt.change != nil {
				tt.change(&call)
			}
			client := run.worker(call)
			resp := client.post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()
			if tt.reason == "" {
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Len(t, run.provider.requests(), 1)
				return
			}
			assert.Equal(t, tt.reason.Status(), resp.StatusCode)
			failure := client.transport.Failure()
			require.ErrorIs(t, failure, &aigateway.Failure{Reason: tt.reason})
			assert.Contains(t, failure.Error(), tt.message)
			assert.Contains(t, client.stepLog.String(), "model request POST /v1/messages: "+string(tt.reason))
			assert.Empty(t, run.provider.requests())
		})
	}
}

// A harness.run step passes the checks 5 and 7 with the connection of each
// of its attempts, own or of a fallback entry, in the protocol that the CLI
// of that attempt chooses (Spec 094 "Identity Checks").
func TestModelRelayHarness(t *testing.T) {
	t.Parallel()
	anthropic, openAIChat, responses := connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat, connection.ProtocolOpenAIResponses
	tests := map[string]struct {
		dag, step, connection string
		protocol              connection.Protocol
		reason                aigateway.Reason // empty passes
		message               string
	}{
		"claude": {step: "review", connection: "anthropic-main", protocol: anthropic},
		"claude in a protocol it does not use": {
			step: "review", connection: "anthropic-main", protocol: openAIChat,
			reason: aigateway.ReasonProtocolMismatch, message: `the step "review" does not use connection "anthropic-main" in openai-chat`,
		},
		// pi chooses openai-responses on openai-team, where chat.completion
		// would choose openai-chat.
		"fallback in the protocol of another consumer": {
			step: "review", connection: "openai-team", protocol: openAIChat,
			reason: aigateway.ReasonProtocolMismatch, message: `the step "review" does not use connection "openai-team" in openai-chat`,
		},
		"opencode": {step: "draft", connection: "openai-team", protocol: openAIChat},
		"codex":    {step: "code", connection: "openai-team", protocol: responses},
		"codex in a protocol it does not use": {
			step: "code", connection: "openai-team", protocol: openAIChat,
			reason: aigateway.ReasonProtocolMismatch, message: `the step "code" does not use connection "openai-team" in openai-chat`,
		},
		// The request may come from either step named onExit, so it uses
		// only a protocol that both choose: claude's.
		"steps of one name": {dag: "handlers", step: "onExit", connection: "mixed", protocol: anthropic},
		"steps of one name in a protocol neither takes": {
			dag: "handlers", step: "onExit", connection: "mixed", protocol: openAIChat,
			reason: aigateway.ReasonProtocolMismatch, message: `the step "onExit" does not use connection "mixed" in openai-chat`,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, relayOptions{})
			call := run.call()
			call.step, call.connection, call.protocol = tt.step, tt.connection, tt.protocol
			if tt.dag != "" {
				call.dag = tt.dag
			}
			call.path = map[connection.Protocol]string{
				connection.ProtocolAnthropicMessages: "/v1/messages",
				connection.ProtocolOpenAIChat:        "/chat/completions",
				connection.ProtocolOpenAIResponses:   "/responses",
			}[tt.protocol]
			client := run.worker(call)
			resp := client.post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()
			if tt.reason == "" {
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Equal(t, []string{"POST " + call.path + " " + relayKey}, run.provider.requests())
				return
			}
			assert.Equal(t, tt.reason.Status(), resp.StatusCode)
			failure := client.transport.Failure()
			require.ErrorIs(t, failure, &aigateway.Failure{Reason: tt.reason})
			assert.Contains(t, failure.Error(), tt.message)
			assert.Empty(t, run.provider.requests())
		})
	}
}

// A CLI step that names no connection passes the checks 5 and 7 with
// llm.connection of its DAG, which it takes under ai.require_connections
// of the worker that runs it, also in a child that the coordinator fetches
// and loads with no configuration (Spec 093 "Keys").
func TestModelRelayInheritedConnection(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		dag, step, connection, path string
		protocol                    connection.Protocol
	}{
		"own DAG": {step: "inherit", connection: "openai-team", path: "/responses", protocol: connection.ProtocolOpenAIResponses},
		"fetched child": {
			dag: "fetched-child", step: "review", connection: "anthropic-main", path: "/v1/messages",
			protocol: connection.ProtocolAnthropicMessages,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, relayOptions{inherited: true})
			call := run.call()
			call.step, call.connection, call.protocol, call.path = tt.step, tt.connection, tt.protocol, tt.path
			if tt.dag != "" {
				call.dag = tt.dag
			}
			resp := run.worker(call).post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, []string{"POST " + call.path + " " + relayKey}, run.provider.requests())
		})
	}
}

// The audit line of a refusal has the run ID once the checks 1 to 3 have
// identified the run, and none before that.
func TestModelRelayRefusalAudit(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change    func(*relayCall)
		reason    aigateway.Reason
		runID     bool
		namespace bool
	}{
		"wrong claim token": {
			change: func(c *relayCall) { c.claimToken = "claim-2" },
			reason: aigateway.ReasonConnectionForbidden,
		},
		"unknown step": {
			change: func(c *relayCall) { c.step = "missing" },
			reason: aigateway.ReasonConnectionForbidden, runID: true,
		},
		// The connection has resolved, so the line names its namespace.
		"connection that is not a model connection": {
			change: func(c *relayCall) { c.step, c.connection = "oauth", "work" },
			reason: aigateway.ReasonConnectionUnknown, runID: true, namespace: true,
		},
		"protocol mismatch": {
			change: func(c *relayCall) { c.protocol = connection.ProtocolOpenAIChat },
			reason: aigateway.ReasonProtocolMismatch, runID: true, namespace: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, relayOptions{})
			call := run.call()
			tt.change(&call)
			resp := run.worker(call).post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()

			line := run.log.String()
			require.Contains(t, line, "reason="+string(tt.reason))
			assert.Equal(t, tt.runID, strings.Contains(line, "run_id=run-1"), line)
			assert.Equal(t, tt.namespace, strings.Contains(line, "project="), line)
		})
	}
}

// A stream that sends no open message ends at the open timeout.
func TestModelRelayOpenTimeout(t *testing.T) {
	t.Parallel()
	run := newRelayRun(t, relayOptions{openTimeout: 50 * time.Millisecond})
	conn, err := grpc.NewClient(run.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := coordinatorv1.NewCoordinatorServiceClient(conn).RelayModelRequest(ctx)
	require.NoError(t, err)

	_, err = stream.Recv()
	assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "sent no open message in time")
}

// A lease that ends while the answer streams cancels the call to the
// provider, and the answer ends early with connection_forbidden.
func TestModelRelayLeaseLost(t *testing.T) {
	t.Parallel()
	run := newRelayRun(t, relayOptions{recheck: 20 * time.Millisecond, answer: streamAnswer(make(chan struct{}))})
	call := run.call()
	client := run.worker(call)
	resp := client.post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	reader := bufio.NewReader(resp.Body)
	_, err := reader.ReadString('\n')
	require.NoError(t, err)

	require.NoError(t, run.leases.Delete(context.Background(), run.run.AttemptKey))
	_, err = io.ReadAll(reader)
	require.Error(t, err, "the answer ends early")
	require.ErrorIs(t, client.transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonConnectionForbidden})
	assert.Contains(t, client.transport.Failure().Error(), "the lease of the attempt ended")
	requireClosed(t, run.provider.canceled, "the call to the provider is canceled")
}

// The stream of a run of another namespace stays open while the checks of
// its lease pass, and ends as in the default namespace once the lease ends.
func TestModelRelayNamespaceLeaseLost(t *testing.T) {
	t.Parallel()
	flaky := &flakyLeases{reads: make(chan struct{}, 64)}
	run := newRelayRun(t, relayOptions{
		namespace: dispatch.NamespaceScope{ID: "eng-id"}, recheck: 20 * time.Millisecond,
		leaseStore: flaky.wrap, answer: streamAnswer(make(chan struct{})),
	})
	call := run.call()
	client := run.worker(call)
	resp := client.post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	reader := bufio.NewReader(resp.Body)
	_, err := reader.ReadString('\n')
	require.NoError(t, err)

	// The reads are counted from here on. A check that refused the attempt
	// would end the checks, so three of them show the stream still open.
	flaky.fail(0)
	for range 3 {
		requireClosed(t, flaky.reads, "the lease is checked again")
	}
	require.NoError(t, run.leases.Delete(context.Background(), run.run.AttemptKey))
	_, err = io.ReadAll(reader)
	require.Error(t, err, "the answer ends early")
	require.ErrorIs(t, client.transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonConnectionForbidden})
	assert.Contains(t, client.transport.Failure().Error(), "the lease of the attempt ended")
	requireClosed(t, run.provider.canceled, "the call to the provider is canceled")
}

// One check that finds the lease gone ends each open stream of the attempt,
// not only the stream that ran the check.
func TestModelRelayLeaseLostAttempt(t *testing.T) {
	t.Parallel()
	flaky := &flakyLeases{}
	run := newRelayRun(t, relayOptions{recheck: 20 * time.Millisecond, leaseStore: flaky.wrap, answer: streamAnswer(make(chan struct{}))})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	call := run.call()
	clients := []relayClient{run.worker(call), run.worker(call)}
	readers := make([]*bufio.Reader, len(clients))
	for i, client := range clients {
		resp := client.post(t, ctx, call)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		readers[i] = bufio.NewReader(resp.Body)
		_, err := readers[i].ReadString('\n')
		require.NoError(t, err)
	}

	flaky.loseOnce()
	for i, client := range clients {
		_, err := io.ReadAll(readers[i])
		require.Error(t, err, "the answer ends early")
		require.ErrorIs(t, client.transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonConnectionForbidden})
	}
}

// A check of the lease that fails with a storage error keeps the stream
// open twice in a row, and ends it the third time.
func TestModelRelayLeaseStorageErrors(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		failures int
		cut      bool
	}{
		"two failures":   {failures: 2},
		"three failures": {failures: 3, cut: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			flaky := &flakyLeases{reads: make(chan struct{}, 64)}
			release := make(chan struct{})
			run := newRelayRun(t, relayOptions{recheck: 20 * time.Millisecond, leaseStore: flaky.wrap, answer: streamAnswer(release)})
			call := run.call()
			client := run.worker(call)
			resp := client.post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			reader := bufio.NewReader(resp.Body)
			_, err := reader.ReadString('\n')
			require.NoError(t, err)

			// The storage fails the next checks once the answer has started,
			// then recovers. The answer ends once a check has passed again; a
			// stream that the checks cut never gets there.
			flaky.fail(tt.failures)
			if !tt.cut {
				for range tt.failures + 1 {
					requireClosed(t, flaky.reads, "the lease is checked again")
				}
				close(release)
			}
			_, err = io.ReadAll(reader)
			if !tt.cut {
				require.NoError(t, err)
				require.NoError(t, client.transport.Failure())
				return
			}
			require.Error(t, err)
			require.ErrorIs(t, client.transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonConnectionForbidden})
		})
	}
}

// flakyLeases is a lease store whose next reads fail as a shared file system
// can.
type flakyLeases struct {
	dispatch.DAGRunLeaseStore
	mu       sync.Mutex
	failures int
	counting bool
	lost     bool
	// reads gets one value for each read after fail was called.
	reads chan struct{}
}

// fail makes the next n reads fail.
func (s *flakyLeases) fail(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures, s.counting = n, true
}

// loseOnce makes the next read find no lease.
func (s *flakyLeases) loseOnce() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost = true
}

func (s *flakyLeases) wrap(inner dispatch.DAGRunLeaseStore) dispatch.DAGRunLeaseStore {
	s.DAGRunLeaseStore = inner
	return s
}

func (s *flakyLeases) Get(ctx context.Context, attemptKey string) (*dispatch.DAGRunLease, error) {
	s.mu.Lock()
	failed := s.failures > 0
	if failed {
		s.failures--
	}
	counting, lost := s.counting, s.lost
	s.lost = false
	s.mu.Unlock()
	if lost {
		return nil, dispatch.ErrDAGRunLeaseNotFound
	}
	if counting {
		select {
		case s.reads <- struct{}{}:
		default:
		}
	}
	if failed {
		return nil, errors.New("stale file handle")
	}
	return s.DAGRunLeaseStore.Get(ctx, attemptKey)
}

// A client that closes the answer cancels the call to the provider.
func TestModelRelayClientGone(t *testing.T) {
	t.Parallel()
	run := newRelayRun(t, relayOptions{answer: streamAnswer(make(chan struct{}))})
	call := run.call()
	resp := run.worker(call).post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	requireClosed(t, run.provider.canceled, "the call to the provider is canceled")
}

// The limits of the request, its headers, the answer, and the open streams
// of a run give their reasons.
func TestModelRelayLimits(t *testing.T) {
	t.Parallel()
	limits := func(change func(*aigateway.Limits)) aigateway.Limits {
		l := relayTestLimits()
		change(&l)
		return l
	}
	tests := map[string]struct {
		limits  aigateway.Limits
		answer  http.HandlerFunc
		change  func(*relayCall)
		reason  aigateway.Reason
		message string
		// started is set for an answer that the limit cuts after its head.
		started bool
	}{
		"request body": {
			limits:  limits(func(l *aigateway.Limits) { l.MaxRequestBytes = 1024 }),
			change:  func(c *relayCall) { c.body = `{"model":"m","pad":"` + strings.Repeat("x", 2048) + `"}` },
			reason:  aigateway.ReasonRequestTooLarge,
			message: "more than 1024 bytes",
		},
		"request headers": {
			limits:  limits(func(l *aigateway.Limits) { l.MaxHeaderBytes = 1024 }),
			change:  func(c *relayCall) { c.header.Set("Anthropic-Beta", strings.Repeat("b", 2048)) },
			reason:  aigateway.ReasonRequestTooLarge,
			message: "the request headers have more than 1024 bytes",
		},
		"open message": {
			change:  func(c *relayCall) { c.header.Set("Anthropic-Beta", strings.Repeat("b", 1<<20)) },
			reason:  aigateway.ReasonRequestTooLarge,
			message: "the open message is too large",
		},
		"answer": {
			limits: limits(func(l *aigateway.Limits) { l.MaxResponseBytes = 1024 }),
			answer: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(bytes.Repeat([]byte("a"), 4096))
			},
			reason:  aigateway.ReasonResponseTooLarge,
			message: "the response has more than 1024 bytes",
			started: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newRelayRun(t, relayOptions{limits: tt.limits, answer: tt.answer})
			call := run.call()
			if tt.change != nil {
				tt.change(&call)
			}
			client := run.worker(call)
			resp := client.post(t, t.Context(), call)
			defer func() { _ = resp.Body.Close() }()
			if tt.started {
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				_, err := io.ReadAll(resp.Body)
				require.Error(t, err)
			} else {
				assert.Equal(t, tt.reason.Status(), resp.StatusCode)
				assert.Empty(t, run.provider.requests())
			}
			failure := client.transport.Failure()
			require.ErrorIs(t, failure, &aigateway.Failure{Reason: tt.reason})
			assert.Contains(t, failure.Error(), tt.message)
		})
	}
}

// A run that has as many open streams as max_streams_per_run gets
// too_many_streams for one more.
func TestModelRelayStreamLimit(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	l := relayTestLimits()
	l.MaxStreamsPerRun = 1
	run := newRelayRun(t, relayOptions{limits: l, answer: streamAnswer(release)})
	call := run.call()
	open := run.worker(call).post(t, t.Context(), call)
	defer func() { _ = open.Body.Close() }()
	require.Equal(t, http.StatusOK, open.StatusCode)

	client := run.worker(call)
	resp := client.post(t, t.Context(), call)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.ErrorIs(t, client.transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonTooManyStreams})
	assert.Len(t, run.provider.requests(), 1)
}

func requireClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(msg)
	}
}
