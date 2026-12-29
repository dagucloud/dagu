// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func (a *API) GetMetrics(ctx context.Context, _ api.GetMetricsRequestObject) (api.GetMetricsResponseObject, error) {
	if err := a.requireMetricsRead(ctx); err != nil {
		return nil, err
	}
	// Use promhttp handler to write metrics
	handler := promhttp.HandlerFor(a.metricsRegistry, promhttp.HandlerOpts{})

	// Create a custom response writer that implements the API response interface
	return &MetricsTextResponse{
		handler: handler,
	}, nil
}

// requireMetricsRead requires, for a scrape that is not public, a role that
// holds in every namespace, since the metrics name the DAGs of every
// namespace. Any role is enough.
func (a *API) requireMetricsRead(ctx context.Context) error {
	if a.config.Server.Metrics == config.MetricsAccessPublic {
		return nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return err
	}
	if !auth.ServerRole(user.Role, user.WorkspaceAccess).IsSet() {
		return errInsufficientPermissions
	}
	return nil
}

// MetricsTextResponse implements the response interface for metrics
type MetricsTextResponse struct {
	handler http.Handler
}

func (r *MetricsTextResponse) VisitGetMetricsResponse(w http.ResponseWriter) error {
	// Set proper content type for Prometheus metrics
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

	// Use the promhttp handler to write the metrics
	r.handler.ServeHTTP(w, &http.Request{})

	return nil
}
