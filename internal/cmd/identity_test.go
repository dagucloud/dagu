// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// An admin who takes unreadable keys for missing ones could delete them, which
// breaks every trust.
func TestIdentityShowWithoutKeys(t *testing.T) {
	t.Parallel()
	show := func(status api.IdentityStatus) string {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		require.NoError(t, printIdentity(&Context{Command: cmd}, &status, time.Now()))
		return out.String()
	}
	assert.Contains(t, show(api.IdentityStatus{}), "none yet")
	unreadable := show(api.IdentityStatus{Error: new("the key set cannot be decrypted")})
	assert.Contains(t, unreadable, "the key set cannot be decrypted")
	assert.NotContains(t, unreadable, "none yet")
}

// dagu identity show says whether Dagu Cloud has the keys, once there are any.
func TestPrintIdentityCloudUpload(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 22, 9, 30, 0, 0, time.Local)
	for name, test := range map[string]struct {
		upload *api.IdentityCloudUpload
		want   string
	}{
		"Accepted": {&api.IdentityCloudUpload{AcknowledgedAt: &at}, "has the keys since " + at.Format(connectionTimeLayout)},
		"Failed":   {&api.IdentityCloudUpload{Error: new("cloud is down")}, "does not have the keys: cloud is down"},
		"UnderWay": {&api.IdentityCloudUpload{}, "does not have the keys yet; the server is sending them"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stdout, _ := printContext(t)
			require.NoError(t, printIdentity(ctx, &api.IdentityStatus{CloudUpload: test.upload}, at))
			assert.Regexp(t, `(?m)^Dagu Cloud: +`+regexp.QuoteMeta(test.want)+`$`, stdout.String())
		})
	}
	ctx, stdout, _ := printContext(t)
	require.NoError(t, printIdentity(ctx, &api.IdentityStatus{}, at))
	assert.NotContains(t, stdout.String(), "Dagu Cloud")
}

func printContext(t *testing.T) (ctx *Context, stdout, stderr *bytes.Buffer) {
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	command := &cobra.Command{}
	command.SetOut(stdout)
	command.SetErr(stderr)
	return &Context{Context: t.Context(), Command: command}, stdout, stderr
}

// dagu identity rotate says from when the new key can sign, which nobody knows
// until Dagu Cloud has it.
func TestPrintRotation(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local)
	for name, test := range map[string]struct {
		activatableAt *time.Time
		want          string
	}{
		"Published":       {&from, "From " + from.Format(connectionTimeLayout) + " on, 'dagu identity rotate activate' makes it sign."},
		"NotAtCloudSoFar": {nil, "One hour after Dagu Cloud got it, 'dagu identity rotate activate' makes it sign."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stdout, _ := printContext(t)
			require.NoError(t, printRotation(ctx, &api.IdentityStatus{Keys: []api.IdentityKey{
				{Kid: "new", State: api.IdentityKeyStateNext, ActivatableAt: test.activatableAt},
			}}, api.IdentityRotationStepAdd))
			assert.Contains(t, stdout.String(), test.want)
		})
	}

	t.Run("Replaced", func(t *testing.T) {
		t.Parallel()
		ctx, stdout, _ := printContext(t)
		require.NoError(t, printRotation(ctx, &api.IdentityStatus{Keys: []api.IdentityKey{
			{Kid: "new", State: api.IdentityKeyStateCurrent},
		}, CloudUpload: &api.IdentityCloudUpload{Error: new("refused")}}, api.IdentityRotationStepReplace))
		out := stdout.String()
		assert.Contains(t, out, "A provider trusts the old keys, also a leaked one")
		// Every provider but Google Cloud and Vault depends on Dagu Cloud.
		cloud, script := strings.Index(out, "Dagu Cloud does not have the keys: refused."), strings.Index(out, "dagu identity setup <dag> --format keys\n")
		assert.Positive(t, cloud, out)
		assert.Greater(t, script, cloud, out)
	})
}
