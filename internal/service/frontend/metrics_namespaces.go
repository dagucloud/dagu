// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"strings"

	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/telemetry"
)

// metricNamespaces returns the namespaces that a scrape reports: each one
// whose stores cache holds, or the default namespace alone until cache has
// read the registry.
func metricNamespaces(cache *persisfile.NamespaceStoreCache) func() []telemetry.Namespace {
	return func() []telemetry.Namespace {
		listed, ok := cache.Namespaces()
		if !ok {
			return []telemetry.Namespace{metricNamespace(namespace.Namespace{Name: namespace.DefaultName}, cache.Default())}
		}
		namespaces := make([]telemetry.Namespace, 0, len(listed))
		for _, p := range listed {
			if stores, ok := cache.Get(p.ID); ok {
				namespaces = append(namespaces, metricNamespace(p, stores))
			}
		}
		return namespaces
	}
}

// metricNamespace returns the stores of p that a scrape reads.
func metricNamespace(p namespace.Namespace, stores *persisfile.NamespaceStores) telemetry.Namespace {
	ns := telemetry.Namespace{
		Name:   p.Name,
		ID:     p.ID,
		DAGs:   stores.DAGRepository,
		Runs:   []*persis.DAGRunRepository{stores.DAGRunRepository},
		Queues: stores.OwnQueueStore(),
	}
	// The default namespace's runs record no namespace in the shared queues.
	if strings.EqualFold(p.Name, namespace.DefaultName) {
		ns.ID = ""
	}
	if library, _ := stores.LibraryRuns(); library != nil {
		ns.Runs = append(ns.Runs, library)
	}
	return ns
}
