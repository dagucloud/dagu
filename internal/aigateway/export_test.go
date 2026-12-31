// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"context"
	"net"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// The names that the tests of package aigateway_test read.
var (
	Allow                 = allow
	UpstreamPath          = upstreamPath
	FilterRequestHeaders  = filterRequestHeaders
	FilterResponseHeaders = filterResponseHeaders
	ErrorBody             = errorBody
	CopyAnswer            = copyAnswer
)

const (
	RouteMessages        = routeMessages
	RouteCountTokens     = routeCountTokens
	RouteChatCompletions = routeChatCompletions
	RouteResponses       = routeResponses
	RouteModels          = routeModels

	RouteGenerateContent       = routeGenerateContent
	RouteStreamGenerateContent = routeStreamGenerateContent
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

// EchoesCredential reports whether s echoes cred, by the rule of the models
// reader, or why cred cannot be checked.
func EchoesCredential(cred connection.ModelCredential, s string) (bool, error) {
	echoes, err := credentialEchoes(cred)
	return err == nil && echoes.holds(s), err
}

// OpenStreams returns the number of streams of g that are open now.
func (g *Gateway) OpenStreams() int { return g.streams.open() }

// DialUpstream makes g open each connection to a provider with dial.
func (g *Gateway) DialUpstream(dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	g.client.Transport.(*http.Transport).DialContext = dial
}
