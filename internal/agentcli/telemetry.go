// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Telemetry has a CLI on its own sign-in export a log event for each of its
// model requests over OTLP/HTTP in JSON, to a loopback receiver of the
// attempt that reads the usage of each (Spec 093 "Runs").
type Telemetry struct {
	// Environ, when set, returns the variables that send the CLI's log
	// events to endpoint, the URL of the receiver's logs.
	Environ func(endpoint string) []string
	// Args, when set, returns the arguments that do so. They go after the
	// prefix arguments of the CLI.
	Args func(endpoint string) []string
	// Usage returns the usage of the model request that event records, with
	// no provider, and false for an event of another kind.
	Usage func(event TelemetryEvent) (ir.ModelUsage, bool)
}

// TelemetryEvent is a log event that a CLI exported: its name and its
// attributes, each as text.
type TelemetryEvent struct {
	Name  string
	Attrs map[string]string
}

// Int returns the attribute key as an integer, or 0 when the event has no
// such integer.
func (e TelemetryEvent) Int(key string) int64 {
	n, _ := strconv.ParseInt(e.Attrs[key], 10, 64)
	return n
}
