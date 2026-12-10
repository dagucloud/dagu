// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package oauth2test runs an OAuth 2.0 server on loopback for tests. It
// serves the authorization code grant with PKCE, the device authorization
// grant (RFC 8628), refresh with rotated refresh tokens, client
// credentials, revocation (RFC 7009), its metadata (RFC 8414), and dynamic
// client registration (RFC 7591), and can return an OpenID Connect ID
// token.
package oauth2test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// AuthStyle is how the server requires a client to send its secret.
type AuthStyle string

const (
	// AuthAny takes the secret with HTTP Basic or in the form.
	AuthAny AuthStyle = ""
	// AuthBasic takes the secret only with HTTP Basic.
	AuthBasic AuthStyle = "basic"
	// AuthForm takes the secret only in the form.
	AuthForm AuthStyle = "form"
)

// Options configure a Server.
type Options struct {
	// ClientID and ClientSecret name the one client the server knows. An
	// empty secret makes it a public client.
	ClientID     string
	ClientSecret string
	Auth         AuthStyle
	// IDClaims, when set, are the claims of an ID token that the code
	// exchange and each refresh return, beside aud, which names the
	// client, as an OpenID Connect server may on a refresh.
	IDClaims map[string]any
	// ExpiresIn is each access token's lifetime in seconds. Zero issues
	// tokens without an expiry.
	ExpiresIn int
	// OnToken, when set, runs for each token request the server takes,
	// before it answers, so a test can hold the answer back.
	OnToken func(Request)
	// TLS serves HTTPS with a certificate that Certificate returns.
	TLS bool
	// Registration offers dynamic client registration at <URL>/register,
	// which issues ClientID and ClientSecret to every request.
	Registration bool
	// ClientMetadataDocuments advertises that the server takes a Client ID
	// Metadata Document's URL as a client ID.
	ClientMetadataDocuments bool
	// TokenPrefix starts every access and refresh token the server issues,
	// so a test can search output for any of them.
	TokenPrefix string
}

// Request is a token request the server answered.
type Request struct {
	GrantType string
	// Basic reports that the client sent its secret with HTTP Basic.
	Basic bool
	// Verifier is the PKCE verifier the request sent.
	Verifier string
	Scope    string
	// Resource is the resource the request named (RFC 8707).
	Resource string
}

// Server is an OAuth 2.0 server on loopback. Its endpoints are
// <URL>/authorize, <URL>/token, <URL>/revoke, <URL>/device, and, with
// Registration, <URL>/register, and its metadata is at
// <URL>/.well-known/oauth-authorization-server.
type Server struct {
	URL string

	opts    Options
	srv     *httptest.Server
	mu      sync.Mutex
	issued  int
	codes   map[string]codeGrant
	refresh map[string]bool
	// devices are keyed by device code.
	devices  map[string]*deviceGrant
	requests []Request
	// tokenCalls counts the token requests received, refused ones too.
	tokenCalls    int
	revoked       []string
	registrations []map[string]any
}

// codeGrant is what an authorization request left for its code.
type codeGrant struct {
	redirectURI string
	challenge   string
	scope       string
}

// deviceGrant is a device authorization that waits for the user, who
// enters userCode, and what the user answered.
type deviceGrant struct {
	userCode string
	scope    string
	// answer is empty while the user has not answered, and then approved
	// or access_denied.
	answer string
}

const (
	deviceApproved  = "approved"
	deviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"
)

// New starts a server that the test's cleanup stops.
func New(t testing.TB, opts Options) *Server {
	t.Helper()
	s := &Server{opts: opts, codes: map[string]codeGrant{}, refresh: map[string]bool{}, devices: map[string]*deviceGrant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", s.authorize)
	mux.HandleFunc("POST /device", s.device)
	mux.HandleFunc("POST /token", s.token)
	mux.HandleFunc("POST /revoke", s.revoke)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	if opts.Registration {
		mux.HandleFunc("POST /register", s.register)
	}
	if opts.TLS {
		s.srv = httptest.NewTLSServer(mux)
	} else {
		s.srv = httptest.NewServer(mux)
	}
	t.Cleanup(s.srv.Close)
	s.URL = s.srv.URL
	return s
}

// AuthorizeURL, TokenURL, and RevokeURL are the server's endpoints.
func (s *Server) AuthorizeURL() string { return s.URL + "/authorize" }
func (s *Server) TokenURL() string     { return s.URL + "/token" }
func (s *Server) RevokeURL() string    { return s.URL + "/revoke" }

// DeviceURL is the server's device authorization endpoint.
func (s *Server) DeviceURL() string { return s.URL + "/device" }

// AnswerDevice answers the device authorization whose user code is
// userCode as its user would: approved, or denied with access_denied.
func (s *Server) AnswerDevice(t testing.TB, userCode string, approve bool) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.devices {
		if g.userCode == userCode {
			g.answer = "access_denied"
			if approve {
				g.answer = deviceApproved
			}
			return
		}
	}
	t.Fatalf("oauth2test: no device authorization has user code %q", userCode)
}

// Certificate returns the certificate of a TLS server, or nil.
func (s *Server) Certificate() *x509.Certificate {
	return s.srv.Certificate()
}

// Registrations returns the client metadata of each registration request,
// in order.
func (s *Server) Registrations() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.registrations)
}

// Consent consents as a browser would at authorizationURL, and returns the
// URL the browser lands on: the redirect URI with the code and the state.
func (s *Server) Consent(t testing.TB, authorizationURL string) string {
	t.Helper()
	client := *s.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, authorizationURL, nil)
	if err != nil {
		t.Fatalf("oauth2test: consent: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("oauth2test: consent: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("oauth2test: consent answered HTTP %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

// Grant returns a new refresh token that the server accepts, as a consent
// made outside Dagu leaves one.
func (s *Server) Grant() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issued++
	rt := s.opts.TokenPrefix + "rt-" + strconv.Itoa(s.issued)
	s.refresh[rt] = true
	return rt
}

// Requests returns the token requests the server answered, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// TokenCalls returns how many token requests the server received, also
// those it refused before answering.
func (s *Server) TokenCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenCalls
}

// Revoked returns the tokens revoked so far, in order.
func (s *Server) Revoked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.revoked)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("client_id") != s.opts.ClientID || q.Get("response_type") != "code" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	if q.Get("code_challenge") != "" && q.Get("code_challenge_method") != "S256" {
		http.Error(w, "only S256 is supported", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.issued++
	code := "code-" + strconv.Itoa(s.issued)
	s.codes[code] = codeGrant{redirectURI: redirect.String(), challenge: q.Get("code_challenge"), scope: q.Get("scope")}
	s.mu.Unlock()
	back := redirect.Query()
	back.Set("code", code)
	back.Set("state", q.Get("state"))
	redirect.RawQuery = back.Encode()
	// An authorization endpoint redirects to the client's redirect URI by
	// design, and this server serves tests only.
	http.Redirect(w, r, redirect.String(), http.StatusFound) //nolint:gosec // Redirecting to the client is the endpoint's job.
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.tokenCalls++
	s.mu.Unlock()
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	basic, ok := s.authenticate(r)
	if !ok {
		refuseClient(w, r)
		return
	}
	req := Request{
		GrantType: r.PostForm.Get("grant_type"), Basic: basic, Verifier: r.PostForm.Get("code_verifier"),
		Scope: r.PostForm.Get("scope"), Resource: r.PostForm.Get("resource"),
	}
	if s.opts.OnToken != nil {
		s.opts.OnToken(req)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	switch req.GrantType {
	case "authorization_code":
		g, ok := s.codes[r.PostForm.Get("code")]
		delete(s.codes, r.PostForm.Get("code"))
		if !ok || g.redirectURI != r.PostForm.Get("redirect_uri") || !verifies(g.challenge, req.Verifier) {
			reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		body := s.issue(g.scope, true)
		if s.opts.IDClaims != nil {
			body["id_token"] = s.idToken()
		}
		reply(w, http.StatusOK, body)
	case "refresh_token":
		rt := r.PostForm.Get("refresh_token")
		if !s.refresh[rt] {
			reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		// The server rotates refresh tokens: the one used ends.
		delete(s.refresh, rt)
		body := s.issue(req.Scope, true)
		if s.opts.IDClaims != nil {
			body["id_token"] = s.idToken()
		}
		reply(w, http.StatusOK, body)
	case "client_credentials":
		reply(w, http.StatusOK, s.issue(req.Scope, false))
	case deviceGrantType:
		code := r.PostForm.Get("device_code")
		g, ok := s.devices[code]
		switch {
		case !ok:
			reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
		case g.answer == "":
			reply(w, http.StatusBadRequest, map[string]any{"error": "authorization_pending"})
		case g.answer != deviceApproved:
			delete(s.devices, code)
			reply(w, http.StatusBadRequest, map[string]any{"error": g.answer})
		default:
			delete(s.devices, code)
			body := s.issue(g.scope, true)
			if s.opts.IDClaims != nil {
				body["id_token"] = s.idToken()
			}
			reply(w, http.StatusOK, body)
		}
	default:
		reply(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
	}
}

// device answers a device authorization request (RFC 8628, section 3.2),
// asking the client to poll once a second.
func (s *Server) device(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	if _, ok := s.authenticate(r); !ok {
		refuseClient(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issued++
	n := strconv.Itoa(s.issued)
	userCode := "USER-" + n
	s.devices["dc-"+n] = &deviceGrant{userCode: userCode, scope: r.PostForm.Get("scope")}
	reply(w, http.StatusOK, map[string]any{
		"device_code":               "dc-" + n,
		"user_code":                 userCode,
		"verification_uri":          s.URL + "/activate",
		"verification_uri_complete": s.URL + "/activate?user_code=" + userCode,
		"expires_in":                600,
		"interval":                  1,
	})
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, ok := s.authenticate(r); !ok {
		refuseClient(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := r.PostForm.Get("token")
	s.revoked = append(s.revoked, token)
	delete(s.refresh, token)
	w.WriteHeader(http.StatusOK)
}

// metadata answers the server's authorization server metadata (RFC 8414).
func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	body := map[string]any{
		"issuer":                                s.URL,
		"authorization_endpoint":                s.AuthorizeURL(),
		"token_endpoint":                        s.TokenURL(),
		"revocation_endpoint":                   s.RevokeURL(),
		"response_types_supported":              []string{"code"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"read", "offline_access"},
		"client_id_metadata_document_supported": s.opts.ClientMetadataDocuments,
	}
	if s.opts.Registration {
		body["registration_endpoint"] = s.URL + "/register"
	}
	reply(w, http.StatusOK, body)
}

// register registers a client (RFC 7591), recording its metadata, and
// issues the server's one client.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var meta map[string]any
	if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": "invalid_client_metadata"})
		return
	}
	s.mu.Lock()
	s.registrations = append(s.registrations, meta)
	s.mu.Unlock()
	body := maps.Clone(meta)
	body["client_id"] = s.opts.ClientID
	if s.opts.ClientSecret != "" {
		body["client_secret"] = s.opts.ClientSecret
	}
	reply(w, http.StatusCreated, body)
}

// refuseClient answers invalid_client, quoting the credentials r sent, as a
// careless server might, so that a test sees whether the client hides its
// secret in what it reports.
func refuseClient(w http.ResponseWriter, r *http.Request) {
	id, secret, _ := r.BasicAuth()
	if id == "" {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	reply(w, http.StatusUnauthorized, map[string]any{
		"error":             "invalid_client",
		"error_description": "client " + id + " with secret " + secret + " is not accepted",
	})
}

// authenticate checks the client of r as the server's AuthStyle requires,
// and reports whether it sent its secret with HTTP Basic.
func (s *Server) authenticate(r *http.Request) (basic, ok bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	switch {
	case basic && s.opts.Auth == AuthForm, !basic && secret != "" && s.opts.Auth == AuthBasic:
		return basic, false
	}
	return basic, id == s.opts.ClientID && secret == s.opts.ClientSecret
}

// issue returns a token response for scope, with a new refresh token when
// withRefresh is set. The caller holds s.mu.
func (s *Server) issue(scope string, withRefresh bool) map[string]any {
	s.issued++
	n := strconv.Itoa(s.issued)
	body := map[string]any{"access_token": s.opts.TokenPrefix + "at-" + n, "token_type": "Bearer"}
	if scope != "" {
		body["scope"] = scope
	}
	if s.opts.ExpiresIn > 0 {
		body["expires_in"] = s.opts.ExpiresIn
	}
	if withRefresh {
		rt := s.opts.TokenPrefix + "rt-" + n
		s.refresh[rt] = true
		body["refresh_token"] = rt
	}
	return body
}

// idToken returns an unsigned JWT of the server's ID claims, which a
// client that took it from the token endpoint over TLS may accept.
func (s *Server) idToken() string {
	claims := map[string]any{"aud": s.opts.ClientID}
	maps.Copy(claims, s.opts.IDClaims)
	header, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	return strings.Join([]string{enc.EncodeToString(header), enc.EncodeToString(payload), ""}, ".")
}

// verifies reports whether verifier answers challenge (RFC 7636, S256). A
// request without a challenge must send no verifier.
func verifies(challenge, verifier string) bool {
	if challenge == "" {
		return verifier == ""
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

func reply(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
