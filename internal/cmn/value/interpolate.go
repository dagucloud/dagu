// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/datapath"
)

// interpolatePattern matches ${...} and $NAME.
var interpolatePattern = regexp.MustCompile(`\$\{([^}]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// Insertion is a value that a reference put into a text.
type Insertion struct {
	// Value is the text inserted.
	Value string
	// Secret marks a value read from a secret, whole or by a JSON path.
	Secret bool
}

// Interpolate replaces each reference in raw, ${...} or $NAME, with its
// value, found by lookup alone, and returns the text and each value it
// inserted. An inserted value is kept as it is, even when it holds text
// such as ${NAME}, no command runs, and no variable of the host process is
// read. A $ after a backslash starts no reference. A reference with no
// value fails with an error that names the reference and holds no value.
func (r Resolver) Interpolate(ctx context.Context, raw string) (string, []Insertion, error) {
	var (
		out        strings.Builder
		insertions []Insertion
		last       int
	)
	for _, loc := range interpolatePattern.FindAllStringSubmatchIndex(raw, -1) {
		if isEscapedDollar(raw, loc[0]) {
			continue
		}
		token := raw[loc[0]:loc[1]]
		expr := token[1:]
		if loc[2] >= 0 {
			expr = strings.TrimSpace(raw[loc[2]:loc[3]])
		}
		inserted, ok := r.lookup(ctx, expr)
		if !ok {
			return "", nil, fmt.Errorf("the reference %s has no value", token)
		}
		out.WriteString(raw[last:loc[0]])
		out.WriteString(inserted.Value)
		insertions = append(insertions, inserted)
		last = loc[1]
	}
	if err := maskedReadsFrom(ctx).rejected(); err != nil {
		return "", nil, err
	}
	out.WriteString(raw[last:])
	return out.String(), insertions, nil
}

// lookup returns the value of the reference expr: a scoped binding such as
// env.NAME or steps.ID.outputs.NAME, a variable, a JSON path into a
// variable such as NAME.key, or a property of a step such as ID.stdout.
func (r Resolver) lookup(ctx context.Context, expr string) (Insertion, bool) {
	segments := strings.Split(expr, ".")
	if expr == "" || segments[0] == "" {
		return Insertion{}, false
	}
	scope := r.bindingScope()
	if supportedStrictBinding(segments) {
		if segments[0] == "env" {
			entry, ok := scope.Env.GetEntry(segments[1])
			if !ok {
				return Insertion{}, false
			}
			maskedReadsFrom(ctx).noteEntry(entry)
			return Insertion{Value: entry.Value, Secret: entry.Source == EnvSourceSecret}, true
		}
		value, err := bindingValue(ctx, expr, scope, true)
		if err != nil || value == nil {
			return Insertion{}, false
		}
		return Insertion{Value: FormatScalar(value)}, true
	}
	name, path := segments[0], expr[len(segments[0]):]
	if path != "" {
		if _, ok := scope.Steps[name]; ok {
			value, ok := resolveStepProperty(ctx, name, path, scope.Steps)
			return Insertion{Value: value}, ok
		}
	}
	entry, ok := scope.Env.GetEntry(name)
	if !ok || entry.Source == EnvSourceOS {
		return Insertion{}, false
	}
	maskedReadsFrom(ctx).noteEntry(entry)
	secret := entry.Source == EnvSourceSecret
	if path == "" {
		return Insertion{Value: entry.Value, Secret: secret}, true
	}
	// A path that selects null, such as a key the value lacks, has no value.
	data, ok := parseJSONValue(ctx, name, entry.Value)
	if !ok {
		return Insertion{}, false
	}
	selected, ok := datapath.Select(ctx, name, data, path)
	if !ok || selected == nil {
		return Insertion{}, false
	}
	return Insertion{Value: stringifyResolvedValue(selected), Secret: secret}, true
}
