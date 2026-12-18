// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentloop

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
)

// ParamString renders tool-call arguments as the "key=value" parameter string a
// child DAG run expects. Keys are sorted so the same arguments always produce
// the same child run ID. Each value reaches the child as one literal param:
// the parent run expands no variable in it, and it cannot end its pair early.
func ParamString(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}

	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		// Every value is quoted. The child DAG parses this with
		// spec.parseStringParams, which reads bare punctuation as parameter
		// syntax: an unquoted ["a","b"] arrives as five positional fragments.
		parts = append(parts, key+"="+quoteArgValue(formatArgValue(args[key])))
	}
	return strings.Join(parts, " ")
}

// argEscapes spells a backslash and a dollar sign as hex escapes, which the
// child's strconv.Unquote reads back. The child's parser takes a backslash
// before the closing quote as an escaped quote, and the parent run expands
// $NAME and ${NAME} in the params text, secrets included.
var argEscapes = strings.NewReplacer(`\\`, `\x5c`, `$`, `\x24`)

func quoteArgValue(value string) string {
	return argEscapes.Replace(strconv.Quote(value))
}

// MergeParams combines the parameters a step supplies itself with the arguments
// the agent chose, rendering both as the "key=value" string a child DAG run
// expects. A pinned parameter is passed through exactly as the step wrote it,
// and an argument naming one is dropped: it was never offered, so a model that
// invented it does not get to override the author.
func MergeParams(stepParams string, args map[string]any, pinned map[string]struct{}) string {
	chosen := make(map[string]any, len(args))
	for key, value := range args {
		if _, ok := pinned[key]; ok {
			continue
		}
		chosen[key] = value
	}

	rendered := ParamString(chosen)
	switch {
	case stepParams == "":
		return rendered
	case rendered == "":
		return stepParams
	default:
		return stepParams + " " + rendered
	}
}

func formatArgValue(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return cmnvalue.FormatScalar(v)
	case float64:
		// JSON numbers decode as float64; render whole numbers without a fraction.
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(encoded)
	}
}
