// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A negative count or wait has no meaning. A negative repeat limit was read
// as no limit at all, so the step repeated until the run was stopped.
func TestLoadRejectsNegativeStepPolicyValues(t *testing.T) {
	t.Parallel()

	load := func(policy string) error {
		_, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: a
    run: echo a
    `+policy+"\n"))
		return err
	}

	for field, policy := range map[string]string{
		"repeat_policy.limit":            "repeat_policy: {repeat: while, exit_code: [1], limit: -3}",
		"repeat_policy.interval_sec":     "repeat_policy: {repeat: while, exit_code: [1], interval_sec: -1}",
		"repeat_policy.max_interval_sec": "repeat_policy: {repeat: while, exit_code: [1], backoff: true, interval_sec: 1, max_interval_sec: -1}",
		"retry_policy.limit":             "retry_policy: {limit: -1, interval_sec: 1}",
		"retry_policy.interval_sec":      "retry_policy: {limit: 1, interval_sec: -5}",
		"retry_policy.max_interval_sec":  "retry_policy: {limit: 1, interval_sec: 1, backoff: true, max_interval_sec: -1}",
	} {
		// The same value written as a string is refused too.
		quoted := strings.NewReplacer("-3", `"-3"`, "-1", `"-1"`, "-5", `"-5"`).Replace(policy)
		t.Run(field+" as a string", func(t *testing.T) {
			t.Parallel()
			if field == "retry_policy.max_interval_sec" {
				t.Skip("this field takes only an integer")
			}
			err := load(quoted)
			require.Error(t, err)
			assert.Contains(t, err.Error(), field)
			assert.Contains(t, err.Error(), "must not be negative")
		})
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			err := load(policy)
			require.Error(t, err)
			assert.Contains(t, err.Error(), field)
			assert.Contains(t, err.Error(), "must not be negative")
		})
	}

	// These are refused as well: a block that sets no repeat mode, and a string
	// too long for an int.
	for field, policy := range map[string]string{
		"repeat_policy.limit":            "repeat_policy: {limit: -3}",
		"repeat_policy.interval_sec":     `repeat_policy: {interval_sec: "-1"}`,
		"repeat_policy.max_interval_sec": "repeat_policy: {max_interval_sec: -1}",
		"retry_policy.limit":             `retry_policy: {limit: "-99999999999999999999", interval_sec: 1}`,
		"retry_policy.interval_sec":      `retry_policy: {limit: 1, interval_sec: "-99999999999999999999"}`,
	} {
		t.Run(field+" in other forms", func(t *testing.T) {
			t.Parallel()
			assert.ErrorContains(t, load(policy), field+" must not be negative")
		})
	}

	t.Run("references are left to the run", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, load(`retry_policy: {limit: "${N}", interval_sec: "${S}"}`))
	})

	t.Run("zero stays accepted", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, load("retry_policy: {limit: 0, interval_sec: 0}"))
		require.NoError(t, load("repeat_policy: {repeat: while, exit_code: [1], limit: 0, interval_sec: 0}"))
	})
}
