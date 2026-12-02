// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// A mail account's connection is checked when a step uses the account: the
// run's other steps run, and the step fails before it connects, naming the
// connection and why.
func TestMailAccountCheckedAtUse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// home returns a dagu home for the case and the env that points
		// dagu at it.
		home func(t *testing.T) (string, []string)
		want string
	}{
		{
			name: "SwitchOff",
			home: func(t *testing.T) (string, []string) {
				home := apiConnection(t, "imap.example.com", "https://auth.example.com/token", true)
				// The later entry overrides the switch that newHome turns on.
				return home.dir, append(home.env, "DAGU_EXPERIMENTAL_CONNECTIONS=false")
			},
			want: "connections are not enabled",
		},
		{
			name: "Missing",
			home: func(t *testing.T) (string, []string) {
				dir, env, _ := newHome(t)
				return dir, env
			},
			want: "connection not found",
		},
		{
			name: "UnboundHost",
			home: func(t *testing.T) (string, []string) {
				home := apiConnection(t, "smtp.example.com", "https://auth.example.com/token", true)
				return home.dir, home.env
			},
			want: "the token is sent only to the connection's bound hosts, and IMAP server imap.example.com:993 is not one",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			home, env := tt.home(t)
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", "mail_account.yaml")
			result.ExpectNonZeroExitCode()
			dagu.ExpectFileContains("executed.txt", "executed")
			expectRecorded(t, tt.want, home, dagu.ProjectPath("."))
		})
	}
}
