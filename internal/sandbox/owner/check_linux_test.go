// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// TestHostCheck runs on a host that lacks the settings that
// DAGU_SANDBOX_TEST_UNFIT lists, separated by commas, and checks that Check
// names each of them, and nothing else, as does the error of a step. It
// writes the fixes that Check gives to the file DAGU_SANDBOX_TEST_FIX, if
// set, so that CI proves them by running them before the tests of
// sandboxes.
func TestHostCheck(t *testing.T) {
	unfit := os.Getenv("DAGU_SANDBOX_TEST_UNFIT")
	if unfit == "" {
		t.Skip("set DAGU_SANDBOX_TEST_UNFIT on a host that lacks settings for sandboxes")
	}
	// How Check begins to name each setting.
	settings := map[string]string{
		"apparmor":        "AppArmor restricts unprivileged user namespaces",
		"docker-seccomp":  "The seccomp profile of the container",
		"docker-apparmor": "The AppArmor profile docker-default",
		"docker-host":     "AppArmor on the host of the container restricts",
	}
	var want []string
	for name := range strings.SplitSeq(unfit, ",") {
		what, ok := settings[name]
		require.True(t, ok, "DAGU_SANDBOX_TEST_UNFIT names %q, which is none of %v", name, settings)
		want = append(want, what)
	}

	var hostErr *gvisor.HostError
	require.ErrorAs(t, owner.Check(), &hostErr)
	var got, fixes []string
	for _, need := range hostErr.Missing {
		i := slices.IndexFunc(want, func(what string) bool { return strings.HasPrefix(need.What, what) })
		assert.GreaterOrEqual(t, i, 0, "an unexpected need: %s", need.What)
		if i >= 0 {
			got = append(got, want[i])
		}
		fixes = append(fixes, need.Fix)
	}
	assert.ElementsMatch(t, want, got)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := owner.Open(ctx, host, named("unfit"))
	var stepErr *gvisor.HostError
	require.ErrorAs(t, err, &stepErr)
	assert.Equal(t, hostErr.Missing, stepErr.Missing)

	if path := os.Getenv("DAGU_SANDBOX_TEST_FIX"); path != "" {
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(fixes, "\n")+"\n"), 0o600))
	}
}
