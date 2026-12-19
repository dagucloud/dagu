// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package git

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The result keeps &, < and > as they are instead of writing them as \u0026,
// \u003c and \u003e.
func TestGitResultKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	e := &executorImpl{stdout: &out}
	require.NoError(t, e.writeJSON(checkoutResult{Operation: "checkout", Path: "R&D/<repo>", Ref: "feature/a&b"}))

	assert.Contains(t, out.String(), `"path":"R&D/<repo>"`)
	assert.Contains(t, out.String(), `"ref":"feature/a&b"`)
}
