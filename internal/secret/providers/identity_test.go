// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// namedIdentity is the identity connection of the tests.
const namedIdentity = "billing"

// identityRun is a run of the DAG etl/daily with an identity of its own and
// the connection namedIdentity. It is the run's source of tokens.
type identityRun struct {
	minter *identity.Minter
	// own and named are the targets of the DAG's identity and of the
	// connection.
	own, named ir.IdentityTarget
	// requests and tokens are those that the source got and minted.
	requests []identity.TokenRequest
	tokens   []*identity.Token
}

func newIdentityRun(own, named ir.IdentityTarget) *identityRun {
	return &identityRun{
		minter: identity.NewMinter(&identitytest.KeyStore{}, identity.Server{
			ID: identitytest.ServerID("4b7c1f0e-8a52-4f9b-9d3e-2c6a1e5d7f80"), CloudURL: "https://console.example.com",
			Licensed: func(context.Context) (bool, error) { return true, nil },
		}),
		own: own, named: named,
	}
}

func (r *identityRun) Token(ctx context.Context, req identity.TokenRequest) (*identity.Token, error) {
	r.requests = append(r.requests, req)
	target := r.own
	if req.Connection == namedIdentity {
		target = r.named
	}
	dag := identity.DAGRef{Source: identity.DAGSourceFile, Path: "etl/daily"}
	token, err := r.minter.Mint(ctx, identity.MintRequest{
		Target: target, Identity: string(target.Provider), DAG: dag, RunID: "run-1", AttemptID: "attempt-1",
		RootDAG: dag, RootRunID: "run-1",
	})
	if err == nil {
		r.tokens = append(r.tokens, token)
	}
	return token, err
}

// context returns ctx with the identities of the run.
func (r *identityRun) context(ctx context.Context) context.Context {
	return WithIdentities(ctx, Identities{
		DAG: []ir.Identity{{Target: &r.own}},
		Connections: &testConnections{conns: map[string]*connection.Connection{
			namedIdentity: {Name: namedIdentity, Provider: connection.Provider(r.named.Provider)},
		}},
		Source: r,
	})
}

// secretsOf returns secrets of provider that use the DAG's identity, the
// connection, none, and the DAG's identity again. A provider that kept a client
// or its credentials between them would read one secret as another.
func secretsOf(provider, key string) []secretref.Ref {
	return []secretref.Ref{
		{Name: "OWN", Provider: provider, Key: key},
		{Name: "NAMED", Provider: provider, Key: key, Identity: namedIdentity},
		{Name: "NONE", Provider: provider, Key: key, Identity: secretref.IdentityNone},
		{Name: "OWN_AGAIN", Provider: provider, Key: key},
	}
}

// The fakes below answer a read with the name of the credentials that made it.
// refusalText is their answer to a trade that they refuse, before the token.
const refusalText = "the subject is not allowed: "

func setenv(t *testing.T, env map[string]string) {
	t.Helper()
	for name, value := range env {
		t.Setenv(name, value)
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

// fakeAWS is AWS STS and Secrets Manager.
type fakeAWS struct {
	refuse bool
	// trades are the forms of the requests to STS, and regions the region
	// that signed each read.
	trades  []url.Values
	regions []string
}

var awsCredential = regexp.MustCompile(`Credential=([^/]+)/\d+/([^/]+)/`)

func (f *fakeAWS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Amz-Target") == "secretsmanager.GetSecretValue" {
		signer := awsCredential.FindStringSubmatch(r.Header.Get("Authorization"))
		f.regions = append(f.regions, signer[2])
		_ = json.NewEncoder(w).Encode(map[string]string{"SecretString": signer[1]})
		return
	}
	_ = r.ParseForm()
	f.trades = append(f.trades, r.PostForm)
	w.Header().Set("Content-Type", "text/xml")
	if f.refuse {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>%s%s</Message></Error></ErrorResponse>`,
			refusalText, r.PostForm.Get("WebIdentityToken"))
		return
	}
	_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>
<AccessKeyId>%s</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration>
</Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, path.Base(r.PostForm.Get("RoleArn")))
}

// start serves f to the SDK, and gives the process AWS credentials of its own
// in every place where the SDK looks for them.
func (f *fakeAWS) start(t *testing.T) *Registry {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	profile := "[default]\nregion = eu-north-1\naws_access_key_id = FILE\naws_secret_access_key = s\n"
	setenv(t, map[string]string{
		"AWS_ENDPOINT_URL":            server.URL,
		"AWS_ACCESS_KEY_ID":           "PROCESS",
		"AWS_SECRET_ACCESS_KEY":       "s",
		"AWS_REGION":                  "",
		"AWS_DEFAULT_REGION":          "",
		"AWS_PROFILE":                 "default",
		"AWS_CONFIG_FILE":             writeFile(t, "config", profile),
		"AWS_SHARED_CREDENTIALS_FILE": writeFile(t, "credentials", profile),
		"AWS_ROLE_ARN":                "arn:aws:iam::111122223333:role/process",
		"AWS_ROLE_SESSION_NAME":       "process",
		"AWS_WEB_IDENTITY_TOKEN_FILE": writeFile(t, "token", "process-token"),
		"AWS_MAX_ATTEMPTS":            "1",
	})
	return NewRegistry()
}

func awsTarget(role, region string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{
		RoleARN: "arn:aws:iam::111122223333:role/" + role, Region: region,
	}}
}

func TestAWSIdentity(t *testing.T) {
	fake := &fakeAWS{}
	registry := fake.start(t)
	run := newIdentityRun(awsTarget("etl", ""), awsTarget(namedIdentity, "us-west-2"))
	refs := append(secretsOf("aws", "db"), secretref.Ref{
		Name: "SHARED", Provider: "aws", Key: "arn:aws:secretsmanager:ap-northeast-1:444455556666:secret:db-AbCdEf", Identity: namedIdentity,
	})

	values, err := registry.ResolveAll(run.context(t.Context()), refs)
	require.NoError(t, err)
	assert.Equal(t, []string{"OWN=etl", "NAMED=billing", "NONE=PROCESS", "OWN_AGAIN=etl", "SHARED=billing"}, values)
	assert.Equal(t, []string{"eu-north-1", "us-west-2", "eu-north-1", "eu-north-1", "ap-northeast-1"}, fake.regions)
	assert.Equal(t, []identity.TokenRequest{{Provider: "aws"}, {Connection: namedIdentity}, {Provider: "aws"}, {Connection: namedIdentity}}, run.requests)

	require.Len(t, fake.trades, len(run.tokens))
	for i, trade := range fake.trades {
		assert.Equal(t, run.tokens[i].Value, trade.Get("WebIdentityToken"))
		assert.Equal(t, "dagu-etl.daily-run-1", trade.Get("RoleSessionName"))
	}
}

// The error of a missing region names what sets it, and nothing is sent to an
// endpoint without one.
func TestAWSIdentityRegion(t *testing.T) {
	fake := &fakeAWS{}
	registry := fake.start(t)
	setenv(t, map[string]string{"AWS_PROFILE": "", "AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull})
	run := newIdentityRun(awsTarget("etl", ""), awsTarget(namedIdentity, ""))
	ref := secretref.Ref{Name: "DB", Provider: "aws", Key: "db"}

	_, err := registry.Resolve(run.context(t.Context()), ref)
	require.ErrorContains(t, err, "no AWS region is set")
	assert.Empty(t, fake.trades)

	ctx := config.WithConfig(t.Context(), &config.Config{Secrets: config.SecretsConfig{AWS: config.AWSSecretsConfig{Region: "us-east-2"}}})
	_, err = registry.Resolve(run.context(ctx), ref)
	require.NoError(t, err)
	assert.Equal(t, []string{"us-east-2"}, fake.regions)
}

// roundTripper answers requests to any host.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Do makes it a transport of the Azure SDK.
func (f roundTripper) Do(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(r *http.Request, code int, header http.Header, body map[string]any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	if header == nil {
		header = http.Header{}
	}
	header.Set("Content-Type", "application/json")
	return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
}

// fakeGCP is Google's token exchange, IAM Credentials API, and Secret Manager.
type fakeGCP struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer
	refuse, refuseRead bool
	trades             []url.Values
	reads              []string
}

func (f *fakeGCP) trade(r *http.Request) (*http.Response, error) {
	switch r.URL.Host {
	case "sts.googleapis.com":
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		f.trades = append(f.trades, r.PostForm)
		if f.refuse {
			return jsonResponse(r, http.StatusBadRequest, nil, map[string]any{
				"error": "invalid_grant", "error_description": refusalText + r.PostForm.Get("subject_token"),
			})
		}
		return jsonResponse(r, http.StatusOK, nil, map[string]any{
			"access_token": "pool", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 3600,
		})
	case "iamcredentials.googleapis.com":
		account, _, _ := strings.Cut(path.Base(r.URL.Path), ":")
		return jsonResponse(r, http.StatusOK, nil, map[string]any{
			"accessToken": account, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}
	return nil, fmt.Errorf("request to %s", r.URL.Host)
}

func (f *fakeGCP) AccessSecretVersion(ctx context.Context, req *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	f.reads = append(f.reads, req.Name)
	if f.refuseRead {
		return nil, status.Error(codes.PermissionDenied, "permission secretmanager.versions.access denied")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	return &secretmanagerpb.AccessSecretVersionResponse{Payload: &secretmanagerpb.SecretPayload{
		Data: []byte(strings.TrimPrefix(md.Get("authorization")[0], "Bearer ")),
	}}, nil
}

// start serves f to the SDK, and gives the process Google credentials of its
// own.
func (f *fakeGCP) start(t *testing.T) (*Registry, context.Context) {
	t.Helper()
	service := grpc.NewServer()
	secretmanagerpb.RegisterSecretManagerServiceServer(service, f)
	server := httptest.NewUnstartedServer(service)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	setenv(t, map[string]string{
		"GOOGLE_APPLICATION_CREDENTIALS": writeFile(t, "adc.json", `{"type": "authorized_user", "client_id": "a", "client_secret": "b", "refresh_token": "c"}`),
		"GOOGLE_CLOUD_UNIVERSE_DOMAIN":   "example.com",
		"GOOGLE_CLOUD_QUOTA_PROJECT":     "process",
	})

	roots := server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	registry := NewRegistry()
	registry.Register("gcp", &gcpSecretManagerResolver{
		clientFactory: func(context.Context, string) (gcpSecretManagerClient, error) {
			return &gcpSecretManagerTestClient{accessSecretVersion: func(context.Context, *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
				return &secretmanagerpb.AccessSecretVersionResponse{Payload: &secretmanagerpb.SecretPayload{Data: []byte("PROCESS")}}, nil
			}}, nil
		},
		identityOptions: []option.ClientOption{
			option.WithEndpoint(server.Listener.Addr().String()),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: roots}))),
		},
	})
	return registry, context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: roundTripper(f.trade)})
}

const testPoolProvider = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"

func gcpTarget(serviceAccount, project string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{
		PoolProvider: testPoolProvider, ServiceAccount: serviceAccount, Project: project,
	}}
}

func TestGCPIdentity(t *testing.T) {
	fake := &fakeGCP{}
	registry, ctx := fake.start(t)
	run := newIdentityRun(gcpTarget("", "etl-project"), gcpTarget("billing@p.iam.gserviceaccount.com", ""))
	ctx = config.WithConfig(ctx, &config.Config{Secrets: config.SecretsConfig{GCP: config.GCPSecretsConfig{ProjectID: "server-project"}}})

	values, err := registry.ResolveAll(run.context(ctx), secretsOf("gcp", "db"))
	require.NoError(t, err)
	assert.Equal(t, []string{"OWN=pool", "NAMED=billing@p.iam.gserviceaccount.com", "NONE=PROCESS", "OWN_AGAIN=pool"}, values)
	assert.Equal(t, []string{
		"projects/etl-project/secrets/db/versions/latest",
		"projects/server-project/secrets/db/versions/latest",
		"projects/etl-project/secrets/db/versions/latest",
	}, fake.reads)
	require.Len(t, fake.trades, len(run.tokens))
	for i, trade := range fake.trades {
		assert.Equal(t, run.tokens[i].Value, trade.Get("subject_token"))
		assert.Equal(t, "//iam.googleapis.com/"+testPoolProvider, trade.Get("audience"))
	}
}

// Google trades the token of a subject that has no role, so the read tells
// what is missing.
func TestGCPIdentityWithoutRole(t *testing.T) {
	fake := &fakeGCP{refuseRead: true}
	registry, ctx := fake.start(t)
	run := newIdentityRun(gcpTarget("", "p"), gcpTarget("billing@p.iam.gserviceaccount.com", "p"))
	refs := secretsOf("gcp", "db")

	_, err := registry.Resolve(run.context(ctx), refs[0])
	require.ErrorContains(t, err, "permission secretmanager.versions.access denied")
	require.ErrorContains(t, err, run.tokens[0].RequiredTrust())

	// The trust of the service account is fine, as the trade shows.
	_, err = registry.Resolve(run.context(ctx), refs[1])
	require.ErrorContains(t, err, "permission secretmanager.versions.access denied")
	assert.NotContains(t, err.Error(), run.tokens[1].RequiredTrust())
}

// fakeAzure is Microsoft Entra ID and Key Vault.
type fakeAzure struct {
	refuse bool
	// trades are the forms of the requests for a token, and hosts those that
	// got them.
	trades []url.Values
	hosts  []string
}

func (f *fakeAzure) answer(r *http.Request) (*http.Response, error) {
	switch {
	case strings.HasSuffix(r.URL.Host, ".vault.azure.net"):
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			return jsonResponse(r, http.StatusUnauthorized, http.Header{
				"Www-Authenticate": {`Bearer authorization="https://login.microsoftonline.com/tenant", resource="https://vault.azure.net"`},
			}, nil)
		}
		return jsonResponse(r, http.StatusOK, nil, map[string]any{"value": token})
	case strings.HasSuffix(r.URL.Path, "/discovery/instance"):
		authority, err := url.Parse(r.URL.Query().Get("authorization_endpoint"))
		if err != nil {
			return nil, err
		}
		return jsonResponse(r, http.StatusOK, nil, map[string]any{
			"tenant_discovery_endpoint": "https://" + authority.Host + "/tenant/v2.0/.well-known/openid-configuration",
		})
	case strings.HasSuffix(r.URL.Path, "/openid-configuration"):
		base := "https://" + r.URL.Host + "/tenant"
		return jsonResponse(r, http.StatusOK, nil, map[string]any{
			"issuer": base + "/v2.0", "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/oauth2/v2.0/token",
		})
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	f.trades = append(f.trades, r.PostForm)
	f.hosts = append(f.hosts, r.URL.Host)
	if f.refuse {
		return jsonResponse(r, http.StatusUnauthorized, nil, map[string]any{
			"error": "invalid_client", "error_description": refusalText + r.PostForm.Get("client_assertion"),
		})
	}
	return jsonResponse(r, http.StatusOK, nil, map[string]any{
		"access_token": r.PostForm.Get("client_id"), "token_type": "Bearer", "expires_in": 3600,
	})
}

type processAzureCredential struct{}

func (processAzureCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "PROCESS", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// start serves f to the SDK, and gives the process Azure credentials of its
// own.
func (f *fakeAzure) start(t *testing.T) *Registry {
	t.Helper()
	setenv(t, map[string]string{
		"AZURE_AUTHORITY_HOST":       "https://process.example.com/",
		"AZURE_TENANT_ID":            "process",
		"AZURE_CLIENT_ID":            "process",
		"AZURE_CLIENT_SECRET":        "process",
		"AZURE_FEDERATED_TOKEN_FILE": writeFile(t, "token", "process-token"),
		"AZURE_TOKEN_CREDENTIALS":    "EnvironmentCredential",
	})
	registry := NewRegistry()
	registry.Register("azure", &azureKeyVaultResolver{
		credentialFactory: func() (azcore.TokenCredential, error) { return processAzureCredential{}, nil },
		clientFactory: func(vaultURL string, credential azcore.TokenCredential) (azureSecretClient, error) {
			client, err := azsecrets.NewClient(vaultURL, credential, &azsecrets.ClientOptions{
				ClientOptions: azcore.ClientOptions{Transport: roundTripper(f.answer)},
			})
			return &azureSDKSecretClient{client: client}, err
		},
		identityTransport: roundTripper(f.answer),
	})
	return registry
}

func azureTarget(clientID, authorityHost string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{
		TenantID: "tenant", ClientID: clientID, AuthorityHost: authorityHost,
	}}
}

func TestAzureIdentity(t *testing.T) {
	fake := &fakeAzure{}
	registry := fake.start(t)
	run := newIdentityRun(azureTarget("etl", ""), azureTarget(namedIdentity, "https://login.microsoftonline.us"))

	values, err := registry.ResolveAll(run.context(t.Context()), secretsOf("azure", "https://ops.vault.azure.net/secrets/db"))
	require.NoError(t, err)
	assert.Equal(t, []string{"OWN=etl", "NAMED=billing", "NONE=PROCESS", "OWN_AGAIN=etl"}, values)
	assert.Equal(t, []string{"login.microsoftonline.com", "login.microsoftonline.us", "login.microsoftonline.com"}, fake.hosts)
	require.Len(t, fake.trades, len(run.tokens))
	for i, trade := range fake.trades {
		assert.Equal(t, run.tokens[i].Value, trade.Get("client_assertion"))
	}
}

// fakeVault is a Vault server whose sessions are named after their role.
type fakeVault struct {
	refuse bool
	logins []map[string]string
	// open holds the tokens that are not revoked.
	open map[string]bool
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Vault-Token")
	switch r.URL.Path {
	case "/v1/auth/jwt/login":
		var login map[string]string
		_ = json.NewDecoder(r.Body).Decode(&login)
		f.logins = append(f.logins, login)
		if f.refuse {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []string{refusalText + login["jwt"]}})
			return
		}
		session := "session-" + login["role"]
		f.open[session] = true
		_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": session}})
	case "/v1/kv/data/db":
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"password": token}}})
	case "/v1/auth/token/revoke-self":
		delete(f.open, token)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"errors": ["permission denied"]}`)
	}
}

// start serves f, and gives the process a Vault token of its own.
func (f *fakeVault) start(t *testing.T) (*Registry, string) {
	t.Helper()
	f.open = map[string]bool{}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	setenv(t, map[string]string{
		"VAULT_ADDR": server.URL, "VAULT_TOKEN": "PROCESS", "VAULT_AGENT_ADDR": "", "VAULT_NAMESPACE": "process",
	})
	return NewRegistry(), server.URL
}

func vaultTarget(address, role string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderVault, Vault: &ir.VaultIdentity{Address: address, Role: role}, Audience: address}
}

func TestVaultIdentity(t *testing.T) {
	fake := &fakeVault{}
	registry, address := fake.start(t)
	run := newIdentityRun(vaultTarget(address, "etl"), vaultTarget(address, namedIdentity))
	ctx := config.WithConfig(run.context(t.Context()), &config.Config{Secrets: config.SecretsConfig{
		Vault: config.VaultSecretsConfig{Address: address, Token: "PROCESS"},
	}})

	values, err := registry.ResolveAll(ctx, secretsOf("vault", "kv/data/db/password"))
	require.NoError(t, err)
	assert.Equal(t, []string{"OWN=session-etl", "NAMED=session-billing", "NONE=PROCESS", "OWN_AGAIN=session-etl"}, values)
	assert.Empty(t, fake.open)
	require.Len(t, fake.logins, len(run.tokens))
	for i, login := range fake.logins {
		assert.Equal(t, run.tokens[i].Value, login["jwt"])
	}

	// A read that fails still ends its session.
	_, err = registry.Resolve(ctx, secretref.Ref{Name: "DENIED", Provider: "vault", Key: "kv/data/other/password"})
	require.ErrorContains(t, err, "403: permission denied")
	assert.Len(t, fake.logins, 4)
	assert.Empty(t, fake.open)

	// The identity has the server, so an option that names one is a mistake.
	_, err = registry.Resolve(ctx, secretref.Ref{
		Name: "OPTION", Provider: "vault", Key: "kv/data/db/password", Options: map[string]string{"vault_token": "t"},
	})
	require.ErrorContains(t, err, `option "vault_token" is for a secret without an identity`)
	assert.Len(t, fake.logins, 4)
}

// The error of a trade that a provider refuses holds the provider's message
// and what its trust must hold, on one line and without the token.
func TestIdentityRefused(t *testing.T) {
	for _, tt := range []struct {
		provider, key string
		start         func(*testing.T) (*Registry, context.Context, ir.IdentityTarget)
	}{
		{"aws", "db", func(t *testing.T) (*Registry, context.Context, ir.IdentityTarget) {
			return (&fakeAWS{refuse: true}).start(t), t.Context(), awsTarget("etl", "")
		}},
		{"gcp", "db", func(t *testing.T) (*Registry, context.Context, ir.IdentityTarget) {
			registry, ctx := (&fakeGCP{refuse: true}).start(t)
			return registry, ctx, gcpTarget("", "p")
		}},
		{"azure", "https://ops.vault.azure.net/secrets/db", func(t *testing.T) (*Registry, context.Context, ir.IdentityTarget) {
			return (&fakeAzure{refuse: true}).start(t), t.Context(), azureTarget("etl", "")
		}},
		{"vault", "kv/data/db/password", func(t *testing.T) (*Registry, context.Context, ir.IdentityTarget) {
			registry, address := (&fakeVault{refuse: true}).start(t)
			return registry, t.Context(), vaultTarget(address, "etl")
		}},
	} {
		t.Run(tt.provider, func(t *testing.T) {
			registry, ctx, target := tt.start(t)
			run := newIdentityRun(target, target)
			_, err := registry.Resolve(run.context(ctx), secretref.Ref{Name: "DB", Provider: tt.provider, Key: tt.key})
			require.ErrorContains(t, err, strings.TrimSpace(refusalText))
			require.Len(t, run.tokens, 1)
			assert.Contains(t, err.Error(), run.tokens[0].RequiredTrust())
			assert.Contains(t, err.Error(), " To check an identity, use 'dagu identity test', or Test on the DAG's page.")
			assert.NotContains(t, err.Error(), run.tokens[0].Value)
			assert.NotContains(t, err.Error(), "\n")
		})
	}
}

// fakeIdentityResolver tells who reads a secret.
type fakeIdentityResolver struct{ envResolver }

func (*fakeIdentityResolver) Validate(secretref.Ref) error { return nil }

func (*fakeIdentityResolver) Resolve(context.Context, secretref.Ref) (string, error) {
	return "process", nil
}

func (*fakeIdentityResolver) resolveAs(_ context.Context, token *identity.Token, _ secretref.Ref) (string, error) {
	return token.Target.AWS.RoleARN, nil
}

// Which identity a secret of aws gets, and that one that cannot be used never
// gives way to the credentials of the process.
func TestIdentityChoice(t *testing.T) {
	t.Parallel()

	aws, gcp := awsTarget("etl", ""), gcpTarget("", "")
	connections := &testConnections{conns: map[string]*connection.Connection{
		namedIdentity: {Name: namedIdentity, Provider: connection.ProviderAWS},
		"warehouse":   {Name: "warehouse", Provider: connection.ProviderGCP},
	}}
	source := newIdentityRun(aws, awsTarget(namedIdentity, ""))
	changed := newIdentityRun(aws, gcp)
	for _, tt := range []struct {
		name       string
		identities Identities
		secret     string
		want       string
		wantErr    string
	}{
		{name: "NoIdentity", want: "process"},
		{name: "OtherProvider", identities: Identities{DAG: []ir.Identity{{Target: &gcp}, {Connection: "warehouse"}}, Connections: connections, Source: source}, want: "process"},
		{name: "Inline", identities: Identities{DAG: []ir.Identity{{Target: &gcp}, {Target: &aws}}, Source: source}, want: aws.AWS.RoleARN},
		{name: "Connection", identities: Identities{DAG: []ir.Identity{{Connection: "warehouse"}, {Connection: namedIdentity}}, Connections: connections, Source: source}, want: source.named.AWS.RoleARN},
		{name: "Named", identities: Identities{DAG: []ir.Identity{{Target: &aws}}, Connections: connections, Source: source}, secret: namedIdentity, want: source.named.AWS.RoleARN},
		{name: "None", identities: Identities{DAG: []ir.Identity{{Target: &aws}}, Source: source}, secret: secretref.IdentityNone, want: "process"},
		{name: "NamedOfOtherProvider", identities: Identities{Connections: connections, Source: source}, secret: "warehouse", wantErr: `the identity connection "warehouse" is for gcp, and the secret is one of aws`},
		{name: "MissingConnection", identities: Identities{DAG: []ir.Identity{{Connection: "gone"}}, Connections: connections, Source: source}, wantErr: "connection not found"},
		{name: "NoConnections", identities: Identities{DAG: []ir.Identity{{Connection: namedIdentity}}, Source: source}, wantErr: "connection tokens are not available in this run"},
		{name: "NoSource", identities: Identities{DAG: []ir.Identity{{Target: &aws}}}, wantErr: "no signer of identity tokens is configured"},
		{name: "ChangedConnection", identities: Identities{Connections: connections, Source: changed}, secret: namedIdentity, wantErr: `the identity connection "billing" is for gcp, and the secret is one of aws`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry()
			registry.Register("aws", &fakeIdentityResolver{})
			value, err := registry.Resolve(WithIdentities(t.Context(), tt.identities),
				secretref.Ref{Name: "DB", Provider: "aws", Key: "db", Identity: tt.secret})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, value)
		})
	}
}
