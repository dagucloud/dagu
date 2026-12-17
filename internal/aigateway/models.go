// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// The limits of a read of the models (Spec 093 "Read").
const (
	maxModelsResponseBytes = 4 << 20
	maxCatalogModels       = 5000
	// maxModelChars bounds a model ID and a display name, in characters.
	maxModelChars = 256
	maxModelPages = 10
	// modelsPageLimit is the page size that a read of anthropic-messages
	// asks for.
	modelsPageLimit = 1000
	// anthropicVersion is the API version that a read of
	// anthropic-messages sends.
	anthropicVersion = "2023-06-01"
)

// effortLevels are the effort levels that a catalog keeps, from the lowest.
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// ModelsReader reads the models that a model connection's provider lists
// at its models URL. A read follows the rules of the gateway's requests: it
// sends the stored key only while the key source hands it out, to the
// models URL saved with it, only while that URL is on the connection's
// bound hosts, through a client that follows no redirect, uses no proxy,
// and verifies TLS. The client also keeps no idle connection, so no byte
// that a provider sends after an answer is read or logged.
type ModelsReader struct {
	keys   KeySource
	client *http.Client
}

// NewModelsReader returns a reader whose reads end with their context.
func NewModelsReader(keys KeySource) (*ModelsReader, error) {
	if keys == nil {
		return nil, errors.New("models reader: the key source cannot be nil")
	}
	transport := newTransport(defaultLimits())
	transport.DisableKeepAlives = true
	return &ModelsReader{keys: keys, client: newUpstreamClient(transport)}, nil
}

// ReadModels reads the models of conn, a model connection with a models
// URL, in the provider's order, and reports whether the read stopped at its
// limit of models or pages. It drops a model whose ID is empty, too long,
// repeated, or echoes a secret of the connection, and keeps display names
// and effort levels only for anthropic-messages. An error names no key and
// no part of a URL past its origin, and no error body of the provider is
// read, since it can echo the key.
func (r *ModelsReader) ReadModels(ctx context.Context, conn *connection.Connection) ([]connection.Model, bool, error) {
	if conn == nil || conn.Model == nil {
		return nil, false, connection.ErrNotModelConnection
	}
	protocol, ok := conn.Model.ModelsProtocol()
	if !ok {
		return nil, false, fmt.Errorf("connection %q has no models URL", conn.Name)
	}
	key, err := r.keys.ModelKey(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	endpoint, ok := key.Credential.Endpoints[protocol]
	if !ok {
		return nil, false, fmt.Errorf("connection %q does not serve %s", conn.Name, protocol)
	}
	target, err := url.Parse(connection.ModelsURL(conn.Model.Preset, protocol, key.Credential))
	if err != nil || target.Host == "" {
		return nil, false, errors.New("the models URL of the connection is not valid")
	}
	// The key source checks only the base URLs, so a custom models URL,
	// which can be apart from them, is checked here.
	if !conn.BindsModelsURL(protocol, target) {
		return nil, false, fmt.Errorf("connection %q: the models URL is not on one of its bound hosts", conn.Name)
	}
	anthropic := protocol == connection.ProtocolAnthropicMessages
	echoes, err := credentialEchoes(key.Credential)
	if err != nil {
		return nil, false, err
	}
	list := modelList{seen: map[string]bool{}, echoes: echoes}
	after := ""
	sent := map[string]bool{}
	for page := 1; ; page++ {
		body, err := r.get(ctx, *target, anthropic, endpoint.Auth, key.Credential.Key, after)
		if err != nil {
			return nil, false, err
		}
		p, err := parseModelsPage(body, anthropic)
		if err != nil {
			return nil, false, err
		}
		list.add(p.models)
		if !anthropic || !p.hasMore {
			break
		}
		if p.lastID == "" || sent[p.lastID] || echoes.holds(p.lastID) {
			return nil, false, errors.New("the provider said that more models follow, but gave no new last_id that may be sent")
		}
		if list.full() || page == maxModelPages {
			list.truncated = true
			break
		}
		sent[p.lastID] = true
		after = p.lastID
	}
	return list.models, list.truncated, nil
}

// get reads one page of the models at target and returns the body of a
// successful answer.
func (r *ModelsReader) get(ctx context.Context, target url.URL, anthropic bool, auth connection.Auth, key, after string) ([]byte, error) {
	if anthropic {
		query := url.Values{"limit": {strconv.Itoa(modelsPageLimit)}}
		if after != "" {
			query.Set("after_id", after)
		}
		target.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errors.New("the read of the models cannot be built")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	if anthropic {
		req.Header.Set("Anthropic-Version", anthropicVersion)
	}
	setCredential(req.Header, auth, key)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, r.readError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, fmt.Errorf("the provider answered with the redirect status %d, which Dagu does not follow", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, fmt.Errorf("the provider answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	case encoded(resp.Header):
		return nil, errors.New("the provider answered with a content encoding other than identity")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsResponseBytes+1))
	if err != nil {
		return nil, r.readError(ctx, err)
	}
	if len(body) > maxModelsResponseBytes {
		return nil, fmt.Errorf("the provider's answer has more than %d bytes", maxModelsResponseBytes)
	}
	return body, nil
}

// readError maps an error of the call to a fixed text, since the error of
// the client names the request URL.
func (r *ModelsReader) readError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("the provider did not answer in time")
	}
	if ctx.Err() != nil {
		return errors.New("the read of the models was canceled")
	}
	return errors.New(upstreamCause(err))
}

// modelsPage is what one page of the models gives.
type modelsPage struct {
	models  []connection.Model
	hasMore bool
	lastID  string
}

// parseModelsPage reads the field data of a page, each item's id, and for
// anthropic-messages each item's display_name and effort levels and the
// page's has_more and last_id. An item whose id is not a string of valid
// UTF-8 is dropped; a bad detail drops only that detail.
func parseModelsPage(body []byte, anthropic bool) (modelsPage, error) {
	var raw struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return modelsPage{}, errors.New("the provider's answer is not a JSON object")
	}
	var items []json.RawMessage
	if len(raw.Data) == 0 || bytes.Equal(raw.Data, []byte("null")) {
		return modelsPage{}, errors.New("the provider's answer has no field data")
	}
	if err := json.Unmarshal(raw.Data, &items); err != nil {
		return modelsPage{}, errors.New("the field data of the provider's answer is not a list")
	}
	var page modelsPage
	if anthropic {
		var paging struct {
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(body, &paging); err != nil {
			return modelsPage{}, errors.New("the fields has_more and last_id of the provider's answer are not valid")
		}
		page.hasMore, page.lastID = paging.HasMore, paging.LastID
	}
	for _, item := range items {
		var fields struct {
			ID           json.RawMessage `json:"id"`
			DisplayName  json.RawMessage `json:"display_name"`
			Capabilities json.RawMessage `json:"capabilities"`
		}
		var id string
		// The decoder replaces invalid UTF-8, so the raw bytes are checked.
		if json.Unmarshal(item, &fields) != nil || !utf8.Valid(fields.ID) || json.Unmarshal(fields.ID, &id) != nil {
			continue
		}
		model := connection.Model{ID: id}
		if anthropic {
			model.DisplayName = displayName(fields.DisplayName)
			model.Efforts = efforts(fields.Capabilities)
		}
		page.models = append(page.models, model)
	}
	return page, nil
}

// displayName returns raw as a display name, or "" when it is not a string
// of valid UTF-8 with no control character and at most 256 characters.
func displayName(raw json.RawMessage) string {
	var name string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &name) != nil || !validModelText(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return name
}

// efforts returns the levels whose capabilities.effort.<level>.supported
// is true, from the lowest.
func efforts(capabilities json.RawMessage) []string {
	var caps struct {
		Effort map[string]json.RawMessage `json:"effort"`
	}
	if json.Unmarshal(capabilities, &caps) != nil {
		return nil
	}
	var levels []string
	for _, level := range effortLevels {
		var flag struct {
			Supported bool `json:"supported"`
		}
		if raw, ok := caps.Effort[level]; ok && json.Unmarshal(raw, &flag) == nil && flag.Supported {
			levels = append(levels, level)
		}
	}
	return levels
}

// validModelText reports whether s is a model ID or display name that a
// catalog keeps: not empty, and at most 256 characters.
func validModelText(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxModelChars
}

// modelList gathers the models of the pages of one read.
type modelList struct {
	models    []connection.Model
	seen      map[string]bool
	echoes    echoes
	truncated bool
}

// add keeps each model of models that the catalog takes, until it holds
// 5000. A model past the limit marks the list truncated. A display name
// that echoes a secret is dropped, never altered.
func (l *modelList) add(models []connection.Model) {
	for _, m := range models {
		if !validModelText(m.ID) || l.seen[m.ID] || l.echoes.holds(m.ID) {
			continue
		}
		if l.full() {
			l.truncated = true
			return
		}
		l.seen[m.ID] = true
		if l.echoes.holds(m.DisplayName) {
			m.DisplayName = ""
		}
		l.models = append(l.models, m)
	}
}

func (l *modelList) full() bool { return len(l.models) == maxCatalogModels }

// minEchoSegment is the shortest path segment of a base URL that counts as
// a secret on its own. A shorter one, such as v2, would drop every model
// that holds it, and is too short to be a credential.
const minEchoSegment = 8

// The bounds of normalizing a provider's string. maxEchoInput is the most
// bytes that the 256 characters of a model ID take; maxEchoDecodes is the
// most percent-decoding passes.
const (
	maxEchoInput   = 4 * maxModelChars
	maxEchoDecodes = 3
)

// echoes are the secrets of a connection's credential that a provider can
// echo, normalized as normalizeEcho does.
type echoes struct {
	// parts are the key and each secret path segment; they match anywhere.
	parts []string
	// paths are whole private base paths; they match between token
	// boundaries.
	paths []string
}

// errUnsettledSecret refuses a read whose credential holds a secret that
// still decodes after the passes of normalizeEcho, since the echo check
// could not compare it whole.
var errUnsettledSecret = errors.New("a secret of the connection has too many levels of escaping for the echo check")

// credentialEchoes returns the secrets of cred: its key; each path of a
// base URL or the models URL past its origin that no preset publishes,
// without its outer slashes; and each segment of such a path, split before
// decoding, of at least 8 bytes that no preset publishes (Spec 093
// "Binding"). It fails with errUnsettledSecret when one of them does not
// settle.
func credentialEchoes(cred connection.ModelCredential) (echoes, error) {
	var out echoes
	normalize := func(s string) (string, error) {
		n, settled := normalizeEcho(s)
		if !settled {
			return "", errUnsettledSecret
		}
		return n, nil
	}
	if cred.Key != "" {
		key, err := normalize(cred.Key)
		if err != nil {
			return echoes{}, err
		}
		out.parts = append(out.parts, key)
	}
	for _, escaped := range privatePaths(cred) {
		path, err := normalize(escaped)
		if err != nil {
			return echoes{}, err
		}
		out.paths = append(out.paths, path)
		for segment := range strings.SplitSeq(escaped, "/") {
			if segment, err = normalize(segment); err != nil {
				return echoes{}, err
			}
			if len(segment) >= minEchoSegment && !connection.IsPresetPathSegment(segment) {
				out.parts = append(out.parts, segment)
			}
		}
	}
	return out, nil
}

// privatePaths returns the escaped path past the origin of each base URL
// and of the models URL of cred, without its outer slashes, except an empty
// one and one that a preset publishes as the path of its default base URL.
func privatePaths(cred connection.ModelCredential) []string {
	urls := []string{cred.ModelsURL.URL}
	for _, endpoint := range cred.Endpoints {
		urls = append(urls, endpoint.BaseURL)
	}
	var paths []string
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if raw == "" || err != nil || connection.IsPresetPath(u.Path) {
			continue
		}
		if escaped := strings.Trim(u.EscapedPath(), "/"); escaped != "" {
			paths = append(paths, escaped)
		}
	}
	return paths
}

// holds reports whether s echoes the credential, so s may be neither
// stored nor sent back to the provider. The rule: s and every secret are
// normalized alike, lower-cased and percent-decoded until nothing more
// decodes ("+" stays "+"). s counts as an echo, undecoded, when it has more
// than 1024 bytes, the most that the 256 characters of a model ID take, or
// when it still decodes after 3 passes; a credential with a secret that
// still decodes after 3 passes fails the read instead. Otherwise s echoes
// the credential when its normalized form contains the key or a secret
// path segment anywhere, or contains a whole private path that starts and
// ends at a token boundary: the start or end of s, or a byte other than a
// letter, a digit, or one of "-._~:". So a base path /v2 drops echo/v2 but
// keeps llama3:v2 and deepseek-ai/DeepSeek-V2.
func (e echoes) holds(s string) bool {
	if len(s) > maxEchoInput {
		return true
	}
	n, settled := normalizeEcho(s)
	if !settled {
		return true
	}
	for _, part := range e.parts {
		if strings.Contains(n, part) {
			return true
		}
	}
	for _, path := range e.paths {
		for i := 0; ; i++ {
			at := strings.Index(n[i:], path)
			if at < 0 {
				break
			}
			i += at
			end := i + len(path)
			if (i == 0 || !tokenByte(n[i-1])) && (end == len(n) || !tokenByte(n[end])) {
				return true
			}
		}
	}
	return false
}

// normalizeEcho lower-cases s and percent-decodes it, at most 3 times, so
// every escaping of a secret compares equal to it. One more unescape call
// only probes whether s would still decode; settled is false when it would,
// and its result is discarded.
func normalizeEcho(s string) (normalized string, settled bool) {
	s = strings.ToLower(s)
	for range maxEchoDecodes + 1 {
		decoded, err := url.PathUnescape(s)
		if err != nil || decoded == s {
			return s, true
		}
		s = strings.ToLower(decoded)
	}
	return s, false
}

// tokenByte reports whether c continues a token of a model ID: a letter, a
// digit, or one of "-._~:". Any other byte, such as "/", bounds one.
func tokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~:", c) >= 0
}
