// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// selectedSecretPrefix starts the label of each value that a path selects from
// a secret, in the masked set.
const selectedSecretPrefix = "selected-secret:" //nolint:gosec // A mask label prefix, not a credential.

// minSelectedSecret is the length, in characters, below which a value that a
// path selects from a secret is not masked. A value that short, such as db,
// is part of too much other text.
const minSelectedSecret = 4

// maxSecretHops is how many times a part of a secret can pass from a variable
// to another. It ends the search for one that adds to itself.
const maxSecretHops = 10

// variableReference matches a reference to a variable, with a JSON path or not.
var variableReference = regexp.MustCompile(`\$\{(\w+)(\.[^}]+)?\}|\$(\w+)(\.\S+)?`)

// namedText is a text with the key that it is the value of, such as the name
// of a variable.
type namedText struct {
	name, text string
}

// selectedSecrets returns the values that a run of dag selects from secrets
// with a JSON path, such as ${DATA.password}. It reads the paths in the
// definition and in env, not those of the steps that run, so that every step
// can mask the values from the start, also one that gets them from another
// step. Both secrets and env hold NAME=value entries.
func selectedSecrets(ctx context.Context, dag *ir.DAG, env, secrets []string) []string {
	// held has the JSON values that a variable can hold: a secret, a variable
	// of env with its value, and one that a text gives it, as CONN: ${DATA}.
	held := make(map[string][]string)
	hold := func(name, value string) bool {
		if !strings.ContainsAny(value, "{[") || !json.Valid([]byte(value)) || slices.Contains(held[name], value) {
			return false
		}
		held[name] = append(held[name], value)
		return true
	}
	for _, secret := range secrets {
		name, value, _ := strings.Cut(secret, "=")
		hold(name, value)
		for _, entry := range env {
			if name, ok := strings.CutSuffix(entry, "="+value); ok {
				hold(name, value)
			}
		}
	}
	if len(held) == 0 {
		return nil
	}

	var texts []namedText
	for _, data := range [][]byte{dag.YamlData, dag.BaseConfigData} {
		// The run has loaded both, so they decode.
		docs, _ := spec.Documents(data)
		for _, doc := range docs {
			texts = appendTexts(texts, "", doc)
		}
	}
	for _, entry := range env {
		texts = appendTexts(texts, "", entry)
	}

	// The step that uses a path reports one that selects nothing.
	ctx = logger.WithLogger(ctx, logger.NewLogger(logger.WithQuiet()))
	var selected []string
	for hop, grown := 0, true; grown && hop <= maxSecretHops; hop++ {
		grown = false
		for _, t := range texts {
			for _, ref := range variableReference.FindAllStringSubmatch(t.text, -1) {
				text, name, path := ref[0], ref[1]+ref[3], ref[2]+ref[4]
				if name == "env" || name == "params" {
					// ${env.NAME} and ${params.NAME} have the whole value of NAME.
					name, path = strings.TrimPrefix(path, "."), ""
					text = "${" + name + "}"
				}
				for _, source := range held[name] {
					scope := cmnvalue.NewEnvScope(nil, false).WithEntry(name, source, cmnvalue.EnvSourceSecret)
					value, err := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{Env: scope}).
						String(ctx, text, cmnvalue.DAGEnvCompletionField(name))
					if err != nil || value == text {
						continue
					}
					if path != "" && maskable(value) && !slices.Contains(selected, value) {
						selected = append(selected, value)
					}
					grown = t.text == ref[0] && hold(t.name, value) || grown
				}
			}
		}
	}
	return selected
}

// appendTexts appends each text in value, the value of the key name.
func appendTexts(texts []namedText, name string, value any) []namedText {
	switch value := value.(type) {
	case string:
		// An item of a list can be an entry NAME=value.
		if key, text, ok := strings.Cut(value, "="); ok && name == "" {
			texts = append(texts, namedText{name: key, text: text})
		}
		texts = append(texts, namedText{name: name, text: value})
	case []any:
		for _, item := range value {
			texts = appendTexts(texts, "", item)
		}
	case map[string]any:
		for key, item := range value {
			texts = appendTexts(texts, key, item)
		}
	}
	return texts
}

// maskable reports whether value, selected from a secret, is masked. Masking a
// short value or a word of JSON would hide text that has nothing to do with it.
func maskable(value string) bool {
	// <nil> is the text of a null.
	common := []string{"true", "false", "null", "<nil>"}
	return utf8.RuneCountInString(value) >= minSelectedSecret && !slices.Contains(common, value)
}
