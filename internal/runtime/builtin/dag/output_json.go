// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"bytes"
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
)

// marshalOutput encodes a step's output as indented JSON that keeps &, < and >
// as they are, instead of writing them as \u0026, \u003c and \u003e.
func marshalOutput(v any) ([]byte, error) {
	data, err := jsonutil.MarshalUnescaped(v)
	if err != nil {
		return nil, err
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, data, "", "  "); err != nil {
		return nil, err
	}
	return indented.Bytes(), nil
}
