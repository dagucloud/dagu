// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"reflect"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec/types"
	"github.com/go-viper/mapstructure/v2"
)

// defaults defines the default values for step configuration fields.
// These are applied to every step that does not explicitly set its own value.
type defaults struct {
	ContinueOn    types.ContinueOnValue `yaml:"continue_on,omitempty"`
	RetryPolicy   *retryPolicy          `yaml:"retry_policy,omitempty"`
	RepeatPolicy  *repeatPolicy         `yaml:"repeat_policy,omitempty"`
	TimeoutSec    int                   `yaml:"timeout_sec,omitempty"`
	MailOnError   *bool                 `yaml:"mail_on_error,omitempty"`
	SignalOnStop  *string               `yaml:"signal_on_stop,omitempty"`
	Env           types.EnvValue        `yaml:"env,omitempty"`
	Preconditions any                   `yaml:"preconditions,omitempty"`
	// MaxConcurrent is the concurrency limit for parallel and foreach steps
	// that omit max_concurrent. Zero means no default is configured.
	MaxConcurrent int `yaml:"max_concurrent,omitempty"`
	// The fields of a wait, as on a step. A step takes each one that it does
	// not set itself.
	WaitFor        any `yaml:"wait_for,omitempty"`
	WaitTimeoutSec any `yaml:"wait_timeout_sec,omitempty"`
	OnWaitTimeout  any `yaml:"on_wait_timeout,omitempty"`
}

// decodeDefaults decodes a raw value (from YAML) into a typed *defaults struct.
// Returns nil if raw is nil. Unknown keys cause a validation error.
func decodeDefaults(raw any) (*defaults, error) {
	if raw == nil {
		return nil, nil
	}
	if rawMap, ok := raw.(map[string]any); ok {
		if err := rejectStepTrustKeys("defaults", rawMap, "defaults", defaultsTrustHints); err != nil {
			return nil, err
		}
	}
	if err := validateDefaultMaxConcurrent(raw); err != nil {
		return nil, err
	}
	d := new(defaults)
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		ErrorUnused: true,
		Result:      d,
		TagName:     "yaml",
		DecodeHook:  typedUnionDecodeHook(),
	})
	if err != nil {
		return nil, ir.NewValidationError("defaults", raw, err)
	}
	if err := decoder.Decode(raw); err != nil {
		if errs := unknownFields(err, reflect.TypeFor[defaults](), within("defaults")); errs != nil {
			return nil, locatedErrors("defaults", raw, errs)
		}
		return nil, ir.NewValidationError("defaults", raw, err)
	}
	if _, err := d.waitFields().parse("defaults."); err != nil {
		return nil, err
	}
	return d, nil
}

// maxConcurrent returns the limit for a parallel or foreach step that omits
// max_concurrent. A nil receiver yields the built-in default.
func (d *defaults) maxConcurrent() int {
	if d != nil && d.MaxConcurrent > 0 {
		return d.MaxConcurrent
	}
	return ir.DefaultMaxConcurrent
}

// validateDefaultMaxConcurrent checks defaults.max_concurrent against the
// step-level rules, which reject fractional values the decoder would truncate.
func validateDefaultMaxConcurrent(raw any) error {
	rawMap, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	for key, value := range rawMap {
		if !strings.EqualFold(key, "max_concurrent") {
			continue
		}
		if _, err := parseMaxConcurrent("defaults.max_concurrent", value); err != nil {
			return err
		}
	}
	return nil
}

// hasRawKey reports whether raw sets key. Keys match case-insensitively, the
// way the decoder matches them to fields, so a value written in another case
// still counts as set.
func hasRawKey(raw map[string]any, key string) bool {
	for k := range raw {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// applyDefaults merges default values into a step. Override fields are set only
// when the step did not explicitly set its own value. Additive fields (env,
// preconditions) prepend default entries before the step's own entries.
//
// The raw parameter is the original map[string]any from YAML decoding. When
// available, key presence in raw is used to detect explicit values (including
// zero values like timeout_sec: 0 or mail_on_error: false). When raw is nil
// (e.g. handler steps), the function falls back to checking the step field's
// Go zero value.
func applyDefaults(s *step, d *defaults, raw map[string]any) {
	if d == nil {
		return
	}

	// shouldApply reports whether the default for key should be applied.
	// When raw is available, checks that the key was NOT explicitly set in YAML.
	// When raw is nil, falls back to checking the step field's zero value.
	shouldApply := func(key string, isZero bool) bool {
		if raw != nil {
			return !hasRawKey(raw, key)
		}
		return isZero
	}

	// Override fields: apply only if step did not explicitly set the field
	if strings.TrimSpace(s.Action) != humanTaskAction {
		if shouldApply("retry_policy", s.RetryPolicy == nil) && d.RetryPolicy != nil {
			s.RetryPolicy = d.RetryPolicy
		}
		if shouldApply("repeat_policy", s.RepeatPolicy == nil) && d.RepeatPolicy != nil {
			s.RepeatPolicy = d.RepeatPolicy
		}
		if shouldApply("timeout_sec", s.TimeoutSec == 0) && d.TimeoutSec != 0 {
			s.TimeoutSec = d.TimeoutSec
		}
		if shouldApply("mail_on_error", !s.MailOnError) && d.MailOnError != nil {
			s.MailOnError = *d.MailOnError
		}
		if shouldApply("signal_on_stop", s.SignalOnStop == nil) && d.SignalOnStop != nil {
			s.SignalOnStop = d.SignalOnStop
		}
	}
	if shouldApply("continue_on", s.ContinueOn.IsZero()) && !d.ContinueOn.IsZero() {
		s.ContinueOn = d.ContinueOn
	}
	// Kept for the fields built from it later: the max_concurrent fallback,
	// which never adds parallel or foreach to a step, foreach body steps, and
	// the fields of a wait, whose rules tell a step's own field from a default.
	s.stepDefaults = d

	// Additive fields: prepend defaults before step values
	if !d.Env.IsZero() {
		s.Env = s.Env.Prepend(d.Env)
	}
	if d.Preconditions != nil {
		if s.Preconditions == nil {
			s.Preconditions = d.Preconditions
		} else {
			s.Preconditions = combinePreconditions(d.Preconditions, s.Preconditions)
		}
	}
}

// mergeDefaults layers override on top of base. A field replaces the base
// value when overrideRaw sets its key, even to a zero value. Env and
// preconditions append to the base values instead, and an empty value clears
// them. Without overrideRaw, only non-zero override fields apply.
func mergeDefaults(base, override *defaults, overrideRaw map[string]any) *defaults {
	if base == nil {
		return override
	}
	if override == nil {
		return base
	}

	merged := *base

	shouldOverride := func(key string, hasValue bool) bool {
		if overrideRaw != nil {
			return hasRawKey(overrideRaw, key)
		}
		return hasValue
	}

	if shouldOverride("continue_on", !override.ContinueOn.IsZero()) {
		merged.ContinueOn = override.ContinueOn
	}
	if shouldOverride("retry_policy", override.RetryPolicy != nil) {
		merged.RetryPolicy = override.RetryPolicy
	}
	if shouldOverride("repeat_policy", override.RepeatPolicy != nil) {
		merged.RepeatPolicy = override.RepeatPolicy
	}
	if shouldOverride("timeout_sec", override.TimeoutSec != 0) {
		merged.TimeoutSec = override.TimeoutSec
	}
	if shouldOverride("mail_on_error", override.MailOnError != nil) {
		merged.MailOnError = override.MailOnError
	}
	if shouldOverride("signal_on_stop", override.SignalOnStop != nil) {
		merged.SignalOnStop = override.SignalOnStop
	}
	if shouldOverride("max_concurrent", override.MaxConcurrent != 0) {
		merged.MaxConcurrent = override.MaxConcurrent
	}
	if shouldOverride(waitForKey, override.WaitFor != nil) {
		merged.WaitFor = override.WaitFor
	}
	if shouldOverride(waitTimeoutSecKey, override.WaitTimeoutSec != nil) {
		merged.WaitTimeoutSec = override.WaitTimeoutSec
	}
	if shouldOverride(onWaitTimeoutKey, override.OnWaitTimeout != nil) {
		merged.OnWaitTimeout = override.OnWaitTimeout
	}
	if shouldOverride("env", !override.Env.IsZero()) {
		if len(override.Env.Entries()) == 0 {
			merged.Env = override.Env
		} else {
			merged.Env = override.Env.Prepend(merged.Env)
		}
	}
	if shouldOverride("preconditions", override.Preconditions != nil) {
		if isEmptyPreconditionsValue(override.Preconditions) {
			merged.Preconditions = override.Preconditions
		} else if merged.Preconditions == nil {
			merged.Preconditions = override.Preconditions
		} else {
			merged.Preconditions = combinePreconditions(merged.Preconditions, override.Preconditions)
		}
	}
	return &merged
}

func isEmptyPreconditionsValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

// combinePreconditions merges two precondition values into a single []any slice.
// Both values are normalized to arrays and concatenated (first before second).
func combinePreconditions(first, second any) []any {
	normalize := func(v any) []any {
		if arr, ok := v.([]any); ok {
			return arr
		}
		return []any{v}
	}
	a := normalize(first)
	b := normalize(second)
	combined := make([]any, 0, len(a)+len(b))
	combined = append(combined, a...)
	combined = append(combined, b...)
	return combined
}
