// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package probe_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/exchange"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	serverID     = "01900000-0000-7000-8000-000000000042"
	issuer       = "https://console.dagu.sh/oidc/servers/" + serverID
	newKey       = "may not have it yet"
	roleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	sessionARN   = "arn:aws:sts::111122223333:assumed-role/dagu-backup/dagu-identity-test"
	poolProvider = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
	clientID     = "00001111-aaaa-2222-bbbb-3333cccc4444"
	vaultToken   = "hvs.session-token"
)

var nightly = identity.DAGRef{Source: identity.DAGSourceFile, Path: "etl/nightly"}

// provider is a fake STS, Entra ID, and Vault. It takes only a token that the
// server's published keys verify, and keeps the claims of the last one.
type provider struct {
	t    *testing.T
	keys identity.KeyStore
	// refuse makes it refuse every token and echo it, as a careless proxy
	// does.
	refuse bool
	// answer replaces the answer to a login or a trade when it is set.
	answer func(http.ResponseWriter)
	// failsOnce is a call whose first request gets a 503.
	failsOnce string
	// keepsVaultTokens makes a revocation fail.
	keepsVaultTokens bool

	requests []string
	token    string
	claims   jwt.MapClaims
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	assert.NoError(p.t, err)
	form, _ := url.ParseQuery(string(body))
	call := r.URL.Path
	if action := form.Get("Action"); action != "" {
		call = action
	}
	p.requests = append(p.requests, call)

	if p.answer != nil {
		p.answer(w)
		return
	}
	if call == p.failsOnce {
		p.failsOnce = ""
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"errors":["Vault is sealed"]}`)
		return
	}
	switch call {
	case "AssumeRoleWithWebIdentity":
		p.verify(form.Get("WebIdentityToken"))
		if p.refuse {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>Not authorized: %s</Message></Error></ErrorResponse>`, p.token)
			return
		}
		_, _ = io.WriteString(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>`+
			`<AccessKeyId>ASIAEXAMPLE</AccessKeyId><SecretAccessKey>secret</SecretAccessKey><SessionToken>session</SessionToken>`+
			`<Expiration>2036-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
	case "GetCallerIdentity":
		_, _ = io.WriteString(w, `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>`+sessionARN+`</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>`)
	case "/contoso.example/oauth2/v2.0/token":
		p.verify(form.Get("client_assertion"))
		_, _ = io.WriteString(w, `{"access_token":"entra-access-token"}`)
	case "/v1/token":
		p.verify(form.Get("subject_token"))
		_, _ = io.WriteString(w, `{"access_token":"federated-access-token"}`)
	case "/v1/auth/jwt/login":
		var login struct{ JWT, Role string }
		assert.NoError(p.t, json.Unmarshal(body, &login))
		assert.Equal(p.t, "etl", login.Role)
		p.verify(login.JWT)
		_, _ = io.WriteString(w, `{"auth":{"client_token":"`+vaultToken+`","policies":["default","etl"]}}`)
	case "/v1/auth/token/revoke-self":
		assert.Equal(p.t, vaultToken, r.Header.Get("X-Vault-Token"))
		if p.keepsVaultTokens {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"errors":["permission denied"]}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		p.t.Errorf("unexpected request %s", call)
	}
}

func (p *provider) verify(token string) {
	p.token, p.claims = token, jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, p.claims, func(token *jwt.Token) (any, error) {
		keys, err := p.keys.Keys(p.t.Context())
		if err != nil {
			return nil, err
		}
		for _, key := range keys.Published(time.Now()) {
			if key.ID == token.Header["kid"] {
				return key.Public, nil
			}
		}
		return nil, fmt.Errorf("the key %v is not published", token.Header["kid"])
	})
	assert.NoError(p.t, err)
}

// newProber returns a prober whose key was created age ago and whose clouds are
// fake.
func newProber(t *testing.T, fake *provider, age time.Duration) probe.Prober {
	t.Helper()
	fake.t, fake.keys = t, &identitytest.KeyStore{}
	set, err := identity.NewKeySet(time.Now().Add(-age))
	require.NoError(t, err)
	_, err = fake.keys.CreateKeys(t.Context(), set)
	require.NoError(t, err)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return probe.Prober{
		Keys:   fake.keys,
		Server: identity.Server{ID: identitytest.ServerID(serverID), Licensed: func(context.Context) (bool, error) { return true, nil }},
		Clouds: exchange.Client{Endpoints: exchange.Endpoints{AWSSTS: server.URL, GoogleSTS: server.URL, Entra: server.URL}},
	}
}

func awsTarget() ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: roleARN}}
}

func TestTestAccepted(t *testing.T) {
	t.Parallel()
	const namespaceSubject = "server:" + serverID + ":namespace:ops"
	for name, tt := range map[string]struct {
		target    ir.IdentityTarget
		subject   string
		audience  string
		host      string
		principal string
		requests  []string
	}{
		"AWS": {
			awsTarget(), namespaceSubject + ":dag:etl/nightly", "sts.amazonaws.com", "sts.us-east-1.amazonaws.com", sessionARN,
			[]string{"AssumeRoleWithWebIdentity", "GetCallerIdentity"},
		},
		"GCP": {
			ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: poolProvider}},
			namespaceSubject + ":dag:etl/nightly", "https://iam.googleapis.com/" + poolProvider, "sts.googleapis.com", "",
			[]string{"/v1/token"},
		},
		"Azure": {
			ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "contoso.example", ClientID: clientID}},
			namespaceSubject, "api://AzureADTokenExchange", "login.microsoftonline.com", clientID,
			[]string{"/contoso.example/oauth2/v2.0/token"},
		},
		"OIDC": {
			ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example", Scope: ir.IdentityScopeServer},
			"server:" + serverID, "https://api.example", "", "", nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			result, err := newProber(t, fake, 0).Test(t.Context(), probe.Request{Target: tt.target, Name: "target", Namespace: "ops", DAG: nightly})
			require.NoError(t, err)
			assert.Empty(t, result.Failure)
			assert.Equal(t, tt.principal, result.Principal)
			assert.Equal(t, tt.host, result.Host)
			assert.Equal(t, []string{issuer, tt.subject, tt.audience}, []string{result.Issuer, result.Subject, result.Audience})
			assert.Equal(t, tt.requests, fake.requests)
			if len(tt.requests) > 0 {
				assert.Equal(t, tt.subject, fake.claims["sub"])
				assert.Equal(t, nightly.String(), fake.claims["dag"])
				assert.Equal(t, "target", fake.claims["identity"])
				assert.Equal(t, nightly.String(), fake.claims["root_dag"])
			}
			assert.Contains(t, result.Trust, tt.subject)
			// Only the relying party of an oidc token can say more.
			assert.Equal(t, tt.requests == nil, strings.Contains(strings.Join(result.Notes, "\n"), "relying party"))
		})
	}
}

// Google's token service accepts a token whose sub has no role. The result of a
// target without a service account names no principal, says so, and has the
// command that lists the roles.
func TestTestDirectAccess(t *testing.T) {
	t.Parallel()
	const member = `"principal://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/dagu/subject/server:` + serverID + `:namespace:default:dag:etl/nightly"`
	for project, argument := range map[string]string{"": "PROJECT_ID", "example-plant": "example-plant", "$(id)": "'$(id)'"} {
		target := ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: poolProvider, Project: project}}
		result, err := newProber(t, &provider{}, 0).Test(t.Context(), probe.Request{Target: target, Name: "gcp", DAG: nightly})
		require.NoError(t, err)
		assert.Empty(t, result.Failure)
		assert.Empty(t, result.Principal)
		require.Len(t, result.Notes, 3)
		assert.Contains(t, result.Notes[0], "cannot tell whether a run may do anything")
		assert.Equal(t, "gcloud projects get-iam-policy "+argument+" '--flatten=bindings[].members' "+
			"'--filter=bindings.members<="+member+" AND bindings.members>="+member+"' "+
			"'--format=value(bindings.role,bindings.condition.title)'", result.Notes[2])
	}
}

func TestTestVault(t *testing.T) {
	t.Parallel()
	for name, keepsTokens := range map[string]bool{"Revoked": false, "NotRevoked": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{keepsVaultTokens: keepsTokens}
			prober := newProber(t, fake, 0)
			vault := httptest.NewTLSServer(fake)
			defer vault.Close()
			caCert := filepath.Join(t.TempDir(), "ca.pem")
			block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: vault.Certificate().Raw})
			require.NoError(t, os.WriteFile(caCert, block, 0o600))

			result, err := prober.Test(t.Context(), probe.Request{Name: "vault", Target: ir.IdentityTarget{
				Provider: ir.IdentityProviderVault, Audience: "vault", Scope: ir.IdentityScopeNamespace,
				Vault: &ir.VaultIdentity{Address: vault.URL, Role: "etl", CACert: caCert},
			}})
			require.NoError(t, err)
			assert.Empty(t, result.Failure)
			assert.Equal(t, "the role etl with the policies default, etl", result.Principal)
			assert.Equal(t, strings.TrimPrefix(vault.URL, "https://"), result.Host)
			assert.Equal(t, "server:"+serverID+":namespace:default", result.Subject)
			assert.Equal(t, []string{"/v1/auth/jwt/login", "/v1/auth/token/revoke-self"}, fake.requests)
			notes := strings.Join(result.Notes, "\n")
			assert.NotContains(t, notes, vaultToken)
			if keepsTokens {
				assert.Contains(t, notes, "could not be revoked: vault token revocation: 403: permission denied")
			} else {
				assert.Empty(t, notes)
			}
		})
	}
}

// A test trades its token once, so it does not repeat a login that Vault fails
// to take. It repeats a revocation, since the Vault token must not outlive it.
func TestTestVaultLogsInOnce(t *testing.T) {
	t.Parallel()
	const login, revoke = "/v1/auth/jwt/login", "/v1/auth/token/revoke-self"
	for name, tt := range map[string]struct {
		failsOnce string
		requests  []string
		failure   string
	}{
		"Login":      {login, []string{login}, `vault login to role "etl" at auth/jwt/login: 503: Vault is sealed`},
		"Revocation": {revoke, []string{login, revoke, revoke}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{failsOnce: tt.failsOnce}
			prober := newProber(t, fake, 0)
			vault := httptest.NewServer(fake)
			defer vault.Close()
			result, err := prober.Test(t.Context(), probe.Request{Name: "vault", Target: ir.IdentityTarget{
				Provider: ir.IdentityProviderVault, Audience: "vault", Scope: ir.IdentityScopeNamespace,
				Vault: &ir.VaultIdentity{Address: vault.URL, Role: "etl"},
			}})
			require.NoError(t, err)
			assert.Equal(t, tt.requests, fake.requests)
			assert.Equal(t, tt.failure, result.Failure)
			assert.Empty(t, result.Notes)
		})
	}
}

// A refusal comes with the provider's words, without the token that the
// provider echoed, and points to a rotation only while the key is new.
func TestTestRefused(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		keyAge time.Duration
		noted  bool
	}{"NewKey": {time.Minute, true}, "OldKey": {2 * time.Hour, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{refuse: true}
			result, err := newProber(t, fake, tt.keyAge).Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws", DAG: nightly})
			require.NoError(t, err)
			assert.Empty(t, result.Principal)
			assert.Contains(t, result.Failure, "AssumeRoleWithWebIdentity: AccessDenied: Not authorized")
			assert.Contains(t, result.Trust, "server:"+serverID+":namespace:default:dag:etl/nightly")
			assert.Equal(t, tt.noted, strings.Contains(strings.Join(result.Notes, "\n"), newKey))
			assert.NotContains(t, fmt.Sprintf("%+v", *result), fake.token)
		})
	}
}

// Only a provider that reads the keys at the issuer, and refuses the token
// itself, may lack its key. No other failure gets the note of a new key, or, in
// its place, that of keys that Dagu Cloud did not take.
func TestTestNewKeyNote(t *testing.T) {
	t.Parallel()
	reply := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	const stsError = "<ErrorResponse><Error><Code>%s</Code><Message>no</Message></Error></ErrorResponse>"
	gcp := ir.IdentityTarget{Provider: ir.IdentityProviderGCP, Audience: "gcp", GCP: &ir.GCPIdentity{PoolProvider: poolProvider}}
	impersonating := ir.IdentityTarget{Provider: ir.IdentityProviderGCP, Audience: "gcp", GCP: &ir.GCPIdentity{
		PoolProvider: poolProvider, ServiceAccount: "loader@example-plant.iam.gserviceaccount.com",
	}}
	azure := ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "contoso.example", ClientID: clientID}}
	vault := ir.IdentityTarget{Provider: ir.IdentityProviderVault, Audience: "vault", Vault: &ir.VaultIdentity{Role: "etl"}}
	unknownPartition := awsTarget()
	unknownPartition.AWS = &ir.AWSIdentity{RoleARN: "arn:aws-iso:iam::111122223333:role/dagu-backup"}

	for name, tt := range map[string]struct {
		target ir.IdentityTarget
		answer func(http.ResponseWriter)
		noted  bool
	}{
		"AWSRefusal":       {awsTarget(), reply(http.StatusBadRequest, fmt.Sprintf(stsError, "InvalidIdentityToken")), true},
		"GCPRefusal":       {gcp, reply(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"no"}`), false},
		"AzureRefusal":     {azure, reply(http.StatusUnauthorized, `{"error":"invalid_client","error_description":"no"}`), true},
		"AWSUnavailable":   {awsTarget(), reply(http.StatusServiceUnavailable, fmt.Sprintf(stsError, "ServiceUnavailable")), false},
		"AzureUnavailable": {azure, reply(http.StatusServiceUnavailable, `{"error":"temporarily_unavailable"}`), false},
		"NotGoogle":        {gcp, reply(http.StatusForbidden, "<html>blocked</html>"), false},
		"NotVault":         {vault, reply(http.StatusForbidden, "<html>blocked</html>"), false},
		"UnknownPartition": {unknownPartition, nil, false},
		// Google accepted the token before it refused the service account.
		"ServiceAccountRefused": {impersonating, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{answer: tt.answer}
			prober := newProber(t, fake, 0)
			if tt.target.Vault != nil {
				server := httptest.NewServer(fake)
				defer server.Close()
				settings := *tt.target.Vault
				settings.Address = server.URL
				tt.target.Vault = &settings
			}
			if tt.target.Provider == ir.IdentityProviderGCP {
				denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reply(http.StatusForbidden, `{"error":{"status":"PERMISSION_DENIED","message":"no"}}`)(w)
				}))
				defer denied.Close()
				prober.Clouds.Endpoints.GoogleIAMCredentials = denied.URL
			}
			request := probe.Request{Target: tt.target, Name: "target", DAG: nightly}
			result, err := prober.Test(t.Context(), request)
			require.NoError(t, err)
			require.NotEmpty(t, result.Failure)
			notes := strings.Join(result.Notes, "\n")
			assert.Equal(t, tt.noted, strings.Contains(notes, newKey), result.Failure)
			// The command would break every token in use.
			assert.NotContains(t, notes, "rotate")
			assert.NotContains(t, result.Failure, "blocked")

			request.UploadFailure = "the license is revoked"
			result, err = prober.Test(t.Context(), request)
			require.NoError(t, err)
			notes = strings.Join(result.Notes, "\n")
			assert.Equal(t, tt.noted, strings.Contains(notes, request.UploadFailure), result.Failure)
			assert.NotContains(t, notes, newKey)
		})
	}
}

// Dagu does not trade the token of an oidc identity, so the test says what else
// it found: that its relying party may lack the keys.
func TestTestOIDCUploadFailure(t *testing.T) {
	t.Parallel()
	target := ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"}
	result, err := newProber(t, &provider{}, 0).Test(t.Context(),
		probe.Request{Target: target, Name: "oidc", DAG: nightly, UploadFailure: "the license is revoked"})
	require.NoError(t, err)
	assert.Empty(t, result.Failure)
	require.Len(t, result.Notes, 2)
	assert.Contains(t, result.Notes[1], "the license is revoked")
	assert.Contains(t, result.Notes[1], "refuses a token whose key Dagu Cloud does not serve")
}

// A provider that does not answer says nothing about the key.
func TestTestUnreachable(t *testing.T) {
	t.Parallel()
	prober := newProber(t, &provider{}, 0)
	prober.Clouds.Endpoints.AWSSTS = "http://127.0.0.1:1"
	result, err := prober.Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws", DAG: nightly})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "127.0.0.1:1")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), newKey)

	ctx, cancel := context.WithCancel(t.Context())
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The request ends only once its body was read.
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	}))
	defer hung.Close()
	prober.Clouds.Endpoints.AWSSTS = hung.URL
	result, err = prober.Test(ctx, probe.Request{Target: awsTarget(), Name: "aws", DAG: nightly})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "context canceled")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), newKey)
}

// Google would refuse a longer sub without naming its limit.
func TestTestLongGoogleSubject(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	result, err := newProber(t, fake, 0).Test(t.Context(), probe.Request{
		Target: ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: poolProvider}},
		Name:   "gcp", DAG: identity.DAGRef{Source: identity.DAGSourceFile, Path: strings.Repeat("a", 63)}, Namespace: "operations",
	})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "more than the 127 that Google Cloud accepts")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), newKey)
	assert.Empty(t, fake.requests)
}

func TestTestNotConnected(t *testing.T) {
	t.Parallel()
	prober := newProber(t, &provider{}, 0)
	prober.Server.Licensed = func(context.Context) (bool, error) { return false, nil }
	_, err := prober.Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws", DAG: nightly})
	require.ErrorIs(t, err, identity.ErrNotConnected)
}
