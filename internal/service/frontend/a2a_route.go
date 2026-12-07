// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const a2aRealm = "Dagu A2A"

// setupA2ARoute serves the published A2A agents under the base path. While
// A2A is off, every path under it answers 404, not the UI.
func (srv *Server) setupA2ARoute(r *chi.Mux) {
	base := pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, "a2a")
	if !srv.config.Server.A2A.Enabled {
		r.Handle(base, http.NotFoundHandler())
		r.Handle(base+"/*", http.NotFoundHandler())
		return
	}
	load := func(ctx context.Context, name string) (*ir.DAG, error) {
		return srv.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{})
	}
	agents := &a2ainbound.Server{
		Registry: a2apub.New(srv.config.Paths.A2ADir, a2apub.ValidatingResolver(load)),
		Backend:  srv.apiV1.A2ABackend(),
		MaxWait:  srv.config.Server.A2A.MaxWait,
		AgentURL: func(id string) string {
			return strings.TrimRight(srv.publicURL(), "/") +
				pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, "a2a/agents/"+id)
		},
	}
	r.Group(func(r chi.Router) {
		r.Use(srv.a2aAuthMiddleware)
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
// nothing else: no session, no Basic, no query token.
func (srv *Server) a2aAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if srv.authService == nil || !srv.authService.HasAPIKeyStore() ||
			!strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(token, "dagu_") {
			a2aUnauthorized(w)
			return
		}
		key, err := srv.authService.ValidateAPIKey(r.Context(), token)
		if err != nil {
			a2aUnauthorized(w)
			return
		}
		key = authmodel.NormalizeAPIKeyMetadata(key)
		user, ok := authmodel.UserForAPIKeyAttribution(key)
		if !ok || !authmodel.HasAPIKeySurface(key.AllowedSurfaces, authmodel.APIKeySurfaceA2A) {
			a2aUnauthorized(w)
			return
		}
		ctx := authmodel.WithAPIKey(authmodel.WithUser(r.Context(), user), key)
		subject := a2aSubject(key, user)
		ctx = a2ainbound.WithSubject(ctx, subject)
		ctx = a2aAuditContext(ctx, key, user, subject)
		next.ServeHTTP(w, r.WithContext(ctx))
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

func a2aAuditContext(ctx context.Context, key *authmodel.APIKey, user *authmodel.User, subject a2ainbound.Subject) context.Context {
	source := &audit.SourceContext{
		Source:        "a2a",
		Surface:       string(authmodel.APIKeySurfaceA2A),
		RequestID:     uuid.NewString(),
		CorrelationID: uuid.NewString(),
		Transport:     "http",
		SubjectID:     user.ID,
		SubjectName:   user.Username,
		SubjectType:   subject.Type,
	}
	audit.ApplyAPIKeyCredential(source, key)
	return audit.WithSourceContext(ctx, source)
}
