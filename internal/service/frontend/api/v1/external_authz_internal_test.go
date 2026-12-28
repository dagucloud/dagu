// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	generatedapi "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/connect"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v3/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	frontendauth "github.com/dagucloud/dagu/v3/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v3/internal/service/namespaceaccess"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// externalTestPDP allows the questions in allow, written as
// "subject action type:id", with "#<run_id>" appended for a run and
// "+library" for a library workflow, and records every question it
// receives.
type externalTestPDP struct {
	t     *testing.T
	mu    sync.Mutex
	allow map[string]bool
	asked []string
	// down makes the PDP answer every question with 500.
	down bool
}

func (p *externalTestPDP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	down := p.down
	p.mu.Unlock()
	if down {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var req struct {
		Subject struct {
			ID string `json:"id"`
		} `json:"subject"`
		Action struct {
			Name string `json:"name"`
		} `json:"action"`
		Resource struct {
			Type       string         `json:"type"`
			ID         string         `json:"id"`
			Properties map[string]any `json:"properties"`
		} `json:"resource"`
	}
	assert.NoError(p.t, json.NewDecoder(r.Body).Decode(&req))

	question := req.Subject.ID + " " + req.Action.Name + " " + req.Resource.Type + ":" + req.Resource.ID
	if runID, _ := req.Resource.Properties["run_id"].(string); runID != "" {
		question += "#" + runID
	}
	if library, _ := req.Resource.Properties["library"].(bool); library {
		question += "+library"
	}
	p.mu.Lock()
	p.asked = append(p.asked, question)
	decision := p.allow[question]
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"decision": decision})
}

func (p *externalTestPDP) questions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.asked...)
}

type externalTestEnv struct {
	api  *API
	pdp  *externalTestPDP
	priv ed25519.PrivateKey
}

func newExternalTestEnv(t *testing.T, allowed ...string) externalTestEnv {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	keysFile := filepath.Join(t.TempDir(), "keys.pem")
	require.NoError(t, os.WriteFile(keysFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600))

	pdp := &externalTestPDP{t: t, allow: map[string]bool{}}
	for _, a := range allowed {
		pdp.allow[a] = true
	}
	srv := httptest.NewServer(pdp)
	t.Cleanup(srv.Close)

	authz, err := extauthz.New(config.AuthExternal{
		Enabled: true,
		Token: config.ExternalIdentityToken{
			Header: "X-Identity-Token", Issuer: "gw", Audience: "dagu",
			MaxAge: time.Minute, PublicKeysFile: keysFile,
		},
		// The PDP answers at once; the timeout only has to outlast a busy
		// runner, as no test waits for it to pass.
		AuthZEN: config.ExternalAuthZEN{BaseURL: srv.URL, Timeout: 30 * time.Second},
	})
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.Server.Auth.Mode = config.AuthModeNone
	return externalTestEnv{api: &API{config: cfg, externalAuthz: authz}, pdp: pdp, priv: priv}
}

func (e externalTestEnv) token(t *testing.T, sub string) string {
	t.Helper()
	now := time.Now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "gw", "aud": "dagu", "sub": sub,
		"iat": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
	}).SignedString(e.priv)
	require.NoError(t, err)
	return signed
}

// externalRoute is one strict operation mounted for a test.
type externalRoute struct {
	method, pattern, operationID string
	// takesNamespace tells that the operation takes the namespace parameter.
	takesNamespace bool
	// scope, when set, decorates the request context as the namespace
	// dispatch does before the operation runs.
	scope func(context.Context) context.Context
	// request is the decoded request object the operation receives.
	request any
	// derived holds the checks of operations that externalOperations does
	// not list.
	derived map[string][]externalCheck
}

// serve sends one request for target to route as sub, or without a token
// when sub is empty, through the identity middleware and the operation's
// checks as ConfigureRoutes mounts them. It returns the status and whether
// the operation's handler ran.
func (e externalTestEnv) serve(t *testing.T, route externalRoute, target, sub string) (int, bool) {
	t.Helper()
	var called bool
	handler := func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
		called = true
		return nil, nil
	}
	takes := map[string]bool{route.operationID: route.takesNamespace}
	wrapped := e.api.externalAuthorizationMiddleware(takes, route.derived)(handler, route.operationID)

	r := chi.NewRouter()
	r.Use(e.api.externalIdentityMiddleware(frontendauth.PublicPathMatcher(frontendauth.Options{
		PublicPaths:        []string{"/api/v1/health"},
		PublicPathPrefixes: []string{"/api/v1/webhooks/"},
	})))
	r.Method(route.method, route.pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if route.scope != nil {
			ctx = route.scope(ctx)
		}
		if _, err := wrapped(ctx, w, r, route.request); err != nil {
			WriteErrorResponse(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(route.method, target, nil)
	if sub != "" {
		req.Header.Set("X-Identity-Token", e.token(t, sub))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, called
}

func inNamespace(name string) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		return withNamespaceScope(ctx, namespaceaccess.Access{Namespace: namespace.Namespace{Name: name}})
	}
}

var startRoute = externalRoute{
	method: http.MethodPost, pattern: "/api/v1/dags/{fileName}/start", operationID: "ExecuteDAG", takesNamespace: true,
	request: generatedapi.ExecuteDAGRequestObject{Body: &generatedapi.ExecuteDAGJSONRequestBody{}},
}

func TestExternalAuthzStartWorkflow(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.start workflow:default/daily-report")

	code, called := env.serve(t, startRoute, "/api/v1/dags/daily-report/start", "")
	require.Equal(t, http.StatusUnauthorized, code)
	require.False(t, called)
	require.Empty(t, env.pdp.questions(), "the PDP is not asked without a valid token")

	code, called = env.serve(t, startRoute, "/api/v1/dags/daily-report/start", "bob")
	require.Equal(t, http.StatusForbidden, code)
	require.False(t, called)

	code, called = env.serve(t, startRoute, "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusOK, code)
	require.True(t, called)
	require.Equal(t, []string{
		"bob runs.start workflow:default/daily-report",
		"alice runs.start workflow:default/daily-report",
	}, env.pdp.questions())
}

// A PDP that gives no decision denies the request with 503, so that an
// outage is not mistaken for a policy denial.
func TestExternalAuthzPDPDown(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.start workflow:default/daily-report")
	env.pdp.mu.Lock()
	env.pdp.down = true
	env.pdp.mu.Unlock()

	code, called := env.serve(t, startRoute, "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.False(t, called)
}

// A file name with a YAML extension addresses the same workflow, so a rule
// on the name holds for every spelling.
func TestExternalAuthzTrimsYAMLExtension(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.start workflow:default/daily-report")

	for _, target := range []string{"/api/v1/dags/daily-report.yaml/start", "/api/v1/dags/daily-report.yml/start"} {
		code, called := env.serve(t, startRoute, target, "alice")
		require.Equal(t, http.StatusOK, code, target)
		require.True(t, called, target)
	}
}

// The namespace and library scope of a request are part of the workflow
// resource, so a grant in one namespace does not reach a workflow of the
// same name in another namespace or in the library.
func TestExternalAuthzWorkflowNamespace(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.start workflow:analytics/daily-report")

	inAnalytics := startRoute
	inAnalytics.scope = inNamespace("analytics")
	code, _ := env.serve(t, inAnalytics, "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusOK, code)

	inBilling := startRoute
	inBilling.scope = inNamespace("billing")
	code, _ = env.serve(t, inBilling, "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusForbidden, code)

	library := startRoute
	library.scope = func(ctx context.Context) context.Context {
		return context.WithValue(inNamespace("analytics")(ctx), libraryScopeKey{}, true)
	}
	code, _ = env.serve(t, library, "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusForbidden, code)

	require.Equal(t, []string{
		"alice runs.start workflow:analytics/daily-report",
		"alice runs.start workflow:billing/daily-report",
		"alice runs.start workflow:analytics/daily-report+library",
	}, env.pdp.questions())
}

func TestExternalAuthzRunResource(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.stop workflow:default/etl#r-42")
	route := externalRoute{
		method: http.MethodPost, pattern: "/api/v1/dag-runs/{name}/{dagRunId}/stop", operationID: "TerminateDAGRun", takesNamespace: true,
	}

	code, called := env.serve(t, route, "/api/v1/dag-runs/etl/r-42/stop", "alice")
	require.Equal(t, http.StatusOK, code)
	require.True(t, called)

	code, _ = env.serve(t, route, "/api/v1/dag-runs/etl/r-43/stop", "alice")
	require.Equal(t, http.StatusForbidden, code)
}

// A start that records its run under another name puts the run in that
// workflow's history, so it needs the start on both workflows.
func TestExternalAuthzRunAsName(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice runs.start workflow:default/daily-report")
	startAs := func(name string) externalRoute {
		route := startRoute
		route.request = generatedapi.ExecuteDAGRequestObject{Body: &generatedapi.ExecuteDAGJSONRequestBody{DagName: &name}}
		return route
	}

	code, called := env.serve(t, startAs("other"), "/api/v1/dags/daily-report/start", "alice")
	require.Equal(t, http.StatusForbidden, code)
	require.False(t, called)

	code, called = env.serve(t, startAs("daily-report"), "/api/v1/dags/daily-report.yaml/start", "alice")
	require.Equal(t, http.StatusOK, code)
	require.True(t, called)

	require.Equal(t, []string{
		"alice runs.start workflow:default/daily-report",
		"alice runs.start workflow:default/other",
		"alice runs.start workflow:default/daily-report",
	}, env.pdp.questions())
}

// Creating, renaming, or validating a workflow writes the workflow its body
// names.
func TestExternalAuthzBodyNamedWorkflows(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t,
		"alice workflows.write workflow:default/draft",
		"alice workflows.write workflow:default/report",
	)

	create := externalRoute{
		method: http.MethodPost, pattern: "/api/v1/dags", operationID: "CreateNewDAG", takesNamespace: true,
		request: generatedapi.CreateNewDAGRequestObject{Body: &generatedapi.CreateNewDAGJSONRequestBody{Name: "draft"}},
	}
	code, _ := env.serve(t, create, "/api/v1/dags", "alice")
	require.Equal(t, http.StatusOK, code)

	rename := externalRoute{
		method: http.MethodPost, pattern: "/api/v1/dags/{fileName}/rename", operationID: "RenameDAG", takesNamespace: true,
		request: generatedapi.RenameDAGRequestObject{Body: &generatedapi.RenameDAGJSONRequestBody{NewFileName: "deploy"}},
	}
	code, _ = env.serve(t, rename, "/api/v1/dags/report/rename", "alice")
	require.Equal(t, http.StatusForbidden, code)

	validate := externalRoute{
		method: http.MethodPost, pattern: "/api/v1/dags/validate", operationID: "ValidateDAGSpec", takesNamespace: true,
		request: generatedapi.ValidateDAGSpecRequestObject{Body: &generatedapi.ValidateDAGSpecJSONRequestBody{Name: new("payroll")}},
	}
	code, _ = env.serve(t, validate, "/api/v1/dags/validate", "alice")
	require.Equal(t, http.StatusForbidden, code)

	require.Equal(t, []string{
		"alice workflows.write workflow:default/draft",
		"alice workflows.write workflow:default/report",
		"alice workflows.write workflow:default/deploy",
		"alice workflows.write workflow:default/payroll",
	}, env.pdp.questions())
}

// Reading the model choices of a DAG also writes the workflow that its dag
// query parameter names, since only someone who may edit the DAG reads them.
func TestExternalAuthzModelChoices(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t,
		"alice connections.read namespace:default",
		"alice workflows.write workflow:default/forecast",
	)
	choices := func(dag string) externalRoute {
		return externalRoute{
			method: http.MethodGet, pattern: "/api/v1/model-choices", operationID: "ListModelChoices", takesNamespace: true,
			request: generatedapi.ListModelChoicesRequestObject{Params: generatedapi.ListModelChoicesParams{Dag: dag}},
		}
	}
	code, _ := env.serve(t, choices("forecast"), "/api/v1/model-choices?dag=forecast", "alice")
	require.Equal(t, http.StatusOK, code)
	code, called := env.serve(t, choices("payroll"), "/api/v1/model-choices?dag=payroll", "alice")
	require.Equal(t, http.StatusForbidden, code)
	require.False(t, called)

	require.Equal(t, []string{
		"alice connections.read namespace:default",
		"alice workflows.write workflow:default/forecast",
		"alice connections.read namespace:default",
		"alice workflows.write workflow:default/payroll",
	}, env.pdp.questions())
}

// The setup of an identity asks for the right to read connections, one of which
// the identity can be, and the DAG that the request names. A test sends a token
// of the DAG to the target of any connection, so it asks for the right to write
// connections and the DAG, and to run it. Without a DAG, the token is that of
// the namespace.
func TestExternalAuthzIdentity(t *testing.T) {
	t.Parallel()
	body := func(dag string) *generatedapi.IdentityRequest {
		return &generatedapi.IdentityRequest{Identity: new("warehouse"), Dag: &dag}
	}
	for name, tc := range map[string]struct {
		operation string
		request   any
		asks      []string
	}{
		"setup": {
			"GetIdentitySetup", generatedapi.GetIdentitySetupRequestObject{Body: body("")},
			[]string{"alice connections.read namespace:default"},
		},
		"setup of DAG": {
			"GetIdentitySetup", generatedapi.GetIdentitySetupRequestObject{Body: body("forecast.yaml")},
			[]string{"alice connections.read namespace:default", "alice workflows.read workflow:default/forecast"},
		},
		"test": {
			"TestIdentity", generatedapi.TestIdentityRequestObject{Body: body("")},
			[]string{"alice connections.write namespace:default", "alice workflows.write namespace:default", "alice runs.start namespace:default"},
		},
		"test of DAG": {
			"TestIdentity", generatedapi.TestIdentityRequestObject{Body: body("forecast")},
			[]string{"alice connections.write namespace:default", "alice workflows.write workflow:default/forecast", "alice runs.start workflow:default/forecast"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const path = "/api/v1/identity"
			route := externalRoute{method: http.MethodPost, pattern: path, operationID: tc.operation, takesNamespace: true, request: tc.request}
			env := newExternalTestEnv(t, tc.asks...)
			code, _ := env.serve(t, route, path, "alice")
			require.Equal(t, http.StatusOK, code)
			require.Equal(t, tc.asks, env.pdp.questions())

			// Each right is needed.
			for i := range tc.asks {
				code, called := newExternalTestEnv(t, slices.Delete(slices.Clone(tc.asks), i, i+1)...).serve(t, route, path, "alice")
				require.Equal(t, http.StatusForbidden, code)
				require.False(t, called)
			}
		})
	}
}

// The target of an identity connection gets the tokens of the DAGs that use the
// connection, so setting one also asks for the right to write every DAG of the
// namespace. Other connections ask only for the right to write connections.
func TestExternalAuthzIdentityTarget(t *testing.T) {
	t.Parallel()
	const (
		connections = "alice connections.write namespace:default"
		workflows   = "alice workflows.write namespace:default"
	)
	target := &generatedapi.ConnectionIdentity{Address: new("https://vault.example.com")}
	for name, tc := range map[string]struct {
		operation string
		request   any
		asks      []string
	}{
		"CreateIdentity": {
			"CreateConnection", generatedapi.CreateConnectionRequestObject{Body: &generatedapi.CreateConnectionRequest{Name: "target", Identity: target}},
			[]string{connections, workflows},
		},
		"CreateOther": {
			"CreateConnection", generatedapi.CreateConnectionRequestObject{Body: &generatedapi.CreateConnectionRequest{Name: "mail"}},
			[]string{connections},
		},
		"UpdateIdentity": {
			"UpdateConnection", generatedapi.UpdateConnectionRequestObject{Name: "target", Body: &generatedapi.UpdateConnectionRequest{Identity: target}},
			[]string{connections, workflows},
		},
		"UpdateOther": {
			"UpdateConnection", generatedapi.UpdateConnectionRequestObject{Name: "mail", Body: &generatedapi.UpdateConnectionRequest{}},
			[]string{connections},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const path = "/api/v1/connections"
			route := externalRoute{method: http.MethodPost, pattern: path, operationID: tc.operation, takesNamespace: true, request: tc.request}
			env := newExternalTestEnv(t, tc.asks...)
			code, _ := env.serve(t, route, path, "alice")
			require.Equal(t, http.StatusOK, code)
			require.Equal(t, tc.asks, env.pdp.questions())

			code, called := newExternalTestEnv(t, tc.asks[:len(tc.asks)-1]...).serve(t, route, path, "alice")
			require.Equal(t, http.StatusForbidden, code)
			require.False(t, called)
		})
	}
}

// An operation of a namespace is asked on the namespace the request addresses;
// one that takes no namespace, or searches every namespace, is asked on the
// server.
func TestExternalAuthzNamespaceResource(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t,
		"alice secrets.read namespace:analytics",
		"alice users.read server:dagu",
	)

	secrets := externalRoute{
		method: http.MethodGet, pattern: "/api/v1/secrets", operationID: "ListSecrets", takesNamespace: true,
		scope: inNamespace("analytics"),
	}
	code, _ := env.serve(t, secrets, "/api/v1/secrets", "alice")
	require.Equal(t, http.StatusOK, code)

	secrets.scope = nil
	code, _ = env.serve(t, secrets, "/api/v1/secrets", "alice")
	require.Equal(t, http.StatusForbidden, code)

	users := externalRoute{method: http.MethodGet, pattern: "/api/v1/users", operationID: "ListUsers"}
	code, _ = env.serve(t, users, "/api/v1/users", "alice")
	require.Equal(t, http.StatusOK, code)

	env.api.namespaceRequests = &namespaceaccess.Checker{}
	feed := externalRoute{
		method: http.MethodGet, pattern: "/api/v1/dags/search/feed", operationID: "SearchDAGFeed", takesNamespace: true,
		scope: func(ctx context.Context) context.Context {
			return context.WithValue(ctx, allNamespacesSearchKey{}, true)
		},
	}
	code, _ = env.serve(t, feed, "/api/v1/dags/search/feed", "alice")
	require.Equal(t, http.StatusForbidden, code)

	require.Equal(t, []string{
		"alice secrets.read namespace:analytics",
		"alice secrets.read namespace:default",
		"alice users.read server:dagu",
		"alice workflows.search server:dagu",
	}, env.pdp.questions())
}

// An operation whose path names its namespace, as a stop or a deletion of
// a sandbox, is asked on that namespace by its stored name, and on the ID
// that the path gives for a namespace that no longer exists. A grant on the
// server reaches neither.
func TestExternalAuthzPathNamespace(t *testing.T) {
	t.Parallel()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	_, err = registry.Create(t.Context(), namespace.CreateInput{Name: "payments"})
	require.NoError(t, err)
	swagger, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	derived := derivedExternalChecks(swagger)
	const deletedID = "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d"

	env := newExternalTestEnv(t,
		"alice sandboxes.write namespace:payments",
		"alice sandboxes.write server:dagu",
	)
	env.api.namespaceRequests = namespaceaccess.New(registry)
	env.api.namespaceAPIs = func(namespace.Namespace) (*API, bool) { return env.api, true }

	stop := externalRoute{method: http.MethodPost, pattern: "/api/v1/sandboxes/{namespace}/{name}/stop", operationID: "StopSandbox", derived: derived}
	remove := externalRoute{method: http.MethodDelete, pattern: "/api/v1/sandboxes/{namespace}/{name}", operationID: "DeleteSandbox", derived: derived}
	for _, tt := range []struct {
		route   externalRoute
		target  string
		allowed bool
	}{
		{stop, "/api/v1/sandboxes/Payments/dev/stop", true},
		{remove, "/api/v1/sandboxes/payments/dev", true},
		{stop, "/api/v1/sandboxes/" + deletedID + "/old/stop", false},
		{remove, "/api/v1/sandboxes/" + deletedID + "/old", false},
	} {
		code, called := env.serve(t, tt.route, tt.target, "alice")
		if tt.allowed {
			require.Equal(t, http.StatusOK, code, tt.target)
		} else {
			require.Equal(t, http.StatusForbidden, code, tt.target)
		}
		require.Equal(t, tt.allowed, called, tt.target)
	}

	require.Equal(t, []string{
		"alice sandboxes.write namespace:payments",
		"alice sandboxes.write namespace:payments",
		"alice sandboxes.write namespace:" + deletedID,
		"alice sandboxes.write namespace:" + deletedID,
	}, env.pdp.questions())
}

// An operation absent from externalOperations is asked as the check derived
// from its method and path, and one absent from the API spec too is denied
// without asking the PDP.
func TestExternalAuthzUnmappedOperation(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice new_things.write namespace:default")
	route := externalRoute{method: http.MethodPost, pattern: "/api/v1/new-things", operationID: "NoSuchOperation", takesNamespace: true}

	code, called := env.serve(t, route, "/api/v1/new-things", "alice")
	require.Equal(t, http.StatusForbidden, code)
	require.False(t, called)
	require.Empty(t, env.pdp.questions())

	route.derived = map[string][]externalCheck{
		route.operationID: {deriveExternalCheck(route.method, "/new-things")},
	}
	code, called = env.serve(t, route, "/api/v1/new-things", "alice")
	require.Equal(t, http.StatusOK, code)
	require.True(t, called)

	require.Equal(t, externalCheck{extauthz.ActionWorkflowsWrite, scopeWorkflow}, deriveExternalCheck(http.MethodPost, "/dags/{fileName}/new"))
	require.Equal(t, externalCheck{extauthz.ActionRunsRead, scopeRun}, deriveExternalCheck(http.MethodGet, "/dag-runs/{name}/{dagRunId}/new"))
}

func TestExternalAuthzPublicPaths(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t)

	for _, tc := range []struct {
		route  externalRoute
		target string
	}{
		{externalRoute{method: http.MethodGet, pattern: "/api/v1/health", operationID: "GetHealthStatus"}, "/api/v1/health"},
		{externalRoute{method: http.MethodPost, pattern: "/api/v1/webhooks/{fileName}", operationID: "TriggerWebhook"}, "/api/v1/webhooks/daily-report"},
		{externalRoute{method: http.MethodPost, pattern: "/api/v1/webhooks/{namespace}/{fileName}", operationID: "TriggerNamespaceWebhook"}, "/api/v1/webhooks/analytics/daily-report"},
	} {
		code, called := env.serve(t, tc.route, tc.target, "")
		require.Equal(t, http.StatusOK, code, tc.target)
		require.True(t, called, tc.target)
	}
	require.Empty(t, env.pdp.questions())
}

func TestExternalAuthzRemoteNode(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t,
		"alice workflows.list namespace:default",
		"alice remote_nodes.use remote_node:edge",
	)
	route := externalRoute{method: http.MethodGet, pattern: "/api/v1/dags", operationID: "ListDAGs", takesNamespace: true}

	code, _ := env.serve(t, route, "/api/v1/dags?remoteNode=local", "alice")
	require.Equal(t, http.StatusOK, code)
	code, _ = env.serve(t, route, "/api/v1/dags?remoteNode=edge", "alice")
	require.Equal(t, http.StatusOK, code)
	code, _ = env.serve(t, route, "/api/v1/dags?remoteNode=core", "alice")
	require.Equal(t, http.StatusForbidden, code)
}

// openExternalStream sends an event stream request with query as sub, or
// without a token when sub is empty, through ExternalStreamAuthorization.
// It returns the status and the context the stream was served with.
func (e externalTestEnv) openExternalStream(t *testing.T, query, sub string) (int, context.Context) {
	t.Helper()
	var streamCtx context.Context
	handler := e.api.ExternalStreamAuthorization(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		streamCtx = r.Context()
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream"+query, nil)
	if sub != "" {
		req.Header.Set("X-Identity-Token", e.token(t, sub))
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, streamCtx
}

// A stream is asked about on the namespace it names, by the namespace's stored
// name, and a stream forwarded to a remote node on that node.
func TestExternalStreamAuthorization(t *testing.T) {
	t.Parallel()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	_, err = registry.Create(t.Context(), namespace.CreateInput{Name: "analytics"})
	require.NoError(t, err)

	env := newExternalTestEnv(t,
		"alice stream.read namespace:analytics",
		"alice remote_nodes.use remote_node:edge",
	)
	env.api.namespaceRequests = namespaceaccess.New(registry)
	env.api.namespaceAPIs = func(namespace.Namespace) (*API, bool) { return env.api, true }

	code, _ := env.openExternalStream(t, "?namespace=analytics", "")
	require.Equal(t, http.StatusUnauthorized, code)
	code, _ = env.openExternalStream(t, "?namespace=Analytics", "alice")
	require.Equal(t, http.StatusOK, code)
	code, _ = env.openExternalStream(t, "", "alice")
	require.Equal(t, http.StatusForbidden, code)
	code, _ = env.openExternalStream(t, "?remoteNode=edge", "alice")
	require.Equal(t, http.StatusOK, code)

	require.Equal(t, []string{
		"alice stream.read namespace:analytics",
		"alice stream.read namespace:default",
		"alice remote_nodes.use remote_node:edge",
	}, env.pdp.questions())
}

// A stream outlives the identity token that opened it, so each heartbeat
// asks the PDP again with the subject the token named. A denial or a PDP
// that gives no decision ends the stream's access.
func TestExternalStreamRecheck(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice stream.read namespace:default")
	code, streamCtx := env.openExternalStream(t, "", "alice")
	require.Equal(t, http.StatusOK, code)
	require.NoError(t, env.api.RecheckExternalStream(streamCtx))

	env.pdp.mu.Lock()
	env.pdp.allow = map[string]bool{}
	env.pdp.mu.Unlock()
	require.ErrorContains(t, env.api.RecheckExternalStream(streamCtx), "policy denies it")

	env.pdp.mu.Lock()
	env.pdp.down = true
	env.pdp.mu.Unlock()
	require.ErrorContains(t, env.api.RecheckExternalStream(streamCtx), "gave no decision")

	require.NoError(t, env.api.RecheckExternalStream(context.Background()),
		"a stream the hook did not admit has nothing to ask again")
}

// The notices of every namespace need stream.read on the server, which a
// grant on the stream's namespace does not give. The notices of the stream's
// namespace ask nothing more.
func TestExternalRunNoticesAuthorization(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice stream.read namespace:default",
		"bob stream.read namespace:default", "bob stream.read server:dagu")
	_, alice := env.openExternalStream(t, "", "alice")
	_, bob := env.openExternalStream(t, "", "bob")

	require.NoError(t, env.api.AuthorizeDAGRunNoticesTopic(alice, "all"))
	require.ErrorContains(t, env.api.AuthorizeDAGRunNoticesTopic(alice, everyNamespaceNotices), "policy denies it")
	require.NoError(t, env.api.AuthorizeDAGRunNoticesTopic(bob, everyNamespaceNotices))
	require.NoError(t, env.api.AuthorizeDAGRunNoticesTopic(context.Background(), everyNamespaceNotices),
		"a stream the hook did not admit has nothing to ask")
	require.Equal(t, []string{
		"alice stream.read namespace:default",
		"bob stream.read namespace:default",
		"alice stream.read server:dagu",
		"bob stream.read server:dagu",
	}, env.pdp.questions())
}

// A library workflow's definition is shared by every namespace, so changing
// it needs a grant on the library workflow itself, not only on the
// workflow in the namespace the request addresses.
func TestExternalLibraryWrite(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice workflows.write library_workflow:report")
	library := t.TempDir()
	file := filepath.Join(library, "report.yaml")
	require.NoError(t, os.WriteFile(file, []byte("steps: []\n"), 0o600))
	env.api.config.Paths.AltDAGsDir = library
	env.api.namespaceRequests = &namespaceaccess.Checker{}
	env.api.namespaceAPIs = func(namespace.Namespace) (*API, bool) { return env.api, true }
	dag := &ir.DAG{Location: file}

	require.NoError(t, env.api.requireLibraryWrite(asSubject("alice"), "report.yaml", dag))
	require.Equal(t, errExternalDenied, env.api.requireLibraryWrite(asSubject("bob"), "report", dag))
	require.Equal(t, []string{
		"alice workflows.write library_workflow:report",
		"bob workflows.write library_workflow:report",
	}, env.pdp.questions())
}

// asSubject returns a context carrying the verified subject called sub, as
// the identity middleware leaves it for the handlers.
func asSubject(sub string) context.Context {
	return extauthz.WithSubject(context.Background(), extauthz.Subject{Type: extauthz.SubjectTypeUser, ID: sub})
}

// A setup or a test outside REST asks the external policy what the REST
// operation asks, beyond the mcp.use that admitted the request.
func TestIdentityDataAsksExternalPolicy(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t,
		"alice connections.read namespace:default",
		"alice connections.write namespace:default", "alice workflows.write workflow:default/etl")
	body := generatedapi.IdentityRequest{Dag: new("etl")}

	_, err := env.api.IdentitySetupData(asSubject("alice"), body)
	require.Equal(t, errExternalDenied, err)
	_, err = env.api.IdentityTestData(asSubject("alice"), body)
	require.Equal(t, errExternalDenied, err)
	require.Equal(t, []string{
		"alice connections.read namespace:default",
		"alice workflows.read workflow:default/etl",
		"alice connections.write namespace:default",
		"alice workflows.write workflow:default/etl",
		"alice runs.start workflow:default/etl",
	}, env.pdp.questions())
}

// oneConnection is a store whose every name finds conn.
type oneConnection struct {
	connection.Store
	conn *connection.Connection
}

func (s oneConnection) Get(context.Context, connection.Key) (*connection.Connection, error) {
	return s.conn, nil
}

// Reading the setup of an identity creates the server's first key only for a
// caller whom the PDP lets write connections.
func TestExternalIdentityKey(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice connections.write namespace:default")
	keys := &identitytest.KeyStore{}
	env.api.identity = identity.NewPublisher(identity.NewMinter(keys, identity.Server{
		ID:       identitytest.ServerID("0f9ad1c1-5c8e-4e0b-9d3c-7a1c2b3d4e5f"),
		Licensed: func(context.Context) (bool, error) { return true, nil },
	}))
	env.api.config.ConnectionsEnabled = true
	env.api.dagRunMgr = runtime.NewManager(nil, nil, env.api.config, runtime.WithManagerNamespace(namespace.Namespace{Name: namespace.DefaultName}))
	env.api.connectEngine = &connect.Engine{}
	env.api.connectionStore = oneConnection{conn: &connection.Connection{
		Name: "warehouse", Provider: connection.ProviderVault, Grant: connection.GrantWorkloadIdentity,
		Identity: &ir.IdentityTarget{
			Provider: ir.IdentityProviderVault, Audience: "vault", Scope: ir.IdentityScopeNamespace,
			Vault: &ir.VaultIdentity{Address: "https://vault.example.com", Role: "etl"},
		},
	}}
	request := generatedapi.GetIdentitySetupRequestObject{Body: &generatedapi.IdentityRequest{Identity: new("warehouse")}}
	setup := func(sub string) generatedapi.GetIdentitySetup200JSONResponse {
		resp, err := env.api.GetIdentitySetup(asSubject(sub), request)
		require.NoError(t, err)
		return resp.(generatedapi.GetIdentitySetup200JSONResponse)
	}

	// Without a decision nobody was refused, so the request fails.
	setDown := func(down bool) {
		env.pdp.mu.Lock()
		defer env.pdp.mu.Unlock()
		env.pdp.down = down
	}
	setDown(true)
	_, err := env.api.GetIdentitySetup(asSubject("alice"), request)
	require.Equal(t, errExternalUnavailable, err)
	setDown(false)

	// The policy knows no admin, so nobody reads why the server cannot sign.
	publisher := env.api.identity
	env.api.identity = identity.NewPublisher(identity.NewMinter(keys, identity.Server{
		ID:       identitytest.ServerID("0f9ad1c1-5c8e-4e0b-9d3c-7a1c2b3d4e5f"),
		Licensed: func(context.Context) (bool, error) { return false, errors.New("read license.json") },
	}))
	require.NotContains(t, *setup("alice").Error, "license.json")
	env.api.identity = publisher

	refused := setup("bob")
	require.Equal(t, new(generatedapi.IdentitySetupErrorCodeNoKey), refused.ErrorCode)
	require.NotNil(t, refused.Subject)
	require.Nil(t, refused.Cli)
	_, err = keys.Keys(t.Context())
	require.ErrorIs(t, err, identity.ErrNoKeySet)

	require.NotNil(t, setup("alice").Cli)
	require.NotNil(t, setup("bob").Cli)
	require.Equal(t, []string{
		"bob connections.write namespace:default",
		"alice connections.write namespace:default",
	}, env.pdp.questions(), "a key that exists needs no right to create one")
}

// The policy lets a caller read a DAG, and was not asked about connections, which
// the setup that tells whether the server is connected needs.
func TestExternalDAGIdentityErrorCode(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t, "alice workflows.read workflow:default/nightly")
	env.api.identityProber = &probe.Prober{Server: identity.Server{
		Licensed: func(context.Context) (bool, error) { return false, nil },
	}}
	codeFor := func(ctx context.Context) *generatedapi.IdentitySetupErrorCode {
		details := &generatedapi.DAGDetails{Identities: &[]generatedapi.DAGIdentity{{Name: "warehouse"}}}
		env.api.setIdentityErrorCode(ctx, details)
		return details.IdentityErrorCode
	}
	require.Nil(t, codeFor(asSubject("alice")))
	require.Equal(t, new(generatedapi.IdentitySetupErrorCodeNotConnected), codeFor(t.Context()))
	require.Empty(t, env.pdp.questions())
}

// The policy is asked about a DAG by the name in the request, so a spelling that
// only a file system without case finds reaches no DAG.
func TestExternalIdentityDAGSpelling(t *testing.T) {
	t.Parallel()
	env := newExternalTestEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "nightly.yaml")
	require.NoError(t, os.WriteFile(file, []byte("steps: [{run: 'true'}]\n"), 0o600))
	if !fileutil.IsCaseInsensitiveFS(file) {
		t.Skip("the file system tells names apart by case")
	}
	env.api.dagRepository = testutil.NewFileDAGRepository(dir)

	_, err := env.api.identityDAG(asSubject("alice"), "nightly")
	require.NoError(t, err)
	_, err = env.api.identityDAG(asSubject("alice"), "Nightly")
	var refused *Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, http.StatusNotFound, refused.HTTPStatus)
	require.NotContains(t, refused.Message, "nightly")
}

// An edit retry records its run under the name its spec or dagName gives,
// so a name other than the source run's is also checked. The test is not
// parallel; see setupEditRetryAPI.
func TestExternalRetryName(t *testing.T) {
	env := newExternalTestEnv(t)
	editAPI, dag := setupEditRetryAPI(t, t.TempDir(), editRetrySourceYAML())
	editAPI.externalAuthz = env.api.externalAuthz
	seedEditRetrySourceAttempt(t, context.Background(), editAPI.dagRunRepository, dag, "external-retry-run")
	preview := func(spec string) error {
		_, err := editAPI.PreviewEditRetryDAGRun(asSubject("alice"), generatedapi.PreviewEditRetryDAGRunRequestObject{
			Name:     dag.Name,
			DagRunId: "external-retry-run",
			Body:     &generatedapi.PreviewEditRetryDAGRunJSONRequestBody{Spec: spec},
		})
		return err
	}

	require.NoError(t, preview(editRetryEditedYAML()))
	renamed := strings.Replace(editRetryEditedYAML(), "name: "+dag.Name, "name: payroll", 1)
	require.Equal(t, errExternalDenied, preview(renamed))
	require.Equal(t, []string{"alice runs.retry workflow:default/payroll"}, env.pdp.questions())
}

func TestExternalAuthzDisabled(t *testing.T) {
	t.Parallel()
	a := &API{config: &config.Config{}}
	var called bool
	next := func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
		called = true
		return nil, nil
	}
	wrapped := a.externalAuthorizationMiddleware(nil, nil)(next, "ExecuteDAG")
	_, err := wrapped(context.Background(), nil, httptest.NewRequest(http.MethodPost, "/", nil), nil)
	require.NoError(t, err)
	require.True(t, called)
}

// Every entry of externalOperations names an operation of the API that
// needs a credential, and each check's scope, listed or derived, fits the
// operation's path and parameters.
func TestExternalOperationsCoverAPI(t *testing.T) {
	t.Parallel()
	swagger, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.Server.Auth.Mode = config.AuthModeNone
	opts, err := (&API{config: cfg}).buildAuthOptions("/api/v1")
	require.NoError(t, err)
	isPublic := frontendauth.PublicPathMatcher(opts)
	takes := newNamespaceOperations(swagger).takes
	derived := derivedExternalChecks(swagger)
	pathParam := regexp.MustCompile(`\{[^}]+\}`)

	seen := map[string]bool{}
	for path, item := range swagger.Paths.Map() {
		for _, op := range item.Operations() {
			id := op.OperationID
			seen[id] = true
			checks, mapped := externalOperations[id]
			if isPublic("/api/v1" + pathParam.ReplaceAllString(path, "x")) {
				require.Falsef(t, mapped, "%s needs no credential but has external checks", id)
				continue
			}
			if !mapped {
				checks = derived[id]
			}
			for _, check := range checks {
				switch check.scope {
				case scopeServer:
					require.Falsef(t, takes[id], "%s takes namespace but is checked on the server", id)
					require.NotContainsf(t, path, "{namespace}", "%s names its namespace in its path but is checked on the server", id)
				case scopeNamespace:
					require.NotContainsf(t, path, "{namespace}", "%s names its namespace in its path but is checked on the namespace of its query", id)
				case scopePathNamespace:
					require.Containsf(t, path, "{namespace}", "%s is checked on the namespace of a path that names none", id)
				case scopeWorkflow:
					require.Containsf(t, path, "{fileName}", "%s is checked on the workflow of a fileName it lacks", id)
				case scopeRun:
					require.Containsf(t, path, "{name}", "%s is checked on the runs of a name it lacks", id)
				case scopeRunAs:
					requireRunAsName(t, id)
				case scopeModelChoicesWorkflow:
					require.Equalf(t, "ListModelChoices", id, "%s is checked on the workflow of a dag query parameter it lacks", id)
				case scopeIdentityWorkflow:
					require.Containsf(t, []string{"GetIdentitySetup", "TestIdentity"}, id, "%s is checked on the DAG of an identity it does not take", id)
				case scopeIdentityTarget:
					require.Containsf(t, []string{"CreateConnection", "UpdateConnection"}, id, "%s is checked on the target of a connection it does not set", id)
				case scopeNewWorkflow, scopeRenamedWorkflow, scopeValidatedWorkflow:
					// These fit any path: they read the namespace or the body.
				}
			}
		}
	}
	for id := range externalOperations {
		require.Truef(t, seen[id], "externalOperations names unknown operation %s", id)
	}
}

// requireRunAsName fails unless runAsName reads the run name from the body
// of the request of operation id, since a check it misses is skipped.
func requireRunAsName(t *testing.T, id string) {
	t.Helper()
	method, ok := reflect.TypeFor[generatedapi.StrictServerInterface]().MethodByName(id)
	require.True(t, ok, id)
	request := reflect.New(method.Type.In(1)).Elem()
	body := reflect.New(request.FieldByName("Body").Type().Elem())
	name := "other"
	body.Elem().FieldByName("DagName").Set(reflect.ValueOf(&name))
	request.FieldByName("Body").Set(body)
	require.Equalf(t, "other", runAsName(request.Interface()), "runAsName misses the run name of %s", id)
}
