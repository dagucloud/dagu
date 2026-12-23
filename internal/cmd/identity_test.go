// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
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
		{"identity", "setup", "--connection", "prod"},
		{"identity", "setup", "aws", "--role-arn", testRoleARN, "--scope", "server"},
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

// dagu identity show says whether Dagu Cloud has the keys, and only when Dagu
// Cloud is the issuer.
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

// echoCloud is Dagu Cloud that serves what it is sent, or fails with err.
type echoCloud struct {
	issuer string
	err    error
}

func (echoCloud) LicenseID() string { return "lic-1" }

func (c echoCloud) PublishIdentityKeys(_ context.Context, keys identity.JWKS) (cloudconn.IdentityIssuer, error) {
	return cloudconn.IdentityIssuer{Issuer: c.issuer, JWKS: keys}, c.err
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
		"Published":       {&from, "From " + from.Format(connectionTimeLayout) + " on, 'dagu identity rotate --activate' makes it sign."},
		"NotAtCloudSoFar": {nil, "One hour after Dagu Cloud got it, 'dagu identity rotate --activate' makes it sign."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stdout, _ := printContext(t)
			require.NoError(t, printRotation(ctx, &api.IdentityStatus{Keys: []api.IdentityKey{
				{Kid: "new", State: api.IdentityKeyStateNext, ActivatableAt: test.activatableAt},
			}}, false, false))
			assert.Contains(t, stdout.String(), test.want)
		})
	}
}

// dagu identity issuer set cloud says whether Dagu Cloud took the keys. For
// another issuer it says nothing of Dagu Cloud.
func TestPrintIdentityUpload(t *testing.T) {
	t.Parallel()
	server := identity.Server{
		ID: "01900000-0000-7000-8000-000000000042", CloudURL: "https://console.example.com",
		Licensed: func(context.Context) (bool, error) { return true, nil },
	}
	cloudIssuer, err := server.IssuerURL(identity.IssuerCloud)
	require.NoError(t, err)
	for name, test := range map[string]struct {
		issuer         string
		err            error
		stdout, stderr string
	}{
		"Accepted":    {issuer: cloudIssuer, stdout: "Dagu Cloud has the server's keys.\n"},
		"Failed":      {issuer: cloudIssuer, err: errors.New("cloud is down"), stderr: "Dagu Cloud does not have the server's keys, so clouds refuse its tokens: cloud is down\nThe server sends the keys when it starts.\n"},
		"OtherIssuer": {issuer: "https://keys.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keys := &identitytest.KeyStore{}
			_, err := keys.PinIssuer(t.Context(), test.issuer)
			require.NoError(t, err)
			ctx, stdout, stderr := printContext(t)
			printIdentityUpload(ctx, cloudidentity.New(cloudidentity.Config{
				Server: server, Keys: keys, Cloud: echoCloud{issuer: cloudIssuer, err: test.err},
				State: filemonitor.NewStateStore(filepath.Join(t.TempDir(), "state.json")),
			}))
			assert.Equal(t, test.stdout, stdout.String())
			assert.Equal(t, test.stderr, stderr.String())
		})
	}
}
