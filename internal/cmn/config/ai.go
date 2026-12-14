// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Spec 093, "Configuration". The block ai sets how Dagu reads the model
// catalogs of model connections and whether model steps must use one. A
// value of the wrong type or out of its range stops Dagu at start, and the
// error names the key, the expected type or range, and the value. An unknown
// key is a warning and is ignored, so a newer file does not stop an older
// binary. The block is file only: no environment variable sets it or a key
// of it.

// Defaults of the block ai.
const (
	defaultAIModelsRefreshHours = 24
	defaultAIModelsTimeoutSec   = 20
)

// Ranges of the keys of the block ai.
const (
	aiModelsRefreshHoursMax = 720
	aiModelsTimeoutSecMin   = 1
	aiModelsTimeoutSecMax   = 300
)

// AIConfig is the block ai after the checks.
type AIConfig struct {
	// ModelsRefresh is the age after which a reader of a model catalog
	// starts a read of it. Zero reads a catalog only on a create, a change,
	// or a Reload.
	ModelsRefresh time.Duration
	// ModelsTimeout limits one read of a model catalog. It is positive in a
	// loaded configuration.
	ModelsTimeout time.Duration
	// RequireConnections makes a step that would use a CLI's own sign-in, or
	// the provider keys of chat.completion, fail admission.
	RequireConnections bool
}

// ModelCatalog returns the refresh age and the read timeout of model
// catalogs: the loaded values, or the defaults for a Config that the loader
// did not build.
func (c AIConfig) ModelCatalog() (refresh, timeout time.Duration) {
	if c.ModelsTimeout == 0 {
		return defaultAIModelsRefreshHours * time.Hour, defaultAIModelsTimeoutSec * time.Second
	}
	return c.ModelsRefresh, c.ModelsTimeout
}

// aiSettings reports each key of the block ai with the value that applies,
// from the file or the default, and its source. The source comes from the
// block that loadAIConfig parses.
func (l *ConfigLoader) aiSettings(c AIConfig) []Setting {
	block, _ := l.v.Get("ai").(map[string]any)
	refresh, timeout := c.ModelCatalog()
	values := []struct{ key, value string }{
		{"models_refresh_hours", strconv.FormatInt(int64(refresh/time.Hour), 10)},
		{"models_timeout_sec", strconv.FormatInt(int64(timeout/time.Second), 10)},
		{"require_connections", strconv.FormatBool(c.RequireConnections)},
	}
	settings := make([]Setting, 0, len(values))
	for _, v := range values {
		source := SourceDefault
		if _, set := block[v.key]; set {
			source = SourceFile
		}
		settings = append(settings, Setting{Key: "ai." + v.key, Value: v.value, Source: source})
	}
	return settings
}

// parseAIConfig checks the raw block and returns the typed configuration
// with a warning for each unknown key. raw is the value of the key ai, and
// present reports whether the file sets the key, also to null.
func parseAIConfig(raw any, present bool) (AIConfig, []string, error) {
	cfg := AIConfig{
		ModelsRefresh: defaultAIModelsRefreshHours * time.Hour,
		ModelsTimeout: defaultAIModelsTimeoutSec * time.Second,
	}
	if raw == nil && !present {
		return cfg, nil, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return cfg, nil, fmt.Errorf("config: key %q: expected an object, got %s", "ai", showConfigValue(raw))
	}
	var warnings []string
	for _, key := range sortedMapKeys(block) {
		value := block[key]
		switch key {
		case "models_refresh_hours":
			hours, err := aiInt(key, value, 0, aiModelsRefreshHoursMax)
			if err != nil {
				return cfg, nil, err
			}
			cfg.ModelsRefresh = time.Duration(hours) * time.Hour
		case "models_timeout_sec":
			seconds, err := aiInt(key, value, aiModelsTimeoutSecMin, aiModelsTimeoutSecMax)
			if err != nil {
				return cfg, nil, err
			}
			cfg.ModelsTimeout = time.Duration(seconds) * time.Second
		case "require_connections":
			required, ok := value.(bool)
			if !ok {
				return cfg, nil, fmt.Errorf("config: key %q: expected a boolean, got %s", "ai."+key, showConfigValue(value))
			}
			cfg.RequireConnections = required
		default:
			warnings = append(warnings, fmt.Sprintf("config: unknown key %q in the block ai is ignored", "ai."+key))
		}
	}
	return cfg, warnings, nil
}

// aiInt checks the integer key of the block ai against its range.
func aiInt(key string, value any, minimum, maximum int64) (int64, error) {
	number, valid := configInt(value)
	if !valid || number < minimum || number > maximum {
		return 0, fmt.Errorf("config: key %q: expected an integer from %d to %d, got %s",
			"ai."+key, minimum, maximum, showConfigValue(value))
	}
	return number, nil
}

// loadAIConfig reads the block ai of the file. A key set to null is a leaf
// among the keys of the configuration reader, and a block is not.
func (l *ConfigLoader) loadAIConfig(cfg *Config) error {
	parsed, warnings, err := parseAIConfig(l.v.Get("ai"), slices.Contains(l.v.AllKeys(), "ai"))
	if err != nil {
		return err
	}
	l.warnings = append(l.warnings, warnings...)
	cfg.AI = parsed
	return nil
}
