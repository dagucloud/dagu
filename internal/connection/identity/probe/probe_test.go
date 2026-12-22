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
	issuer       = "https://dagu.example.com/oidc"
	rotateNow    = "dagu identity rotate --activate --now"
	roleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	sessionARN   = "arn:aws:sts::111122223333:assumed-role/dagu-backup/dagu-identity-test"
	poolProvider = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
	clientID     = "00001111-aaaa-2222-bbbb-3333cccc4444"
	vaultToken   = "hvs.session-token"
)

// provider is a fake STS, Entra ID, and Vault. It takes only a token that the
// server's published keys verify, and keeps the claims of the last one.
type provider struct {
	t    *testing.T
	keys identity.KeyStore
	// refuse makes it refuse every token and echo it, as a careless proxy
	// does.
	refuse bool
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
		Server: identity.Server{ID: serverID, IssuerSetting: issuer},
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
		principal string
		requests  []string
	}{
		"AWS": {
			awsTarget(), namespaceSubject + ":test:target", "sts.amazonaws.com", sessionARN,
			[]string{"AssumeRoleWithWebIdentity", "GetCallerIdentity"},
		},
		"GCP": {
			ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: poolProvider}},
			namespaceSubject + ":test:target", "https://iam.googleapis.com/" + poolProvider, poolProvider,
			[]string{"/v1/token"},
		},
		"Azure": {
			ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "contoso.example", ClientID: clientID}},
			namespaceSubject, "api://AzureADTokenExchange", clientID,
			[]string{"/contoso.example/oauth2/v2.0/token"},
		},
		"OIDC": {
			ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example", Scope: ir.IdentityScopeServer},
			"server:" + serverID, "https://api.example", "", nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			result, err := newProber(t, fake, 0).Test(t.Context(), probe.Request{Target: tt.target, Name: "target", Namespace: "ops"})
			require.NoError(t, err)
			assert.Empty(t, result.Failure)
			assert.Equal(t, tt.principal, result.Principal)
			assert.Equal(t, []string{issuer, tt.subject, tt.audience}, []string{result.Issuer, result.Subject, result.Audience})
			assert.Contains(t, result.Trust, tt.subject)
			assert.Equal(t, tt.requests, fake.requests)
			if len(tt.requests) > 0 {
				assert.Equal(t, tt.subject, fake.claims["sub"])
				assert.Equal(t, "test", fake.claims["dag_source"])
				assert.Equal(t, "target", fake.claims["identity"])
				assert.Equal(t, "test:target", fake.claims["root_dag"])
			}

			// A sub of scope dag names no DAG, which a reader must know.
			notes := strings.Join(result.Notes, "\n")
			if strings.Contains(tt.subject, ":test:") {
				assert.Contains(t, notes, namespaceSubject+":dag:<path>")
			} else {
				assert.NotContains(t, notes, ":dag:")
			}
			// Only the relying party of an oidc token can say more.
			assert.Equal(t, tt.requests == nil, strings.Contains(notes, "relying party"))
		})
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
			result, err := newProber(t, fake, tt.keyAge).Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws"})
			require.NoError(t, err)
			assert.Empty(t, result.Principal)
			assert.Contains(t, result.Failure, "AssumeRoleWithWebIdentity: AccessDenied: Not authorized")
			assert.Contains(t, result.Trust, "server:"+serverID+":namespace:default:test:aws")
			assert.Equal(t, tt.noted, strings.Contains(strings.Join(result.Notes, "\n"), rotateNow))
			assert.NotContains(t, fmt.Sprintf("%+v", *result), fake.token)
		})
	}
}

// A provider that does not answer says nothing about the key.
func TestTestUnreachable(t *testing.T) {
	t.Parallel()
	prober := newProber(t, &provider{}, 0)
	prober.Clouds.Endpoints.AWSSTS = "http://127.0.0.1:1"
	result, err := prober.Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws"})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "127.0.0.1:1")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), rotateNow)

	ctx, cancel := context.WithCancel(t.Context())
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The request ends only once its body was read.
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	}))
	defer hung.Close()
	prober.Clouds.Endpoints.AWSSTS = hung.URL
	result, err = prober.Test(ctx, probe.Request{Target: awsTarget(), Name: "aws"})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "context canceled")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), rotateNow)
}

// Google would refuse a longer sub without naming its limit.
func TestTestLongGoogleSubject(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	result, err := newProber(t, fake, 0).Test(t.Context(), probe.Request{
		Target: ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: poolProvider}},
		Name:   strings.Repeat("a", 63), Namespace: "operations",
	})
	require.NoError(t, err)
	assert.Contains(t, result.Failure, "more than the 127 that Google Cloud accepts")
	assert.NotContains(t, strings.Join(result.Notes, "\n"), rotateNow)
	assert.Empty(t, fake.requests)
}

func TestTestWithoutIssuer(t *testing.T) {
	t.Parallel()
	prober := newProber(t, &provider{}, 0)
	prober.Server.IssuerSetting = identity.IssuerServer
	_, err := prober.Test(t.Context(), probe.Request{Target: awsTarget(), Name: "aws"})
	require.ErrorIs(t, err, identity.ErrNoIssuer)
}
