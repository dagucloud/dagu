// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// connectionCodec converts connection records to and from their stored
// form, encrypting secrets with encryptor.
type connectionCodec struct {
	encryptor *crypto.Encryptor
}

type appRecord struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Provider        connection.Provider   `json:"provider"`
	Kind            connection.AppKind    `json:"kind"`
	ClientID        string                `json:"client_id"`
	ClientSecretEnc string                `json:"client_secret_enc,omitempty"`
	ClientType      connection.ClientType `json:"client_type"`
	CallbackURI     string                `json:"callback_uri,omitempty"`
	Agent           bool                  `json:"agent,omitempty"`
	Endpoints       *endpointsRecord      `json:"endpoints,omitempty"`
	DisablePKCE     bool                  `json:"pkce_disabled,omitempty"`
	AuthParams      map[string]string     `json:"authorization_params,omitempty"`
	TokenAuth       connection.TokenAuth  `json:"token_auth,omitempty"`
	Status          connection.AppStatus  `json:"status"`
	StatusReason    string                `json:"status_reason,omitempty"`
	CreatedAt       time.Time             `json:"created_at"`
	UpdatedAt       time.Time             `json:"updated_at"`

	// Model holds a shared key's preset and origins, which are no secret.
	Model *modelRecord `json:"model,omitempty"`
	// ModelCredentialEnc is a shared key's modelCredentialRecord, encrypted
	// as a connection's is.
	ModelCredentialEnc string `json:"model_credential_enc,omitempty"`
	Generation         int64  `json:"generation,omitempty"`
	SharedWithAll      bool   `json:"shared_with_all,omitempty"`
}

type endpointsRecord struct {
	Authorize string `json:"authorize,omitempty"`
	Token     string `json:"token,omitempty"`
	Revoke    string `json:"revoke,omitempty"`
	Device    string `json:"device,omitempty"`
	Issuer    string `json:"issuer,omitempty"`
	// IssuerInResponse is set only for an issuer that RFC 9207 binds.
	IssuerInResponse bool `json:"issuer_in_response,omitempty"`
}

type connectionRecord struct {
	ID string `json:"id"`
	// Namespace keeps the JSON name of the records that the v3.0 migration
	// moves into their namespace.
	Namespace        string              `json:"workspace,omitempty"`
	Name             string              `json:"name"`
	Provider         connection.Provider `json:"provider"`
	App              string              `json:"app"`
	Grant            connection.Grant    `json:"grant"`
	Services         []serviceRecord     `json:"services,omitempty"`
	Scopes           []string            `json:"scopes,omitempty"`
	BoundHosts       []string            `json:"bound_hosts,omitempty"`
	Resource         string              `json:"resource,omitempty"`
	AllowTokenExport bool                `json:"allow_token_export,omitempty"`
	Model            *modelRecord        `json:"model,omitempty"`
	Identity         *ir.IdentityTarget  `json:"identity,omitempty"`
	Holder           connection.Holder   `json:"holder"`
	CloudAccount     string              `json:"cloud_account,omitempty"`
	CreatedAt        time.Time           `json:"created_at"`
	UpdatedAt        time.Time           `json:"updated_at"`
}

// modelRecord holds the origins of a model connection's base URLs and
// models URL, which are no secret. The full URLs are in its encrypted
// credential.
type modelRecord struct {
	Preset        string                                      `json:"preset"`
	Protocols     map[connection.Protocol]modelProtocolRecord `json:"protocols"`
	AllowedModels []string                                    `json:"allowed_models,omitempty"`
	CustomModels  *customModelsRecord                         `json:"custom_models,omitempty"`
}

type customModelsRecord struct {
	Protocol connection.Protocol `json:"protocol"`
	Origin   string              `json:"origin"`
}

type modelProtocolRecord struct {
	Origin string          `json:"origin"`
	Auth   connection.Auth `json:"auth"`
}

type serviceRecord struct {
	Name   string            `json:"name"`
	Access connection.Access `json:"access"`
}

type tokenStateRecord struct {
	ConnectionID string `json:"connection_id"`
	tokensRecord
	Status       connection.TokenStatus `json:"status"`
	StatusReason string                 `json:"status_reason,omitempty"`
	Generation   int64                  `json:"generation"`
	Session      *sessionRecord         `json:"session,omitempty"`
	// ConfirmedSession is a session ID, which is no secret once the
	// session is confirmed.
	ConfirmedSession string    `json:"confirmed_session,omitempty"`
	RefreshedAt      time.Time `json:"refreshed_at,omitzero"`
	// RefreshErrors hold provider errors, which carry no secret.
	RefreshErrors map[string]refreshErrorRecord `json:"refresh_errors,omitempty"`
	// ImportHash is a one-way hash of a refresh token, not the token.
	ImportHash string `json:"import_hash,omitempty"`
	// ModelCredentialEnc is a modelCredentialRecord, encrypted as a whole:
	// each base URL and the models URL past its origin can hold a secret,
	// as the key does.
	ModelCredentialEnc string `json:"model_credential_enc,omitempty"`
	// StaticCredentialEnc is a staticCredentialRecord, encrypted as a
	// whole: the resource past its host can hold a secret, as the values
	// do.
	StaticCredentialEnc string `json:"static_credential_enc,omitempty"`
}

type staticCredentialRecord struct {
	Resource  string            `json:"resource"`
	Token     string            `json:"token,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitzero"`
	// ReplacesRejected is absent for a credential of an older version.
	ReplacesRejected bool `json:"replaces_rejected,omitempty"`
}

type modelCredentialRecord struct {
	Key          string                                      `json:"key,omitempty"`
	Endpoints    map[connection.Protocol]modelEndpointRecord `json:"endpoints"`
	KeyUpdatedAt time.Time                                   `json:"key_updated_at,omitzero"`
	ModelsURL    *modelsURLRecord                            `json:"models_url,omitempty"`
}

type modelsURLRecord struct {
	URL      string              `json:"url"`
	Protocol connection.Protocol `json:"protocol"`
}

type modelEndpointRecord struct {
	BaseURL string          `json:"base_url"`
	Auth    connection.Auth `json:"auth"`
}

type refreshErrorRecord struct {
	Reason   string `json:"reason,omitempty"`
	Failures int64  `json:"failures"`
}

type tokensRecord struct {
	Account               string                       `json:"account,omitempty"`
	AccountID             string                       `json:"account_id,omitempty"`
	RefreshTokenEnc       string                       `json:"refresh_token_enc,omitempty"`
	RefreshTokenExpiresAt time.Time                    `json:"refresh_token_expires_at,omitzero"`
	AccessTokens          map[string]accessTokenRecord `json:"access_tokens,omitempty"`
	GrantedScopes         []string                     `json:"granted_scopes,omitempty"`
}

type accessTokenRecord struct {
	TokenEnc  string    `json:"token_enc"`
	ExpiresAt time.Time `json:"expires_at"`
	IssuedAt  time.Time `json:"issued_at,omitzero"`
	Scopes    []string  `json:"scopes,omitempty"`
}

type sessionRecord struct {
	ID        string                  `json:"id"`
	User      string                  `json:"user,omitempty"`
	Phase     connection.SessionPhase `json:"phase"`
	ExpiresAt time.Time               `json:"expires_at"`
	ClaimedAt time.Time               `json:"claimed_at,omitzero"`
	Reason    string                  `json:"reason,omitempty"`
	Tokens    tokensRecord            `json:"tokens,omitzero"`
	// Probes hold provider errors, which carry no secret.
	Probes []probeRecord `json:"probes,omitempty"`
	// Duplicates are connection names, which are no secret.
	Duplicates []string `json:"duplicates,omitempty"`
}

type probeRecord struct {
	Service string `json:"service"`
	Error   string `json:"error,omitempty"`
}

type catalogRecord struct {
	ConnectionID string       `json:"connection_id"`
	Service      string       `json:"service"`
	ListedAt     time.Time    `json:"listed_at"`
	Generation   int64        `json:"generation,omitempty"`
	Tools        []toolRecord `json:"tools"`
}

// modelCatalogRecord sits among the tool catalogs of its connection, so a
// connection's delete removes it with them. A shared key's sits apart, under
// the key.
type modelCatalogRecord struct {
	// ConnectionID is the ID of the connection, or of the shared key, that
	// the catalog belongs to.
	ConnectionID string               `json:"connection_id"`
	Models       []catalogModelRecord `json:"models"`
	Truncated    bool                 `json:"truncated,omitempty"`
	RefreshedAt  time.Time            `json:"refreshed_at,omitzero"`
	Error        string               `json:"error,omitempty"`
	ErrorAt      time.Time            `json:"error_at,omitzero"`
	Generation   int64                `json:"generation,omitempty"`
}

type catalogModelRecord struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name,omitempty"`
	Efforts     []string `json:"efforts,omitempty"`
}

type toolRecord struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Hash        string          `json:"hash"`
}

func (c connectionCodec) appToRecord(app *connection.App) (*appRecord, error) {
	secret, err := c.encrypt(app.ClientSecret)
	if err != nil {
		return nil, err
	}
	rec := &appRecord{
		ID:              app.ID,
		Name:            app.Name,
		Provider:        app.Provider,
		Kind:            app.Kind,
		ClientID:        app.ClientID,
		ClientSecretEnc: secret,
		ClientType:      app.ClientType,
		CallbackURI:     app.CallbackURI,
		Agent:           app.Agent,
		DisablePKCE:     app.DisablePKCE,
		AuthParams:      maps.Clone(app.AuthorizationParams),
		TokenAuth:       app.TokenAuth,
		Status:          app.Status,
		StatusReason:    app.StatusReason,
		CreatedAt:       app.CreatedAt,
		UpdatedAt:       app.UpdatedAt,
	}
	if e := app.Endpoints; e != nil {
		rec.Endpoints = &endpointsRecord{
			Authorize: e.Authorize, Token: e.Token, Revoke: e.Revoke, Device: e.Device,
			Issuer: e.Issuer, IssuerInResponse: e.IssuerInResponse,
		}
	}
	rec.Model, rec.Generation, rec.SharedWithAll = modelToRecord(app.Model), app.Generation, app.SharedWithAll
	if rec.ModelCredentialEnc, err = c.modelCredentialToRecord(app.ModelCredential); err != nil {
		return nil, err
	}
	return rec, nil
}

func (c connectionCodec) appFromRecord(rec *appRecord) (*connection.App, error) {
	secret, err := c.decrypt(rec.ClientSecretEnc)
	if err != nil {
		return nil, err
	}
	app := &connection.App{
		ID:                  rec.ID,
		Name:                rec.Name,
		Provider:            rec.Provider,
		Kind:                rec.Kind,
		ClientID:            rec.ClientID,
		ClientSecret:        secret,
		ClientType:          rec.ClientType,
		CallbackURI:         rec.CallbackURI,
		Agent:               rec.Agent,
		DisablePKCE:         rec.DisablePKCE,
		TokenAuth:           rec.TokenAuth,
		AuthorizationParams: maps.Clone(rec.AuthParams),
		Status:              rec.Status,
		StatusReason:        rec.StatusReason,
		CreatedAt:           rec.CreatedAt,
		UpdatedAt:           rec.UpdatedAt,
	}
	if e := rec.Endpoints; e != nil {
		app.Endpoints = &connection.Endpoints{
			Authorize: e.Authorize, Token: e.Token, Revoke: e.Revoke, Device: e.Device,
			Issuer: e.Issuer, IssuerInResponse: e.IssuerInResponse,
		}
	}
	app.Model, app.Generation, app.SharedWithAll = modelFromRecord(rec.Model), rec.Generation, rec.SharedWithAll
	if app.ModelCredential, err = c.modelCredentialFromRecord(rec.ModelCredentialEnc); err != nil {
		return nil, err
	}
	return app, nil
}

func connectionToRecord(conn *connection.Connection) *connectionRecord {
	rec := &connectionRecord{
		ID:               conn.ID,
		Namespace:        conn.Namespace,
		Name:             conn.Name,
		Provider:         conn.Provider,
		App:              conn.App,
		Grant:            conn.Grant,
		Scopes:           conn.Scopes,
		BoundHosts:       conn.BoundHosts,
		Resource:         conn.Resource,
		AllowTokenExport: conn.AllowTokenExport,
		Identity:         conn.Identity,
		Holder:           conn.Holder,
		CloudAccount:     conn.CloudAccount,
		CreatedAt:        conn.CreatedAt,
		UpdatedAt:        conn.UpdatedAt,
	}
	for _, svc := range conn.Services {
		rec.Services = append(rec.Services, serviceRecord(svc))
	}
	switch {
	case conn.Model == nil:
	case conn.App != "":
		// A connection on a shared key takes the rest from the key.
		rec.Model = &modelRecord{AllowedModels: conn.Model.AllowedModels}
	default:
		rec.Model = modelToRecord(conn.Model)
	}
	return rec
}

// modelToRecord returns the stored form of m, or nil.
func modelToRecord(m *connection.ModelSettings) *modelRecord {
	if m == nil {
		return nil
	}
	rec := &modelRecord{Preset: m.Preset, AllowedModels: m.AllowedModels}
	rec.Protocols = make(map[connection.Protocol]modelProtocolRecord, len(m.Protocols))
	for protocol, p := range m.Protocols {
		rec.Protocols[protocol] = modelProtocolRecord(p)
	}
	if cm := m.CustomModels; cm != nil {
		rec.CustomModels = &customModelsRecord{Protocol: cm.Protocol, Origin: cm.Origin}
	}
	return rec
}

// modelFromRecord returns the settings that rec holds, or nil.
func modelFromRecord(rec *modelRecord) *connection.ModelSettings {
	if rec == nil {
		return nil
	}
	m := &connection.ModelSettings{Preset: rec.Preset, AllowedModels: rec.AllowedModels}
	m.Protocols = make(map[connection.Protocol]connection.ModelProtocol, len(rec.Protocols))
	for protocol, p := range rec.Protocols {
		m.Protocols[protocol] = connection.ModelProtocol(p)
	}
	if cm := rec.CustomModels; cm != nil {
		m.CustomModels = &connection.CustomModels{Protocol: cm.Protocol, Origin: cm.Origin}
	}
	return m
}

func connectionFromRecord(rec *connectionRecord) *connection.Connection {
	conn := &connection.Connection{
		ID:               rec.ID,
		Namespace:        rec.Namespace,
		Name:             rec.Name,
		Provider:         rec.Provider,
		App:              rec.App,
		Grant:            rec.Grant,
		Scopes:           rec.Scopes,
		BoundHosts:       rec.BoundHosts,
		Resource:         rec.Resource,
		AllowTokenExport: rec.AllowTokenExport,
		Identity:         rec.Identity,
		Holder:           rec.Holder,
		CloudAccount:     rec.CloudAccount,
		CreatedAt:        rec.CreatedAt,
		UpdatedAt:        rec.UpdatedAt,
	}
	for _, svc := range rec.Services {
		conn.Services = append(conn.Services, connection.Service(svc))
	}
	conn.Model = modelFromRecord(rec.Model)
	return conn
}

func (c connectionCodec) tokenStateToRecord(state *connection.TokenState) (*tokenStateRecord, error) {
	tokens, err := c.tokensToRecord(state.Tokens)
	if err != nil {
		return nil, err
	}
	credential, err := c.modelCredentialToRecord(state.ModelCredential)
	if err != nil {
		return nil, err
	}
	static, err := c.staticCredentialToRecord(state.StaticCredential)
	if err != nil {
		return nil, err
	}
	rec := &tokenStateRecord{
		ConnectionID:        state.ConnectionID,
		tokensRecord:        tokens,
		Status:              state.Status,
		StatusReason:        state.StatusReason,
		Generation:          state.Generation,
		RefreshedAt:         state.RefreshedAt,
		ConfirmedSession:    state.ConfirmedSession,
		ImportHash:          state.ImportHash,
		ModelCredentialEnc:  credential,
		StaticCredentialEnc: static,
	}
	for resource, e := range state.RefreshErrors {
		if rec.RefreshErrors == nil {
			rec.RefreshErrors = make(map[string]refreshErrorRecord, len(state.RefreshErrors))
		}
		rec.RefreshErrors[resource] = refreshErrorRecord(e)
	}
	if s := state.Session; s != nil {
		sessionTokens, err := c.tokensToRecord(s.Tokens)
		if err != nil {
			return nil, err
		}
		rec.Session = &sessionRecord{
			ID:        s.ID,
			User:      s.User,
			Phase:     s.Phase,
			ExpiresAt: s.ExpiresAt,
			ClaimedAt: s.ClaimedAt,
			Reason:    s.Reason,
			Tokens:    sessionTokens,
		}
		for _, p := range s.Probes {
			rec.Session.Probes = append(rec.Session.Probes, probeRecord(p))
		}
		rec.Session.Duplicates = s.Duplicates
	}
	return rec, nil
}

func (c connectionCodec) tokenStateFromRecord(rec *tokenStateRecord) (*connection.TokenState, error) {
	tokens, err := c.tokensFromRecord(rec.tokensRecord)
	if err != nil {
		return nil, err
	}
	credential, err := c.modelCredentialFromRecord(rec.ModelCredentialEnc)
	if err != nil {
		return nil, err
	}
	static, err := c.staticCredentialFromRecord(rec.StaticCredentialEnc)
	if err != nil {
		return nil, err
	}
	state := &connection.TokenState{
		ConnectionID:     rec.ConnectionID,
		Tokens:           tokens,
		Status:           rec.Status,
		StatusReason:     rec.StatusReason,
		Generation:       rec.Generation,
		RefreshedAt:      rec.RefreshedAt,
		ConfirmedSession: rec.ConfirmedSession,
		ImportHash:       rec.ImportHash,
		ModelCredential:  credential,
		StaticCredential: static,
	}
	for resource, e := range rec.RefreshErrors {
		if state.RefreshErrors == nil {
			state.RefreshErrors = make(map[string]connection.RefreshError, len(rec.RefreshErrors))
		}
		state.RefreshErrors[resource] = connection.RefreshError(e)
	}
	if s := rec.Session; s != nil {
		sessionTokens, err := c.tokensFromRecord(s.Tokens)
		if err != nil {
			return nil, err
		}
		state.Session = &connection.Session{
			ID:        s.ID,
			User:      s.User,
			Phase:     s.Phase,
			ExpiresAt: s.ExpiresAt,
			ClaimedAt: s.ClaimedAt,
			Reason:    s.Reason,
			Tokens:    sessionTokens,
		}
		for _, p := range s.Probes {
			state.Session.Probes = append(state.Session.Probes, connection.Probe(p))
		}
		state.Session.Duplicates = s.Duplicates
	}
	return state, nil
}

func (c connectionCodec) tokensToRecord(tokens connection.Tokens) (tokensRecord, error) {
	refresh, err := c.encrypt(tokens.RefreshToken)
	if err != nil {
		return tokensRecord{}, err
	}
	rec := tokensRecord{
		Account:               tokens.Account,
		AccountID:             tokens.AccountID,
		RefreshTokenEnc:       refresh,
		RefreshTokenExpiresAt: tokens.RefreshTokenExpiresAt,
		GrantedScopes:         tokens.GrantedScopes,
	}
	for resource, token := range tokens.AccessTokens {
		enc, err := c.encrypt(token.Token)
		if err != nil {
			return tokensRecord{}, err
		}
		if rec.AccessTokens == nil {
			rec.AccessTokens = make(map[string]accessTokenRecord, len(tokens.AccessTokens))
		}
		rec.AccessTokens[resource] = accessTokenRecord{TokenEnc: enc, ExpiresAt: token.ExpiresAt, IssuedAt: token.IssuedAt, Scopes: token.Scopes}
	}
	return rec, nil
}

func (c connectionCodec) tokensFromRecord(rec tokensRecord) (connection.Tokens, error) {
	refresh, err := c.decrypt(rec.RefreshTokenEnc)
	if err != nil {
		return connection.Tokens{}, err
	}
	tokens := connection.Tokens{
		Account:               rec.Account,
		AccountID:             rec.AccountID,
		RefreshToken:          refresh,
		RefreshTokenExpiresAt: rec.RefreshTokenExpiresAt,
		GrantedScopes:         rec.GrantedScopes,
	}
	for resource, token := range rec.AccessTokens {
		plain, err := c.decrypt(token.TokenEnc)
		if err != nil {
			return connection.Tokens{}, err
		}
		if tokens.AccessTokens == nil {
			tokens.AccessTokens = make(map[string]connection.AccessToken, len(rec.AccessTokens))
		}
		tokens.AccessTokens[resource] = connection.AccessToken{Token: plain, ExpiresAt: token.ExpiresAt, IssuedAt: token.IssuedAt, Scopes: token.Scopes}
	}
	return tokens, nil
}

func (c connectionCodec) modelCredentialToRecord(cred *connection.ModelCredential) (string, error) {
	if cred == nil {
		return "", nil
	}
	rec := modelCredentialRecord{
		Key:          cred.Key,
		Endpoints:    make(map[connection.Protocol]modelEndpointRecord, len(cred.Endpoints)),
		KeyUpdatedAt: cred.KeyUpdatedAt,
	}
	if m := cred.ModelsURL; m.URL != "" {
		rec.ModelsURL = new(modelsURLRecord(m))
	}
	for protocol, e := range cred.Endpoints {
		rec.Endpoints[protocol] = modelEndpointRecord(e)
	}
	plain, err := json.Marshal(rec)
	if err != nil {
		return "", fmt.Errorf("connection store: encode model credential: %w", err)
	}
	return c.encrypt(string(plain))
}

func (c connectionCodec) modelCredentialFromRecord(encoded string) (*connection.ModelCredential, error) {
	plain, err := c.decrypt(encoded)
	if err != nil || plain == "" {
		return nil, err
	}
	var rec modelCredentialRecord
	if err := json.Unmarshal([]byte(plain), &rec); err != nil {
		return nil, fmt.Errorf("connection store: decode model credential: %w", err)
	}
	cred := &connection.ModelCredential{
		Key:          rec.Key,
		Endpoints:    make(map[connection.Protocol]connection.ModelEndpoint, len(rec.Endpoints)),
		KeyUpdatedAt: rec.KeyUpdatedAt,
	}
	if m := rec.ModelsURL; m != nil {
		cred.ModelsURL = connection.CustomModelsURL(*m)
	}
	for protocol, e := range rec.Endpoints {
		cred.Endpoints[protocol] = connection.ModelEndpoint(e)
	}
	return cred, nil
}

func (c connectionCodec) staticCredentialToRecord(cred *connection.StaticCredential) (string, error) {
	if cred == nil {
		return "", nil
	}
	plain, err := json.Marshal(staticCredentialRecord{
		Resource:         cred.Resource,
		Token:            cred.Token,
		Headers:          cred.Headers,
		UpdatedAt:        cred.UpdatedAt,
		ReplacesRejected: cred.ReplacesRejected,
	})
	if err != nil {
		return "", fmt.Errorf("connection store: encode static credential: %w", err)
	}
	return c.encrypt(string(plain))
}

func (c connectionCodec) staticCredentialFromRecord(encoded string) (*connection.StaticCredential, error) {
	plain, err := c.decrypt(encoded)
	if err != nil || plain == "" {
		return nil, err
	}
	var rec staticCredentialRecord
	if err := json.Unmarshal([]byte(plain), &rec); err != nil {
		return nil, fmt.Errorf("connection store: decode static credential: %w", err)
	}
	return &connection.StaticCredential{
		Resource:         rec.Resource,
		Token:            rec.Token,
		Headers:          rec.Headers,
		UpdatedAt:        rec.UpdatedAt,
		ReplacesRejected: rec.ReplacesRejected,
	}, nil
}

func catalogToRecord(connectionID string, catalog *connection.Catalog) *catalogRecord {
	rec := &catalogRecord{
		ConnectionID: connectionID,
		Service:      catalog.Service,
		ListedAt:     catalog.ListedAt,
		Generation:   catalog.Generation,
		Tools:        make([]toolRecord, 0, len(catalog.Tools)),
	}
	for _, tool := range catalog.Tools {
		// Schemas are kept canonical, so what Catalog reads back equals
		// what SaveCatalog returns, and the hash covers the stored bytes.
		stored := toolRecord{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: canonicalJSON(tool.InputSchema),
			Annotations: canonicalJSON(tool.Annotations),
		}
		stored.Hash = toolHash(stored)
		rec.Tools = append(rec.Tools, stored)
	}
	return rec
}

func catalogFromRecord(rec *catalogRecord) *connection.Catalog {
	catalog := &connection.Catalog{Service: rec.Service, ListedAt: rec.ListedAt, Generation: rec.Generation, Tools: make([]connection.Tool, 0, len(rec.Tools))}
	for _, tool := range rec.Tools {
		catalog.Tools = append(catalog.Tools, connection.Tool(tool))
	}
	return catalog
}

func modelCatalogToRecord(connectionID string, catalog *connection.ModelCatalog) *modelCatalogRecord {
	rec := &modelCatalogRecord{
		ConnectionID: connectionID,
		Models:       make([]catalogModelRecord, len(catalog.Models)),
		Truncated:    catalog.Truncated,
		RefreshedAt:  catalog.RefreshedAt,
		Error:        catalog.Error,
		ErrorAt:      catalog.ErrorAt,
		Generation:   catalog.Generation,
	}
	for i, m := range catalog.Models {
		rec.Models[i] = catalogModelRecord(m)
	}
	return rec
}

func modelCatalogFromRecord(rec *modelCatalogRecord) *connection.ModelCatalog {
	catalog := &connection.ModelCatalog{
		Models:      make([]connection.Model, len(rec.Models)),
		Truncated:   rec.Truncated,
		RefreshedAt: rec.RefreshedAt,
		Error:       rec.Error,
		ErrorAt:     rec.ErrorAt,
		Generation:  rec.Generation,
	}
	for i, m := range rec.Models {
		catalog.Models[i] = connection.Model(m)
	}
	return catalog
}

// toolHash covers the parts of a tool that change what a caller of it
// agrees to. Its JSON is canonical, so a listing that differs only in
// whitespace or key order hashes the same, and each part is
// length-prefixed, so no two tools share an encoding.
func toolHash(tool toolRecord) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(tool.Description), tool.InputSchema, tool.Annotations} {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalJSON re-encodes raw with sorted object keys, keeping numbers as
// written. Input that is not JSON is returned as is.
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return canonical
}

// encrypt leaves an empty value empty, so an absent secret stays absent.
func (c connectionCodec) encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	enc, err := c.encryptor.Encrypt(plaintext)
	if err != nil {
		return "", fmt.Errorf("connection store: encrypt: %w", err)
	}
	return enc, nil
}

func (c connectionCodec) decrypt(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	plain, err := c.encryptor.Decrypt(encoded)
	if err != nil {
		return "", fmt.Errorf("connection store: decrypt: %w", err)
	}
	return plain, nil
}
