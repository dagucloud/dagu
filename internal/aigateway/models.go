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
	"time"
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
// origin of the base URL saved with it, through a client that follows no
// redirect, uses no proxy, and verifies TLS.
type ModelsReader struct {
	keys    KeySource
	client  *http.Client
	timeout time.Duration
}

// NewModelsReader returns a reader whose read of one catalog, all its pages
// together, takes at most timeout.
func NewModelsReader(keys KeySource, timeout time.Duration) (*ModelsReader, error) {
	if keys == nil {
		return nil, errors.New("models reader: the key source cannot be nil")
	}
	if timeout <= 0 {
		return nil, errors.New("models reader: the timeout must be positive")
	}
	return &ModelsReader{keys: keys, client: newUpstreamClient(newTransport(defaultLimits())), timeout: timeout}, nil
}

// ReadModels reads the models of conn, a model connection with a models
// URL, in the provider's order, and reports whether the read stopped at its
// limit of models or pages. It drops a model whose ID is empty, too long,
// repeated, or holds a secret of the connection, and keeps display names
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
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	key, err := r.keys.ModelKey(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	endpoint, ok := key.Credential.Endpoints[protocol]
	if !ok {
		return nil, false, fmt.Errorf("connection %q does not serve %s", conn.Name, protocol)
	}
	target, err := url.Parse(connection.ModelsURL(conn.Model.Preset, protocol, endpoint.BaseURL))
	if err != nil || target.Host == "" {
		return nil, false, errors.New("the models URL of the connection is not valid")
	}
	anthropic := protocol == connection.ProtocolAnthropicMessages
	list := modelList{seen: map[string]bool{}, secrets: secretParts(key.Credential)}
	after := ""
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
		if list.truncated || page == maxModelPages {
			list.truncated = true
			break
		}
		if p.lastID == "" || p.lastID == after {
			return nil, false, errors.New("the provider said that more models follow, but gave no new last_id")
		}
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
		return fmt.Errorf("the provider did not answer within %s", r.timeout)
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
	models []connection.Model
	seen   map[string]bool
	// secrets are the parts of the connection's credential that no stored
	// value may hold.
	secrets   []string
	truncated bool
}

// add keeps each model of models that the catalog takes, until it holds
// 5000. A model past the limit marks the list truncated.
func (l *modelList) add(models []connection.Model) {
	for _, m := range models {
		if !validModelText(m.ID) || l.seen[m.ID] || l.holdsSecret(m.ID) {
			continue
		}
		if len(l.models) == maxCatalogModels {
			l.truncated = true
			return
		}
		l.seen[m.ID] = true
		if l.holdsSecret(m.DisplayName) {
			m.DisplayName = ""
		}
		l.models = append(l.models, m)
	}
}

func (l *modelList) holdsSecret(s string) bool {
	for _, secret := range l.secrets {
		if secret != "" && strings.Contains(s, secret) {
			return true
		}
	}
	return false
}
