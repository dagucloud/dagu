// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"slices"
)

// codexTurnMetadataKey is the key of client_metadata of a Responses request
// of codex that holds the metadata of its turn as a JSON text.
const codexTurnMetadataKey = "x-codex-turn-metadata"

// codexNonTurnKinds are the request_kind values of that metadata for a
// request that asks the model for no turn of the agent loop.
var codexNonTurnKinds = []string{"compaction", "prewarm", "memory"}

// codexTurnRequest is the turnRequest of codex. The CLI marks each model
// request with a kind: turn for a request of the agent loop, and one of
// codexNonTurnKinds for a request that asks for no turn. Every other
// request counts as a turn, one with an unknown kind or with no kind that
// Dagu can read included, so no request escapes the limit.
func codexTurnRequest(body []byte) bool {
	var request struct {
		ClientMetadata map[string]string `json:"client_metadata"`
	}
	if json.Unmarshal(body, &request) != nil {
		return true
	}
	var metadata struct {
		RequestKind string `json:"request_kind"`
	}
	if json.Unmarshal([]byte(request.ClientMetadata[codexTurnMetadataKey]), &metadata) != nil {
		return true
	}
	return !slices.Contains(codexNonTurnKinds, metadata.RequestKind)
}
