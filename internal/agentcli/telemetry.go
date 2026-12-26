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

// maxTokens is the most tokens that Tokens takes from an event, far above any
// request of a model, so that the sums over the events of a step do not
// overflow.
const maxTokens = 1 << 40

// Tokens returns the attribute key as a number of tokens, or 0 when the event
// has no such number.
func (e TelemetryEvent) Tokens(key string) int64 {
	n, err := strconv.ParseInt(e.Attrs[key], 10, 64)
	if err != nil || n < 0 || n > maxTokens {
		return 0
	}
	return n
}
