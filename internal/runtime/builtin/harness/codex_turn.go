// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import "encoding/json"

const (
	// codexTurnMetadataKey is the key of client_metadata of a Responses
	// request of codex that holds the metadata of its turn as a JSON text.
	codexTurnMetadataKey = "x-codex-turn-metadata"
	// codexTurnKind is the request_kind of that metadata for a request of the
	// agent loop.
	codexTurnKind = "turn"
)

// codexTurnRequest is the turnRequest of codex. The CLI marks each model
// request with a kind: turn for a request of the agent loop, and another
// kind, such as compaction, for a request that asks for no turn. A body
// that names no kind counts as a turn, so a request that Dagu cannot read
// never escapes the limit.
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
	if json.Unmarshal([]byte(request.ClientMetadata[codexTurnMetadataKey]), &metadata) != nil || metadata.RequestKind == "" {
		return true
	}
	return metadata.RequestKind == codexTurnKind
}
