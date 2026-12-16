// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

// acpSessionConfigKey is the reserved option listing the ACP session
// configuration options to set before the prompt (Spec 067).
const acpSessionConfigKey = "session_config"

// acpConfigOption is one requested session configuration option.
type acpConfigOption struct{ id, value string }

// parseACPSessionConfig reads session_config, a list of single-key maps from
// an option ID to a string value, keeping the order of the list.
func parseACPSessionConfig(raw any) ([]acpConfigOption, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("harness: session_config must be a list of single-key maps")
	}
	options := make([]acpConfigOption, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok || len(entry) != 1 {
			return nil, fmt.Errorf("harness: session_config[%d] must be a map with one option", i)
		}
		for id, value := range entry {
			text, ok := value.(string)
			if !ok || id == "" || text == "" {
				return nil, fmt.Errorf("harness: session_config option %q must have a non-empty string value", id)
			}
			options = append(options, acpConfigOption{id: id, value: text})
		}
	}
	return options, nil
}

// applyACPSessionConfig sets each requested option in order. Each option is
// checked against the options that the agent returned last.
func applyACPSessionConfig(ctx context.Context, conn *acp.ClientSideConnection, session acp.SessionId, current []acp.SessionConfigOption, requested []acpConfigOption) error {
	for _, want := range requested {
		if err := checkACPConfigOption(current, want); err != nil {
			return err
		}
		response, err := conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: session,
			ConfigId:  acp.SessionConfigId(want.id),
			Value:     acp.SessionConfigValueId(want.value),
		}})
		if err != nil {
			return fmt.Errorf("session_config option %q: %w", want.id, err)
		}
		if len(response.ConfigOptions) > 0 {
			current = response.ConfigOptions
		}
	}
	return nil
}

func checkACPConfigOption(current []acp.SessionConfigOption, want acpConfigOption) error {
	for _, option := range current {
		sel := option.Select
		if sel == nil || string(sel.Id) != want.id {
			if option.Boolean != nil && string(option.Boolean.Id) == want.id {
				return fmt.Errorf("session_config option %q is not a select option", want.id)
			}
			continue
		}
		if sel.Options.Ungrouped != nil {
			for _, v := range *sel.Options.Ungrouped {
				if string(v.Value) == want.value {
					return nil
				}
			}
		}
		if sel.Options.Grouped != nil {
			for _, group := range *sel.Options.Grouped {
				for _, v := range group.Options {
					if string(v.Value) == want.value {
						return nil
					}
				}
			}
		}
		return fmt.Errorf("session_config option %q does not offer value %q", want.id, want.value)
	}
	return fmt.Errorf("session_config option %q is not advertised by the agent", want.id)
}
