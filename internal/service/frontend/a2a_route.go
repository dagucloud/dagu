// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/a2ainbound"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const a2aRealm = "Dagu A2A"

// setupA2ARoute serves the published A2A agents under the base path. While
// A2A is off, every path under it answers 404, not the UI.
func (srv *Server) setupA2ARoute(r *chi.Mux) {
	base := pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, "a2a")
	catalog := pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, ".well-known/ai-catalog.json")
	if !srv.config.Server.A2A.Enabled {
		r.Handle(catalog, http.NotFoundHandler())
		r.Handle(base, http.NotFoundHandler())
		r.Handle(base+"/*", http.NotFoundHandler())
		return
	}
	load := func(ctx context.Context, name string) (*ir.DAG, error) {
		return srv.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{})
	}
	// The registry reads within one DAG lookup scope, so the lookups of a
	// request share one walk of the DAG directory. It keeps each identity
	// while the path that the reference finds stays unchanged.
	identify := func(ctx context.Context, name string) (string, string, string, error) {
		entry, err := srv.dagRepository.Locate(ctx, name)
		if err != nil {
			return "", "", "", err
		}
		dag, err := srv.dagRepository.GetMetadata(ctx, name)
		if err != nil {
			return entry, "", "", err
		}
		return entry, dag.Location, filedagrun.DAGDirName(srv.config.Paths.DAGRunsDir, dag.Name), nil
	}
	agents := &a2ainbound.Server{
		Registry: a2apub.New(srv.config.Paths.A2ADir, a2apub.ValidatingResolver(load), identify),
		Backend:  srv.apiV1.A2ABackend(),
		MaxWait:  srv.config.Server.A2A.MaxWait,
		// The public URL already includes the base path.
		AgentURL: func(id string) string {
			return strings.TrimRight(srv.publicURL(), "/") + "/a2a/agents/" + id
		},
	}
	r.Group(func(r chi.Router) {
		r.Use(auth.ClientIPMiddleware())
		r.Use(srv.a2aAuthMiddleware)
		r.Get(catalog, agents.Catalog)
		r.Get(base+"/agents/{id}/.well-known/agent-card.json", agents.Card)
		r.Post(base+"/agents/{id}", agents.Message)
	})
	r.Handle(base, http.NotFoundHandler())
	r.Handle(base+"/*", http.NotFoundHandler())
}

func a2aUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="`+a2aRealm+`"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// a2aAuthMiddleware accepts a bearer API key that has the a2a surface and
// nothing else: no session, no Basic, no query token. Each refusal is
// audited as REST audits its own.
func (srv *Server) a2aAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deny := func(reason string, key *authmodel.APIKey) {
			srv.logA2AAuthDenied(r, reason, key)
			a2aUnauthorized(w)
		}
		header := r.Header.Get("Authorization")
		if header == "" {
			deny(auth.DenialReasonMissingCredentials, nil)
			return
		}
		scheme, token, _ := strings.Cut(header, " ")
		if srv.authService == nil || !srv.authService.HasAPIKeyStore() ||
			!strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(token, "dagu_") {
			deny(auth.DenialReasonAuthFailed, nil)
			return
		}
		key, err := srv.authService.ValidateAPIKey(r.Context(), token)
		if err != nil {
			deny(auth.DenialReasonAuthFailed, nil)
			return
		}
		key = authmodel.NormalizeAPIKeyMetadata(key)
		user, ok := authmodel.UserForAPIKeyAttribution(key)
		if !ok {
			deny(auth.DenialReasonAuthFailed, key)
			return
		}
		if !authmodel.HasAPIKeySurface(key.AllowedSurfaces, authmodel.APIKeySurfaceA2A) {
			deny(auth.DenialReasonAPIKeySurfaceDenied, key)
			return
		}
		ctx := authmodel.WithAPIKey(authmodel.WithUser(r.Context(), user), key)
		ctx = a2ainbound.WithSubject(ctx, a2aSubject(key, user))
		ctx = a2aAuditContext(ctx, r, key)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// logA2AAuthDenied records a refused A2A request with the entry REST records
// for its own refusals. key is the presented key when it validated.
func (srv *Server) logA2AAuthDenied(r *http.Request, reason string, key *authmodel.APIKey) {
	ctx := a2aAuditContext(r.Context(), r, key)
	if user, ok := authmodel.UserForAPIKeyAttribution(key); ok {
		ctx = authmodel.WithUser(ctx, user)
	}
	category, action := audit.CategorySystem, "auth_request_denied"
	if key != nil || credentialTypeFromRequest(r) == "api_key" {
		category, action = audit.CategoryAPIKey, "api_key_request_denied"
	}
	srv.apiV1.LogAudit(ctx, category, action, map[string]any{
		"result":        "denied",
		"denial_reason": reason,
		"resource_type": "a2a_request",
		"resource_id":   r.URL.Path,
		"http_method":   r.Method,
	})
}

// a2aSubject is the owner of the tasks of a key: the user or service account
// behind it, so a rotated key keeps its tasks.
func a2aSubject(key *authmodel.APIKey, user *authmodel.User) a2ainbound.Subject {
	if key.AttributionClass == authmodel.APIKeyAttributionUserOwned {
		return a2ainbound.Subject{Type: "user", ID: user.ID}
	}
	return a2ainbound.Subject{Type: "service_account", ID: user.ID}
}

// a2aAuditContext gives ctx the audit source of an A2A request. key is the
// request's API key, or nil when it presented none that validated.
func a2aAuditContext(ctx context.Context, r *http.Request, key *authmodel.APIKey) context.Context {
	source := &audit.SourceContext{
		Source:        "a2a",
		Surface:       string(authmodel.APIKeySurfaceA2A),
		RequestID:     uuid.NewString(),
		CorrelationID: uuid.NewString(),
		Transport:     "http",
	}
	if key != nil {
		audit.ApplyAPIKeyCredential(source, key)
	} else {
		source.CredentialType = credentialTypeFromRequest(r)
	}
	return audit.WithSourceContext(ctx, source)
}
