// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// While workload identity is off, dagu identity answers as a command that does
// not exist, and the root help does not list it.
// It replaces how help ends the process, so it does not run in parallel.
func TestIdentityCommandOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	exitCode := 0
	exitHiddenHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitHiddenHelp = os.Exit })

	_, unknown, unknownErr := h.runDagu(t, []*cobra.Command{Version()}, "identity")
	require.Error(t, unknownErr)
	for _, args := range [][]string{
		{"identity"},
		{"identity", "show"},
		{"identity", "export", "--out", t.TempDir()},
		{"identity", "issuer", "set", "server", "--yes"},
		{"identity", "rotate", "--now"},
		{"identity", "test"},
		{"identity", "test", "oidc", "--audience", "https://api.example"},
	} {
		_, stderr, err := h.runDagu(t, []*cobra.Command{Version(), Identity()}, args...)
		require.EqualError(t, err, unknownErr.Error(), args)
		assert.Equal(t, unknown, stderr, args)
	}
	for _, args := range [][]string{{"identity", "--help"}, {"identity", "issuer", "set", "--help"}} {
		exitCode = 0
		stdout, stderr, _ := h.runDagu(t, []*cobra.Command{Version(), Identity()}, args...)
		assert.Equal(t, 1, exitCode, args)
		assert.Equal(t, unknown, stderr, args)
		assert.Empty(t, stdout, args)
	}

	root := &cobra.Command{Use: "dagu"}
	root.AddCommand(Version(), Identity())
	assert.NotContains(t, root.UsageString(), identityCommandName)
}

// While workload identity is off, no help lists the identity providers of
// dagu connection add, and each is an unknown command.
// It replaces how help ends the process, so it does not run in parallel.
func TestConnectionAddIdentityOff(t *testing.T) {
	h := newNamespacesHome(t, false)
	exitCode := 0
	exitHiddenHelp = func(code int) { exitCode = code }
	t.Cleanup(func() { exitHiddenHelp = os.Exit })

	stdout, _, err := h.runDagu(t, []*cobra.Command{Connection()}, "connection", "add")
	require.NoError(t, err)
	assert.Contains(t, stdout, "google")
	assert.NotContains(t, stdout, "identity connection")

	const unknown = `unknown command "aws" for "dagu connection add"`
	_, stderr, err := h.runDagu(t, []*cobra.Command{Connection()}, "connection", "add", "aws", "prod", "--role-arn", testRoleARN)
	require.EqualError(t, err, unknown)
	assert.Contains(t, stderr, unknown)
	stdout, stderr, _ = h.runDagu(t, []*cobra.Command{Connection()}, "connection", "add", "aws", "--help")
	assert.Equal(t, 1, exitCode)
	assert.Contains(t, stderr, unknown)
	assert.Empty(t, stdout)
}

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
