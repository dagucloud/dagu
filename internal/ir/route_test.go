// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
)

func TestNotRoutedBy(t *testing.T) {
	t.Parallel()

	// Two routers: ok runs after r1 and w after r2.
	depends := map[string][]string{
		"ok": {"r1"},
		"w":  {"r2"},
	}
	routed := func(step string) ir.RouteDependency { return ir.RouteDependency{Step: step, Proceeds: true} }
	notRouted := func(step string, routers ...string) ir.RouteDependency {
		return ir.RouteDependency{Step: step, NotRoutedBy: routers}
	}

	tests := []struct {
		name string
		deps []ir.RouteDependency
		want []string
	}{
		{name: "routed", deps: []ir.RouteDependency{routed("ok")}},
		{name: "after a step not routed", deps: []ir.RouteDependency{notRouted("x", "r1")}, want: []string{"r1"}},
		{name: "joins the router", deps: []ir.RouteDependency{notRouted("x", "r1"), routed("r1")}},
		{name: "joins a picked route", deps: []ir.RouteDependency{notRouted("x", "r1"), routed("ok")}},
		{name: "unrelated step", deps: []ir.RouteDependency{notRouted("x", "r1"), routed("load")}, want: []string{"r1"}},
		{name: "another router's route", deps: []ir.RouteDependency{notRouted("x", "r1"), routed("w")}, want: []string{"r1"}},
		{
			name: "continues",
			deps: []ir.RouteDependency{{Step: "x", NotRoutedBy: []string{"r1"}, Proceeds: true}},
		},
		{
			name: "router not routed",
			deps: []ir.RouteDependency{{Step: "inner", NotRoutedBy: []string{"r1"}, RoutesStep: true}, routed("ok")},
			want: []string{"r1"},
		},
		{
			name: "each router once",
			deps: []ir.RouteDependency{notRouted("x", "r1"), notRouted("y", "r2", "r1")},
			want: []string{"r1", "r2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ir.NotRoutedBy(tt.deps, func(step string) []string { return depends[step] })
			assert.Equal(t, tt.want, got)
		})
	}
}
