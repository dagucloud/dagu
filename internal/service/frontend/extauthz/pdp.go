// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package extauthz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	evaluationPath    = "/access/v1/evaluation"
	maxPDPAnswerBytes = 1 << 20
	maxCacheEntries   = 10000
	// Every API request asks the one PDP host, so the client keeps enough
	// idle connections to it for concurrent requests to reuse them.
	maxIdleConnsPerPDP = 64
)

// Subject is an AuthZEN subject.
type Subject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Resource is an AuthZEN resource.
type Resource struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Properties map[string]any `json:"properties,omitempty"`
}

type actionBody struct {
	Name string `json:"name"`
}

type evaluationRequest struct {
	Subject  Subject    `json:"subject"`
	Action   actionBody `json:"action"`
	Resource Resource   `json:"resource"`
}

type evaluationResponse struct {
	Decision *bool `json:"decision"`
}

// PDPConfig configures the AuthZEN client.
type PDPConfig struct {
	BaseURL  string
	Token    string
	Timeout  time.Duration
	CacheTTL time.Duration
	// Now returns the current time; nil means time.Now.
	Now func() time.Time
}

// PDPClient calls an OpenID AuthZEN Authorization API 1.0 PDP.
type PDPClient struct {
	cfg    PDPConfig
	client *http.Client
	cache  *decisionCache
}

// NewPDPClient returns an AuthZEN client. It does not follow redirects: a
// redirect would resend the PDP token to another URL, so a 3xx answer is a
// failed evaluation.
func NewPDPClient(cfg PDPConfig) *PDPClient {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := &PDPClient{
		cfg: cfg,
		client: &http.Client{
			Transport:     newPDPTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if cfg.CacheTTL > 0 {
		c.cache = &decisionCache{ttl: cfg.CacheTTL, now: cfg.Now, entries: map[string]cacheEntry{}}
	}
	return c
}

// newPDPTransport clones the default transport, or builds a fresh one when
// the default has been replaced by another RoundTripper type.
func newPDPTransport() *http.Transport {
	t := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if d, ok := http.DefaultTransport.(*http.Transport); ok {
		t = d.Clone()
	}
	t.MaxIdleConnsPerHost = maxIdleConnsPerPDP
	return t
}

// Evaluate asks the PDP for one decision.
func (c *PDPClient) Evaluate(ctx context.Context, subject Subject, action Action, resource Resource) (bool, error) {
	payload, err := json.Marshal(evaluationRequest{Subject: subject, Action: actionBody{Name: string(action)}, Resource: resource})
	if err != nil {
		return false, err
	}
	// The request body is the cache key, so two questions share a decision
	// only when the PDP would receive the same request.
	key := string(payload)
	if decision, ok := c.cache.get(key); ok {
		return decision, nil
	}

	var answer evaluationResponse
	if err := c.post(ctx, payload, &answer); err != nil {
		return false, err
	}
	if answer.Decision == nil {
		return false, errors.New("PDP answer has no boolean decision")
	}
	c.cache.put(key, *answer.Decision)
	return *answer.Decision, nil
}

func (c *PDPClient) post(ctx context.Context, payload []byte, answer *evaluationResponse) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+evaluationPath, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("PDP request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPDPAnswerBytes))
		return fmt.Errorf("PDP answered HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPDPAnswerBytes+1))
	if err != nil {
		return fmt.Errorf("read PDP answer: %w", err)
	}
	if len(data) > maxPDPAnswerBytes {
		return errors.New("PDP answer is too large")
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("decode PDP answer: %w", err)
	}
	return nil
}

type cacheEntry struct {
	decision bool
	expires  time.Time
}

// decisionCache keeps positive and negative decisions for a short time. A nil
// cache stores nothing.
type decisionCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]cacheEntry
}

func (c *decisionCache) get(key string) (bool, bool) {
	if c == nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false, false
	}
	if !c.now().Before(entry.expires) {
		delete(c.entries, key)
		return false, false
	}
	return entry.decision, true
}

func (c *decisionCache) put(key string, decision bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= maxCacheEntries {
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxCacheEntries {
			clear(c.entries)
		}
	}
	c.entries[key] = cacheEntry{decision: decision, expires: now.Add(c.ttl)}
}
