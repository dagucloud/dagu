// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepmock"
)

// hostValues holds the values that a case's run took from the host
// environment (Spec 101, Host Values): those of the variables that
// resolving the DAG and its steps read from the host, and of those that
// Dagu forwards to steps, except the variables it forwards by default other
// than proxy URLs, with each string and number in a value that is JSON.
// --update writes none of them, and the report masks them.
type hostValues struct {
	// vars holds each host variable, sorted by name.
	vars []hostVar
	// values holds the values of every host variable that text matches
	// wherever it holds them.
	values []string
	// short holds the short values of every host variable, which only a
	// whole value matches.
	short []string
}

// hostVar is a host variable with its values, a masker of its long ones,
// and its short ones.
type hostVar struct {
	name   string
	values []string
	masker *masking.Masker
	short  []string
}

// newHostValues returns the host values of a run whose reads ctx tracks
// (cmnvalue.TrackHostReads) and whose steps start from base.
func newHostValues(ctx context.Context, base config.BaseEnv) hostValues {
	read := cmnvalue.HostReads(ctx)
	if read == nil {
		read = make(map[string][]string)
	}
	for _, entry := range base.WithoutCredentials() {
		if name, value, ok := strings.Cut(entry, "="); ok {
			read[name] = append(read[name], value)
		}
	}
	return hostValuesOf(read)
}

// hostValuesOf returns the host values of the host variables in read, by
// name, each with the values the run took from it.
func hostValuesOf(read map[string][]string) hostValues {
	var h hostValues
	for _, name := range slices.Sorted(maps.Keys(read)) {
		if config.ForwardedByDefault(name) && !config.IsProxyURLEnv(name) {
			continue
		}
		var parts hostParts
		for _, value := range read[name] {
			parts.add(value)
		}
		if len(parts.values) == 0 && len(parts.short) == 0 {
			continue
		}
		h.vars = append(h.vars, hostVar{name: name, values: parts.values, masker: masking.NewValueMasker(parts.values), short: parts.short})
		h.values = append(h.values, parts.values...)
		h.short = append(h.short, parts.short...)
	}
	return h
}

// minHostPart is the length, in characters, below which a host value, or a
// string or number inside a JSON host value, matches only a whole value or
// member equal to it. Text that merely contains a value that short, such
// as us in us-east-1, cannot be told apart from it.
const minHostPart = 4

// hostParts collects the values of one host variable.
type hostParts struct {
	// values match wherever text holds them, and short only as a whole.
	values []string
	short  []string
}

// add adds a host variable's value, and each string and number in it when
// it is JSON, since a JSON path or the listed keys of an assertion take a
// part of it. A boolean holds one bit, so it is no host value, and neither
// is an empty value.
func (p *hostParts) add(value string) {
	p.part(value)
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			p.part(x)
		case json.Number:
			for _, text := range numberTexts(x) {
				p.part(text)
			}
		case map[string]any:
			for _, item := range x {
				walk(item)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	var decoded any
	if decodeJSON(value, &decoded) == nil {
		walk(decoded)
	}
}

// part adds text, as a short value when it is shorter than minHostPart.
func (p *hostParts) part(text string) {
	list := &p.values
	if utf8.RuneCountInString(text) < minHostPart {
		list = &p.short
	}
	if text != "" && !slices.Contains(*list, text) {
		*list = append(*list, text)
	}
}

// numberTexts returns the texts a JSON number takes: as written, as a JSON
// path resolves it, and as --update writes and compares it.
func numberTexts(n json.Number) []string {
	texts := []string{n.String(), cmnvalue.FormatScalar(cmnvalue.NormalizeJSONNumbers(n))}
	if v, ok := yamlNumber(n); ok {
		texts = append(texts, outputText(v))
	}
	return texts
}

// held returns, sorted, the names of the host variables whose values text
// holds, as written or inside a JSON string, or whose short values text
// equals.
func (h *hostValues) held(text string) []string {
	var names []string
	for _, v := range h.vars {
		if v.masker.MaskString(text) != text || slices.Contains(v.short, text) {
			names = append(names, v.name)
		}
	}
	return names
}

// equal returns, sorted, the names of the host variables that have text as
// one of their values.
func (h *hostValues) equal(text string) []string {
	var names []string
	for _, v := range h.vars {
		if slices.Contains(v.values, text) || slices.Contains(v.short, text) {
			names = append(names, v.name)
		}
	}
	return names
}

// heldIn returns, sorted, the names of the host variables that v holds: in
// its text, or as a string or number in it that equals a short part.
func (h *hostValues) heldIn(v any) []string {
	names := h.held(outputText(v))
	var items []any
	switch x := v.(type) {
	case map[string]any:
		items = slices.Collect(maps.Values(x))
	case []any:
		items = x
	}
	for _, item := range items {
		names = append(names, h.heldIn(item)...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// mask returns v as compact JSON with its host members masked, and then
// masker's values masked. The members go first, since masking a value in
// JSON text can turn the text into one string.
func (h *hostValues) mask(masker *masking.Masker, v any) json.RawMessage {
	return maskedJSON(masker, h.maskMembers(v))
}

// maskMembers returns v as JSON with each string in it that equals a short
// host part, and each number that equals a host value or a short part,
// masked, or v itself when there is none.
func (h *hostValues) maskMembers(v any) any {
	data, err := jsonutil.MarshalUnescaped(v)
	var decoded any
	if len(h.values)+len(h.short) == 0 || err != nil || decodeJSON(string(data), &decoded) != nil {
		return v
	}
	isHost := func(text string) bool { return slices.Contains(h.short, text) || slices.Contains(h.values, text) }
	changed := false
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if slices.Contains(h.short, x) {
				changed = true
				return masking.DefaultMaskString
			}
		case json.Number:
			if slices.ContainsFunc(numberTexts(x), isHost) {
				changed = true
				return masking.DefaultMaskString
			}
		case map[string]any:
			for key, item := range x {
				x[key] = walk(item)
			}
		case []any:
			for i, item := range x {
				x[i] = walk(item)
			}
		}
		return v
	}
	decoded = walk(decoded)
	if !changed {
		return v
	}
	data, _ = jsonutil.MarshalUnescaped(decoded)
	return json.RawMessage(data)
}

// hostGuard keeps the run values that hold a host value out of the
// assertions --update rewrites on one step, and records each assertion
// it keeps as written.
type hostGuard struct {
	host *hostValues
	// step is the step key as expect.steps writes it.
	step string
	// call is the step's last call, whose env names what a case can set.
	call stepmock.Call
	kept []keptValue
}

// value returns updated, the run's value of the assertion of field, with
// written in place of each part that differs from it and holds a host
// value. An object that stays an object is decided key by key, so its
// other changed keys are still written.
func (g *hostGuard) value(field string, written, updated any) any {
	merged, vars := g.merge(written, updated)
	if len(vars) > 0 {
		g.keep(field, vars)
	}
	return merged
}

// merge returns updated with each part that differs from written and holds
// a host value replaced by written, and the sorted names of the host
// variables whose values those parts hold.
func (g *hostGuard) merge(written, updated any) (any, []string) {
	if reflect.DeepEqual(written, updated) {
		return updated, nil
	}
	old, wasObject := written.(map[string]any)
	object, isObject := updated.(map[string]any)
	if !wasObject || !isObject {
		if vars := g.host.heldIn(updated); len(vars) > 0 {
			return written, vars
		}
		return updated, nil
	}
	merged := make(map[string]any, len(object))
	var vars []string
	for key, value := range object {
		var held []string
		merged[key], held = g.merge(old[key], value)
		vars = append(vars, held...)
	}
	slices.Sort(vars)
	return merged, slices.Compact(vars)
}

// variable returns updated, the call's value of the named variable, or
// written when updated differs from it and is the host's or holds a host
// value.
func (g *hostGuard) variable(name, written, updated string) string {
	if written == updated {
		return updated
	}
	vars := g.host.held(updated)
	if slices.Contains(g.call.Host, name) && !slices.Contains(vars, name) {
		vars = append(vars, name)
		slices.Sort(vars)
	}
	if len(vars) == 0 {
		return updated
	}
	g.keep(failureCallEnvPrefix+name, vars)
	return written
}

// keep records that the assertion of field stays as written because the
// run's value holds the values of the host variables vars. The variables
// of the call that hold them are the ones the case can set under env.
func (g *hostGuard) keep(field string, vars []string) {
	k := keptValue{step: g.step, field: field, vars: vars}
	inVars := func(v string) bool { return slices.Contains(vars, v) }
	for _, name := range slices.Sorted(maps.Keys(g.call.Env)) {
		value := g.call.Env[name]
		switch {
		case inVars(name) && slices.Contains(g.call.Host, name):
		// A variable forwarded by default, such as PATH, holds other text,
		// so only its own value being the host value names it.
		case config.ForwardedByDefault(name):
			if !slices.ContainsFunc(g.host.equal(value), inVars) {
				continue
			}
		case !slices.ContainsFunc(g.host.held(value), inVars):
			continue
		}
		k.env = append(k.env, name)
	}
	g.kept = append(g.kept, k)
}

// keptValue is an assertion that --update keeps as written because the
// run's value holds a host value.
type keptValue struct {
	// step and field name the assertion as its failure does. step is empty
	// for notifications.
	step  string
	field string
	// vars names, sorted, the host variables whose values the run's value
	// holds.
	vars []string
	// env names, sorted, the variables of the step's call that hold them.
	env []string
}

// String writes the kept assertion as a line of the text report.
func (k keptValue) String() string {
	var what string
	switch {
	case k.field == failureNotifications:
		what = "Notifications"
	case strings.HasPrefix(k.field, failureOutputPrefix):
		what = fmt.Sprintf("output %q", strings.TrimPrefix(k.field, failureOutputPrefix))
	case strings.HasPrefix(k.field, failureCallInputPrefix):
		what = fmt.Sprintf("input %q", strings.TrimPrefix(k.field, failureCallInputPrefix))
	case strings.HasPrefix(k.field, failureCallEnvPrefix):
		what = fmt.Sprintf("variable %q", strings.TrimPrefix(k.field, failureCallEnvPrefix))
	case k.field == failureCallRun:
		what = "command"
	default:
		what = k.field
	}
	if k.step != "" {
		what = fmt.Sprintf("Step %q %s", k.step, what)
	}
	line := fmt.Sprintf("%s kept as written because it holds the %s of %s %s", what,
		plural(len(k.vars), "value", "values"), plural(len(k.vars), "host variable", "host variables"), strings.Join(k.vars, ", "))
	if len(k.env) > 0 {
		line += "; set " + strings.Join(k.env, ", ") + " under env"
	}
	return line + "."
}
