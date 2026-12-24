// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
)

func (a *API) GetOpenapiJson(ctx context.Context, _ api.GetOpenapiJsonRequestObject) (api.GetOpenapiJsonResponseObject, error) {
	swagger, err := a.loadOpenAPISpec(ctx)
	if err != nil {
		return nil, err
	}

	doc, err := toOpenAPIResponse(swagger)
	if err != nil {
		return nil, err
	}
	if !a.config.ConnectionsEnabled {
		removeEndpoints(doc, isConnectionPath)
	}
	if !a.sandboxesOn() {
		removeEndpoints(doc, isSandboxPath)
	}

	return api.GetOpenapiJson200JSONResponse(doc), nil
}

// removeEndpoints removes from doc the endpoints whose paths hidden matches,
// as a middleware that hides them does, with the tags and components that
// only those endpoints use.
func removeEndpoints(doc map[string]any, hidden func(path, mountedAPIPath string) bool) {
	paths, _ := doc["paths"].(map[string]any)
	removed := map[string]any{}
	for path, item := range paths {
		if hidden(path, "") {
			removed[path] = item
			delete(paths, path)
		}
	}
	if len(removed) == 0 {
		return
	}

	components, _ := doc["components"].(map[string]any)
	// The rest of the document, components aside, holds the references
	// that keep a component.
	rest := make(map[string]any, len(doc))
	for key, value := range doc {
		if key != "components" {
			rest[key] = value
		}
	}
	kept := referencedComponents(rest, components)
	for ref := range referencedComponents(removed, components) {
		if !kept[ref] {
			if section, ok := components[ref.section].(map[string]any); ok {
				delete(section, ref.name)
			}
		}
	}

	keptTags := operationTags(paths)
	removedTags := operationTags(removed)
	if tags, ok := doc["tags"].([]any); ok {
		doc["tags"] = slices.DeleteFunc(tags, func(tag any) bool {
			entry, _ := tag.(map[string]any)
			name, _ := entry["name"].(string)
			return removedTags[name] && !keptTags[name]
		})
	}
}

// componentRef names a component, such as the schema Connection.
type componentRef struct {
	section string
	name    string
}

const componentRefPrefix = "#/components/"

// referencedComponents returns the components that node references, and
// the ones those reference in turn.
func referencedComponents(node any, components map[string]any) map[componentRef]bool {
	found := map[componentRef]bool{}
	pending := []any{node}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch value := current.(type) {
		case map[string]any:
			for key, child := range value {
				ref, ok := child.(string)
				if key != "$ref" || !ok {
					pending = append(pending, child)
					continue
				}
				section, name, ok := strings.Cut(strings.TrimPrefix(ref, componentRefPrefix), "/")
				target := componentRef{section: section, name: name}
				if !ok || !strings.HasPrefix(ref, componentRefPrefix) || found[target] {
					continue
				}
				found[target] = true
				if entries, ok := components[section].(map[string]any); ok {
					pending = append(pending, entries[name])
				}
			}
		case []any:
			pending = append(pending, value...)
		}
	}
	return found
}

// operationTags returns the tags of the operations of paths.
func operationTags(paths map[string]any) map[string]bool {
	tags := map[string]bool{}
	for _, item := range paths {
		operations, _ := item.(map[string]any)
		for _, operation := range operations {
			fields, _ := operation.(map[string]any)
			names, _ := fields["tags"].([]any)
			for _, name := range names {
				if name, ok := name.(string); ok {
					tags[name] = true
				}
			}
		}
	}
	return tags
}

func toOpenAPIResponse(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal openapi document: %w", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("failed to unmarshal openapi document: %w", err)
	}
	return doc, nil
}
