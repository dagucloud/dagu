// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"encoding/json"
	"time"
)

// Catalog is the tools one MCP service of a connection lists. It holds no
// secret.
type Catalog struct {
	Service  string
	ListedAt time.Time
	// Generation is the credential generation of the static mcp
	// connection whose listing saved the catalog, or 0 for any other
	// connection. A static connection's catalog of another generation
	// reads as missing.
	Generation int64
	Tools      []Tool
}

// Tool is one tool of a catalog, as the MCP server describes it.
type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	Annotations json.RawMessage
	// Hash covers the description, input schema, and annotations, so a
	// changed tool is detected. The store sets it when the catalog is saved.
	Hash string
}
