// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package schemagen writes the parts of the DAG schema that derive from the
// built-in agent CLIs: the provider names of harness.run and agent.run, the
// keys of agent.run that each CLI lacks, and the built-in tools that it
// turns on, alone or together. It also writes the table of the CLIs in the
// skill reference. Every other part of the schema and of the reference is
// written by hand.
package schemagen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// part is a value of the schema that the generator writes.
type part struct {
	// pointer is the JSON pointer of the value.
	pointer string
	value   func() any
	// expand is the number of levels of the value whose members or items
	// each take a line of their own. Deeper levels take one line.
	expand int
}

// parts are the values of the schema that the generator writes.
var parts = []part{
	{pointer: "/definitions/harnessProvider/anyOf/0/enum", value: providerNames},
	{pointer: "/definitions/agentRunActionConfig/properties/provider/anyOf/0/enum", value: providerNames},
	{pointer: "/definitions/agentRunProviderRules/allOf", value: providerRules, expand: 2},
}

// WriteFile writes the generated parts of the DAG schema at path.
func WriteFile(path string) error {
	doc, err := os.ReadFile(path) //nolint:gosec // path is the schema file that the developer passes in
	if err != nil {
		return err
	}
	out, err := Generate(doc)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return fileutil.WriteFileAtomic(path, out, 0o644)
}

// Generate returns doc, the DAG schema, with each generated part written
// from the CLI definitions, and every other byte as it was.
func Generate(doc []byte) ([]byte, error) {
	for _, p := range parts {
		start, end, err := valueSpan(doc, strings.Split(strings.TrimPrefix(p.pointer, "/"), "/"))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.pointer, err)
		}
		var b strings.Builder
		writeJSON(&b, p.value(), lineIndent(doc, start), p.expand)
		doc = append(doc[:start:start], append([]byte(b.String()), doc[end:]...)...)
	}
	return doc, nil
}

// providerNames returns the names of the built-in CLIs.
func providerNames() any {
	return agentcli.Names()
}

// providerRules returns one rule of the agent.run step for each built-in
// CLI that lacks a key of agent.run or limits its built-in tools: when the
// with of the step names the CLI as its provider, the step has none of the
// keys that the CLI lacks, and only the built-in tools that the CLI turns
// on, in the combinations that it accepts. An entry of harnesses can take
// the name of the CLI, and the rule cannot tell, so it leaves the keys that
// an entry can take to the loader.
func providerRules() any {
	var entryTakes []string
	for _, protocol := range []ir.HarnessProtocol{ir.HarnessProtocolCLI, ir.HarnessProtocolACP} {
		takes, _ := spec.AgentRunKeys(agentcli.Provider{Definition: &ir.HarnessDefinition{Protocol: protocol}})
		entryTakes = append(entryTakes, takes...)
	}
	var rules []any
	for _, cli := range agentcli.All() {
		provider := agentcli.Resolve(cli.Name, nil)
		var with object
		_, lacks := spec.AgentRunKeys(provider)
		for _, key := range lacks {
			if !slices.Contains(entryTakes, key) {
				with = append(with, member{key, false})
			}
		}
		if builtin := builtinRule(provider.Driver()); len(builtin) > 0 {
			with = append(with, member{"tools", object{{"properties", object{{"builtin", builtin}}}}})
		}
		if len(with) == 0 {
			continue
		}
		rules = append(rules, object{
			{"if", object{
				{"properties", object{{"with", object{
					{"properties", object{{"provider", object{{"type", "string"}, {"pattern", trimmedName(cli.Name)}}}}},
					{"required", []any{"provider"}},
				}}}},
				{"required", []any{"with"}},
			}},
			{"then", object{{"properties", object{{"with", object{{"properties", with}}}}}}},
		})
	}
	return rules
}

// builtinRule returns the rule of the category builtin for the driver d: a
// built-in tool that d cannot turn on is refused, a tool that turns on only
// with others needs them, and two tools that d cannot turn on together are
// refused as a pair. It returns none when d cannot turn off its own tools,
// since such a CLI takes no key tools at all.
func builtinRule(d *agentcli.Driver) object {
	if d == nil || d.Tools == nil {
		return nil
	}
	var lacked, together object
	for _, name := range spec.BuiltinToolNames() {
		if !d.Tools.Gives(name) {
			lacked = append(lacked, member{name, false})
		} else if others := d.Tools.Together(name); len(others) > 0 {
			together = append(together, member{name, others})
		}
	}
	var conflicts []any
	for _, pair := range d.Tools.Conflicts {
		conflicts = append(conflicts, object{{"required", pair[:]}})
	}
	var rule object
	if len(lacked) > 0 {
		rule = append(rule, member{"properties", lacked})
	}
	if len(together) > 0 {
		rule = append(rule, member{"dependencies", together})
	}
	if len(conflicts) > 0 {
		rule = append(rule, member{"not", object{{"anyOf", conflicts}}})
	}
	return rule
}

// trimmedName returns a pattern that matches name with any white space that
// strings.TrimSpace removes around it, as the loader reads a provider.
func trimmedName(name string) string {
	return "^" + spaceClass + "*" + regexp.QuoteMeta(name) + spaceClass + "*$"
}

// spaceClass is a class of a regular expression that matches each rune that
// strings.TrimSpace removes: those for which unicode.IsSpace holds.
var spaceClass = func() string {
	var class strings.Builder
	class.WriteByte('[')
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !unicode.IsSpace(r) {
			continue
		}
		lo := r
		for r < unicode.MaxRune && unicode.IsSpace(r+1) {
			r++
		}
		class.WriteRune(lo)
		if r > lo {
			class.WriteByte('-')
			class.WriteRune(r)
		}
	}
	class.WriteByte(']')
	return class.String()
}()

// valueSpan returns where the value at path, the segments of a JSON
// pointer, starts and ends in doc.
func valueSpan(doc []byte, path []string) (int, int, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	for _, segment := range path {
		token, err := dec.Token()
		if err != nil {
			return 0, 0, err
		}
		switch token {
		case json.Delim('{'):
			err = seekMember(dec, segment)
		case json.Delim('['):
			err = seekItem(dec, segment)
		default:
			err = fmt.Errorf("%q is in a value that is neither an object nor an array", segment)
		}
		if err != nil {
			return 0, 0, err
		}
	}
	// The decoder stops after the key, or after the item or the bracket
	// before the value, so the value starts after the separators.
	start := int(dec.InputOffset())
	for start < len(doc) && strings.IndexByte(" \t\r\n:,", doc[start]) >= 0 {
		start++
	}
	var value json.RawMessage
	if err := dec.Decode(&value); err != nil {
		return 0, 0, err
	}
	return start, int(dec.InputOffset()), nil
}

// seekMember reads the members of the object that dec is in up to the key
// name, so the next value of dec is its value.
func seekMember(dec *json.Decoder, name string) error {
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		if key == name {
			return nil
		}
		var skipped json.RawMessage
		if err := dec.Decode(&skipped); err != nil {
			return err
		}
	}
	return fmt.Errorf("no member %q", name)
}

// seekItem reads the items of the array that dec is in up to the item at
// index, so the next value of dec is that item.
func seekItem(dec *json.Decoder, index string) error {
	n, err := strconv.Atoi(index)
	if err != nil {
		return fmt.Errorf("%q is not an array index", index)
	}
	for range n {
		if !dec.More() {
			return fmt.Errorf("no item %d", n)
		}
		var skipped json.RawMessage
		if err := dec.Decode(&skipped); err != nil {
			return err
		}
	}
	if !dec.More() {
		return fmt.Errorf("no item %d", n)
	}
	return nil
}
