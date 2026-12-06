// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Protocol is the form of the HTTP API of a model provider.
type Protocol string

// The protocols of Spec 093, "Terms".
const (
	ProtocolAnthropicMessages Protocol = "anthropic-messages"
	ProtocolOpenAIChat        Protocol = "openai-chat"
	ProtocolOpenAIResponses   Protocol = "openai-responses"
)

// Auth is the form of the header that carries a model connection's key.
type Auth string

// The authentication forms of Spec 093, "Fields".
const (
	AuthXAPIKey Auth = "x-api-key"
	AuthBearer  Auth = "bearer"
)

const (
	// maxKeyBytes is the longest key, in bytes.
	maxKeyBytes = 8192
	// maxAllowedModels is the most entries allowed_models holds.
	maxAllowedModels = 1000
	// maxModelIDBytes is the longest entry of allowed_models, in bytes.
	maxModelIDBytes = 256
)

// ErrModelConnection refuses a model connection to every consumer but a
// model step: no step, secrets entry, mail account, or route receives its
// key or a token of it.
var ErrModelConnection = errors.New("a model connection serves only model steps")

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
	// KeyUpdatedAt is when Key was set, or zero without a key.
	KeyUpdatedAt time.Time
}

// ValidateKey checks a key before it is saved. A key is not empty, has no
// control character and has at most 8192 bytes.
func ValidateKey(key string) error {
	switch {
	case key == "":
		return invalidf("key must not be empty")
	case len(key) > maxKeyBytes:
		return invalidf("key has %d bytes, above the limit of %d", len(key), maxKeyBytes)
	case !utf8.ValidString(key):
		return invalidf("key is not valid UTF-8")
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return invalidf("key must not have a control character")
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

// ModelProtocols returns what a record shows of endpoints.
func ModelProtocols(endpoints map[Protocol]ModelEndpoint) map[Protocol]ModelProtocol {
	protocols := make(map[Protocol]ModelProtocol, len(endpoints))
	for protocol, e := range endpoints {
		protocols[protocol] = ModelProtocol{Origin: urlOrigin(e.BaseURL), Auth: e.Auth}
	}
	return protocols
}

// validateModel reports whether c fits the provider model: it has the grant
// api_key or none, no app, none of the fields that a token's consumers use,
// and valid model settings.
func (c *Connection) validateModel() error {
	switch {
	case c.Grant != GrantAPIKey && c.Grant != GrantNone:
		return invalidf("a %s connection uses the %s or %s grant, not %s", ProviderModel, GrantAPIKey, GrantNone, c.Grant)
	case c.App != "":
		return invalidf("a %s connection holds its own key and has no app", ProviderModel)
	case len(c.Services) > 0, len(c.Scopes) > 0, c.Subject != "", len(c.BoundHosts) > 0, c.Resource != "":
		return invalidf("a %s connection has no services, scopes, subject, bound hosts, or resource", ProviderModel)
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
	return validateAllowedModels(s.AllowedModels)
}

func validateAuth(protocol Protocol, auth Auth) error {
	if auth != AuthXAPIKey && auth != AuthBearer {
		return invalidf("protocol %s: auth must be %s or %s, not %q", protocol, AuthXAPIKey, AuthBearer, auth)
	}
	return nil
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
