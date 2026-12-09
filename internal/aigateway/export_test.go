// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

// The names that the tests of package aigateway_test read.
var (
	Allow                 = allow
	UpstreamPath          = upstreamPath
	FilterRequestHeaders  = filterRequestHeaders
	FilterResponseHeaders = filterResponseHeaders
	ErrorBody             = errorBody
)

const (
	RouteMessages        = routeMessages
	RouteCountTokens     = routeCountTokens
	RouteChatCompletions = routeChatCompletions
	RouteResponses       = routeResponses
	RouteModels          = routeModels
)

type (
	AuditRecord = auditRecord
	AuditFunc   = auditFunc
)

// NewWithAudit is New with a function that receives each audit record.
func NewWithAudit(cfg Config, audit AuditFunc) (*Gateway, error) {
	g, err := New(cfg)
	if err == nil {
		g.audit = audit
	}
	return g, err
}

// OpenStreams returns the number of streams of g that are open now.
func (g *Gateway) OpenStreams() int { return g.streams.open() }
