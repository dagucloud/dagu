// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// Protocol is the form of the HTTP API of a model provider.
type Protocol string

// The protocols of Spec 093, "Terms".
const (
	ProtocolAnthropicMessages     Protocol = "anthropic-messages"
	ProtocolOpenAIChat            Protocol = "openai-chat"
	ProtocolOpenAIResponses       Protocol = "openai-responses"
	ProtocolGeminiGenerateContent Protocol = "gemini-generate-content"
)

// protocols are the protocols of Spec 093, "Terms", in the order that
// custom offers them.
var protocols = []Protocol{
	ProtocolAnthropicMessages, ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolGeminiGenerateContent,
}

// Auth is the form of the header that carries a model connection's key.
type Auth string

// The authentication forms of Spec 093, "Fields".
const (
	AuthXAPIKey     Auth = "x-api-key"
	AuthXGoogAPIKey Auth = "x-goog-api-key" // #nosec G101 -- the name of a header, not a key.
	AuthBearer      Auth = "bearer"
)

const (
	// maxKeyBytes is the longest key, in bytes.
	maxKeyBytes = 8192
	// maxAllowedModels is the most entries allowed_models holds.
	maxAllowedModels = 1000
	// maxModelIDBytes is the longest entry of allowed_models, in bytes.
	maxModelIDBytes = 256
)

// Consumer is a way a run uses a connection. A model consumer of Spec 093
// "Choosing the Protocol", a step or a CLI that sends model requests
// through a model connection, has the protocols it accepts, in the order it
// prefers them. Any other consumer has none.
type Consumer struct {
	Name      string
	Protocols []Protocol
}

// ChatCompletion is the chat.completion step as a model consumer.
var ChatCompletion = Consumer{
	Name:      "chat.completion",
	Protocols: []Protocol{ProtocolAnthropicMessages, ProtocolOpenAIChat},
}

// IsModel reports whether c is a model consumer.
func (c Consumer) IsModel() bool {
	return len(c.Protocols) > 0
}

var (
	// ErrModelConnection refuses a model connection to every consumer but a
	// model step: no step, secrets entry, mail account, or route receives
	// its key or a token of it.
	ErrModelConnection = errors.New("a model connection serves only model steps")
	// ErrNotModelConnection refuses a connection of another provider to a
	// model consumer.
	ErrNotModelConnection = errors.New("a model step needs a model connection")
	// ErrProtocolMismatch reports a model connection that serves none of
	// its consumer's protocols: protocol_mismatch.
	ErrProtocolMismatch = errors.New("protocol_mismatch")
	// ErrConnectionRequired reports a model step that would use a CLI's own
	// sign-in or the provider keys of chat.completion where the policy
	// needs a model connection: connection_required.
	ErrConnectionRequired = errors.New("connection_required")
)

// MissingModel returns the error of a step on the model connection name
// that names no model and takes none from the DAG.
func MissingModel(name string) error {
	return fmt.Errorf("connection %q needs a model: set model, or set llm.model in the DAG beside llm.connection: %s", name, name)
}

// ModelSettings are the fields of a model connection that its record
// holds. Its key and full base URLs are in its ModelCredential.
type ModelSettings struct {
	// Preset is a preset ID, or custom. It never changes.
	Preset string
	// Protocols hold what may be shown of each protocol's endpoint.
	Protocols map[Protocol]ModelProtocol
	// AllowedModels are the model IDs that requests may name, matched
	// exactly. Empty allows every model.
	AllowedModels []string
	// CustomModels is what may be shown of the models URL of a custom
	// connection, or nil when it has none. A preset derives its models URL
	// from a base URL instead.
	CustomModels *CustomModels
	// SharedKey is set only on a connection on a shared key: what it shows
	// of the key, read with the key's preset, protocols, and models URL.
	SharedKey *SharedKey
}

// SharedKey is what a connection on a shared key shows of the key. It holds
// no secret.
type SharedKey struct {
	Name         string
	Status       AppStatus
	StatusReason string
	// KeyUpdatedAt is when the key was set.
	KeyUpdatedAt time.Time
}

// UseSharedKey gives c, a connection on app, the preset, protocols, and
// models URL of app, and what it shows of app, keeping c's allowed models.
// A connection on a shared key holds none of them in its own record.
func (c *Connection) UseSharedKey(app *App) {
	var m ModelSettings
	if c.Model != nil {
		m.AllowedModels = c.Model.AllowedModels
	}
	if app.Model != nil {
		m.Preset, m.Protocols, m.CustomModels = app.Model.Preset, app.Model.Protocols, app.Model.CustomModels
	}
	m.SharedKey = &SharedKey{Name: app.Name, Status: app.Status, StatusReason: app.StatusReason}
	if app.ModelCredential != nil {
		m.SharedKey.KeyUpdatedAt = app.ModelCredential.KeyUpdatedAt
	}
	c.Model = &m
}

// SharedKeyConnection returns a connection on app that no namespace holds,
// with which the shared key's own catalog is read.
func SharedKeyConnection(app *App) *Connection {
	conn := &Connection{Name: app.Name, Provider: ProviderModel, App: app.ID, Grant: GrantAPIKey, Holder: HolderLocal}
	conn.UseSharedKey(app)
	return conn
}

// CustomModels is what a record shows of a custom connection's models URL:
// the protocol whose auth and response form a read of the models uses, and
// the URL's origin, since the rest of the URL can hold a secret.
type CustomModels struct {
	Protocol Protocol
	Origin   string
}

// CustomModelsURL is the models URL of a custom connection, and the
// protocol whose auth and response form a read of the models uses. The
// zero value is no models URL.
type CustomModelsURL struct {
	URL      string
	Protocol Protocol
}

// Shown returns what a record shows of m, or nil when m has no URL.
func (m CustomModelsURL) Shown() *CustomModels {
	if m.URL == "" {
		return nil
	}
	return &CustomModels{Protocol: m.Protocol, Origin: urlOrigin(m.URL)}
}

// ModelProtocol is what a record shows of one protocol's endpoint: the
// origin of its base URL, since the rest of the URL can hold a secret.
type ModelProtocol struct {
	Origin string
	Auth   Auth
}

// ModelEndpoint is where a model connection sends one protocol's requests.
type ModelEndpoint struct {
	BaseURL string
	Auth    Auth
}

// ModelCredential is what a model connection's requests carry. The key,
// base URLs, and auth forms are saved together, so each request uses the
// URLs and auth saved with the key it sends.
type ModelCredential struct {
	// Key is empty for the none grant.
	Key       string
	Endpoints map[Protocol]ModelEndpoint
	// ModelsURL is the models URL of a custom connection, or zero.
	ModelsURL CustomModelsURL
	// KeyUpdatedAt is when Key was set, or zero without a key.
	KeyUpdatedAt time.Time
}

// ValidateKey checks a key before it is saved. A key is not empty, has no
// control character and has at most 8192 bytes.
func ValidateKey(key string) error {
	return validateValue("key", key)
}

// validateValue checks a write-only value, which field names: it is not
// empty, is UTF-8 with no control character, and has at most 8192 bytes.
// The error never quotes the value.
func validateValue(field, value string) error {
	switch {
	case value == "":
		return invalidf("%s must not be empty", field)
	case len(value) > maxKeyBytes:
		return invalidf("%s has %d bytes, above the limit of %d", field, len(value), maxKeyBytes)
	case !utf8.ValidString(value):
		return invalidf("%s is not valid UTF-8", field)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return invalidf("%s must not have a control character", field)
		}
	}
	return nil
}

// PresetEndpoints returns the endpoints of a connection on preset: those
// given, each taking the preset's base URL and auth form where it leaves
// one empty, or every protocol of the preset when none is given. It fails
// with ErrInvalid for an unknown preset, a protocol that the preset lacks,
// an endpoint without a base URL or auth form, or a base URL that the
// preset does not accept. Errors name the origin of a URL only.
func PresetEndpoints(preset string, given map[Protocol]ModelEndpoint) (map[Protocol]ModelEndpoint, error) {
	if !modelPresetKnown(preset) {
		return nil, invalidf("unknown model preset %q", preset)
	}
	if len(given) == 0 {
		given = make(map[Protocol]ModelEndpoint)
		for _, row := range modelPresets {
			if row.name == preset {
				given[row.protocol] = ModelEndpoint{}
			}
		}
	}
	if len(given) == 0 {
		return nil, invalidf("a %s connection needs protocols", presetCustom)
	}
	endpoints := make(map[Protocol]ModelEndpoint, len(given))
	for _, protocol := range slices.Sorted(maps.Keys(given)) {
		row, ok := lookupModelPreset(preset, protocol)
		if !ok {
			return nil, invalidf("preset %q does not serve protocol %q", preset, protocol)
		}
		e := given[protocol]
		e.BaseURL = cmp.Or(e.BaseURL, row.baseURL)
		e.Auth = cmp.Or(e.Auth, row.auth)
		if e.BaseURL == "" {
			return nil, invalidf("protocol %s needs a base URL, which preset %q does not give", protocol, preset)
		}
		if err := validateURL("base URL of "+string(protocol), e.BaseURL, row.allowsHTTP()); err != nil {
			return nil, err
		}
		if err := validateAuth(protocol, e.Auth); err != nil {
			return nil, err
		}
		endpoints[protocol] = e
	}
	return endpoints, nil
}

// ValidateModelsURL checks m, a models URL given to a connection on
// preset: only custom takes one, even an empty one, which removes it. A URL
// needs a protocol and follows the rules of a base URL that custom
// accepts. An error names the URL's origin only.
func ValidateModelsURL(preset string, m CustomModelsURL) error {
	switch {
	case preset != presetCustom:
		return invalidf("only a %s connection takes a models URL; preset %q has its own", presetCustom, preset)
	case m.URL == "":
		return nil
	case m.Protocol == "":
		return invalidf("a models URL needs the protocol whose auth and response form a read of the models uses")
	}
	return validateURL("models URL", m.URL, true)
}

// ModelProtocols returns what a record shows of endpoints.
func ModelProtocols(endpoints map[Protocol]ModelEndpoint) map[Protocol]ModelProtocol {
	protocols := make(map[Protocol]ModelProtocol, len(endpoints))
	for protocol, e := range endpoints {
		protocols[protocol] = ModelProtocol{Origin: urlOrigin(e.BaseURL), Auth: e.Auth}
	}
	return protocols
}

// ProtocolFor returns the protocol that consumer, a model consumer, uses on
// c: the first of the consumer's protocols that c serves (Spec 093
// "Choosing the Protocol"). It fails with ErrNotModelConnection when c is
// not a model connection, and with ErrProtocolMismatch when c serves none
// of the consumer's protocols.
func (c *Connection) ProtocolFor(consumer Consumer) (Protocol, error) {
	if !consumer.IsModel() {
		return "", fmt.Errorf("connection %q: %s is not a model consumer", c.Name, consumer.Name)
	}
	if !c.Provider.HoldsModelKey() || c.Model == nil {
		return "", fmt.Errorf("connection %q: %w, not a %s connection (%s)", c.Name, ErrNotModelConnection, c.Provider, consumer.Name)
	}
	for _, protocol := range consumer.Protocols {
		if _, ok := c.Model.Protocols[protocol]; ok {
			return protocol, nil
		}
	}
	served := slices.Sorted(maps.Keys(c.Model.Protocols))
	return "", &protocolMismatchError{text: fmt.Sprintf("%s cannot use connection %q: it serves %s, and %s needs %s",
		consumer.Name, c.Name, joinProtocols(served, " and "), consumer.Name, joinProtocols(consumer.Protocols, " or "))}
}

// protocolMismatchError is an ErrProtocolMismatch with the text of Spec
// 093 "Errors".
type protocolMismatchError struct{ text string }

func (e *protocolMismatchError) Error() string { return e.text }

func (e *protocolMismatchError) Is(target error) bool { return target == ErrProtocolMismatch }

func joinProtocols(protocols []Protocol, sep string) string {
	names := make([]string, len(protocols))
	for i, protocol := range protocols {
		names[i] = string(protocol)
	}
	return strings.Join(names, sep)
}

// admitConsumers reports why consumers may not use c. A model connection
// takes only model consumers, at least one, each of which needs a
// protocol that c serves. A connection of another provider takes no model
// consumer. So a reference that mixes a model consumer with another one
// fails on every connection.
func (c *Connection) admitConsumers(consumers []Consumer) error {
	model := c.Provider.HoldsModelKey()
	if model && len(consumers) == 0 {
		return fmt.Errorf("connection %q: %w", c.Name, ErrModelConnection)
	}
	for _, consumer := range consumers {
		switch {
		case model && !consumer.IsModel():
			return fmt.Errorf("connection %q: %w", c.Name, ErrModelConnection)
		case consumer.IsModel():
			if _, err := c.ProtocolFor(consumer); err != nil {
				return err
			}
		}
	}
	return nil
}

// AdmitOnWorker reports why a run on a worker may not use c: a model
// connection with a base URL, or a static mcp connection with an MCP
// server, that is local to the host that dials it, which for a run on a
// worker is the Dagu host and not the worker (Spec 093 "Binding", Spec 095
// "Static Credentials"). An identity connection passes: the step's own
// host dials its target. It checks only what Admit leaves out.
func (c *Connection) AdmitOnWorker() error {
	if c.Grant == GrantStatic {
		if u, err := url.Parse(c.Resource); err == nil && dialsLocalHost(u.Hostname()) {
			return fmt.Errorf("connection %q: its MCP server, %s, is local to the host that dials it, so a run on a worker cannot use it", c.Name, c.Resource)
		}
		return nil
	}
	if c.Model == nil {
		return nil
	}
	for _, protocol := range slices.Sorted(maps.Keys(c.Model.Protocols)) {
		origin := c.Model.Protocols[protocol].Origin
		if u, err := url.Parse(origin); err == nil && dialsLocalHost(u.Hostname()) {
			return fmt.Errorf("connection %q: the base URL of %s, %s, is local to the host that dials it, so a run on a worker cannot use it", c.Name, protocol, origin)
		}
	}
	return nil
}

// dialsLocalHost reports whether host is local to the host that dials it:
// localhost in any form (any case, a trailing dot, or a name under it, as
// RFC 6761 reserves them), a loopback address, or the unspecified address.
// isLoopback grants plain http, where a missed spelling fails closed; this
// check refuses, where a missed spelling would fail open, so it takes
// every spelling, including a Unicode one that a resolver maps to ASCII,
// such as localhost written with an ideographic full stop.
func dialsLocalHost(host string) bool {
	host = normalizeHost(host)
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = normalizeHost(ascii)
	}
	if host == localhostName || strings.HasSuffix(host, "."+localhostName) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	// A zone does not change which host an address names, but the
	// comparison of IsUnspecified counts it.
	addr = addr.Unmap().WithZone("")
	return addr.IsLoopback() || addr.IsUnspecified()
}

// validateModel reports whether c fits the provider model: it has the grant
// api_key or none, an app, a shared key, only with api_key, none of the
// fields that a token's consumers use, and valid model settings.
func (c *Connection) validateModel() error {
	switch {
	case c.Grant != GrantAPIKey && c.Grant != GrantNone:
		return invalidf("a %s connection uses the %s or %s grant, not %s", ProviderModel, GrantAPIKey, GrantNone, c.Grant)
	case c.App != "" && c.Grant != GrantAPIKey:
		return invalidf("a %s connection on a shared key uses the %s grant", ProviderModel, GrantAPIKey)
	case len(c.Services) > 0, len(c.Scopes) > 0, len(c.BoundHosts) > 0, c.Resource != "":
		return invalidf("a %s connection has no services, scopes, bound hosts, or resource", ProviderModel)
	case c.AllowTokenExport:
		return invalidf("a %s connection never exports its key", ProviderModel)
	case c.Model == nil:
		return invalidf("a %s connection needs its preset and protocols", ProviderModel)
	}
	return c.Model.validate(c.Grant)
}

func (s *ModelSettings) validate(grant Grant) error {
	if !modelPresetKnown(s.Preset) {
		return invalidf("unknown model preset %q", s.Preset)
	}
	if len(s.Protocols) == 0 {
		return invalidf("a %s connection serves at least one protocol", ProviderModel)
	}
	for _, protocol := range slices.Sorted(maps.Keys(s.Protocols)) {
		row, ok := lookupModelPreset(s.Preset, protocol)
		if !ok {
			return invalidf("preset %q does not serve protocol %q", s.Preset, protocol)
		}
		if grant == GrantNone && !row.allowsNoKey() {
			return invalidf("the %s grant is only for a local model preset, not %q", GrantNone, s.Preset)
		}
		p := s.Protocols[protocol]
		if err := validateURL("origin of "+string(protocol), p.Origin, row.allowsHTTP()); err != nil {
			return err
		}
		if err := validateAuth(protocol, p.Auth); err != nil {
			return err
		}
	}
	if m := s.CustomModels; m != nil {
		if s.Preset != presetCustom {
			return invalidf("only a %s connection sets a models URL; preset %q has its own", presetCustom, s.Preset)
		}
		if _, ok := s.Protocols[m.Protocol]; !ok {
			return invalidf("the models URL is read with protocol %q, which the connection does not serve", m.Protocol)
		}
		// Dagu reads the models list in the form of anthropic-messages and
		// of the OpenAI protocols only.
		if m.Protocol == ProtocolGeminiGenerateContent {
			return invalidf("the models URL cannot be read with protocol %q; use %s, %s, or %s", m.Protocol,
				ProtocolAnthropicMessages, ProtocolOpenAIChat, ProtocolOpenAIResponses)
		}
		if err := validateURL("origin of the models URL", m.Origin, true); err != nil {
			return err
		}
	}
	return validateAllowedModels(s.AllowedModels)
}

func validateAuth(protocol Protocol, auth Auth) error {
	switch auth {
	case AuthXAPIKey, AuthXGoogAPIKey, AuthBearer:
		return nil
	}
	return invalidf("protocol %s: auth must be %s, %s, or %s, not %q", protocol, AuthXAPIKey, AuthXGoogAPIKey, AuthBearer, auth)
}

// validateAllowedModels checks allowed_models: at most 1000 distinct IDs,
// each 1 to 256 bytes of UTF-8 with no control character.
func validateAllowedModels(ids []string) error {
	if len(ids) > maxAllowedModels {
		return invalidf("allowed models has %d entries, above the limit of %d", len(ids), maxAllowedModels)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		switch {
		case id == "", len(id) > maxModelIDBytes:
			return invalidf("an allowed model ID has 1 to %d bytes", maxModelIDBytes)
		case !utf8.ValidString(id):
			return invalidf("an allowed model ID is not valid UTF-8")
		case strings.ContainsFunc(id, unicode.IsControl):
			return invalidf("allowed model %q has a control character", id)
		case seen[id]:
			return invalidf("allowed model %q is listed twice", id)
		}
		seen[id] = true
	}
	return nil
}

// validateURL checks a base URL. The scheme is https. The scheme http is
// valid only when allowHTTP is true. The URL has a host, no user
// information, no query and no fragment. An error names the URL's origin
// only, since the rest of it can hold a credential.
func validateURL(field, raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return invalidf("%s: expected an absolute URL", field)
	}
	switch {
	case u.Scheme == "https", u.Scheme == "http" && allowHTTP:
	case u.Scheme == "http":
		return invalidf("%s %s: the scheme http is valid only for a local model and for custom; use https", field, origin(u))
	default:
		return invalidf("%s %s: expected the scheme https", field, origin(u))
	}
	if u.User != nil {
		return invalidf("%s must not have user information", field)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return invalidf("%s %s must not have a query", field, origin(u))
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return invalidf("%s %s must not have a fragment", field, origin(u))
	}
	return nil
}

// urlOrigin returns the scheme and host of raw, or "" when raw does not
// parse.
func urlOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return origin(u)
}

func origin(u *url.URL) string {
	return u.Scheme + "://" + u.Host
}
