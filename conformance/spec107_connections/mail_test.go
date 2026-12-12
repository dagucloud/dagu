// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// The connection of a mail account or of smtp is checked when a step or a
// notification sends mail through it: the run's other steps run, and the
// send fails before it connects, naming the connection and why.
func TestMailAccountCheckedAtUse(t *testing.T) {
	t.Parallel()

	files := []struct {
		name string
		// unbound is the error for a server off the connection's bound
		// hosts.
		unbound string
	}{
		{name: "mail_account.yaml", unbound: "IMAP server imap.example.com:993 is not one"},
		{name: "smtp_connection.yaml", unbound: "SMTP server smtp.example.com:587 is not one"},
		// Only the run's failure notification sends through smtp.
		{name: "smtp_notification.yaml", unbound: "SMTP server smtp.example.com:587 is not one"},
	}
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
				dir, env, _ := newHome(t, opsProject)
				return dir, env
			},
			want: "connection not found",
		},
		{
			name: "UnboundHost",
			home: func(t *testing.T) (string, []string) {
				home := apiConnection(t, "pop.example.com", "https://auth.example.com/token", true)
				return home.dir, home.env
			},
		},
	}
	for _, file := range files {
		for _, tt := range tests {
			t.Run(file.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()

				want := tt.want
				if want == "" {
					want = "the token is sent only to the connection's bound hosts, and " + file.unbound
				}
				home, env := tt.home(t)
				dagu := harness.NewRunner(t)
				result := dagu.RunWithEnv(env, inOps("start", file.name)...)
				result.ExpectNonZeroExitCode()
				dagu.ExpectFileContains("executed.txt", "executed")
				expectRecorded(t, want, home, dagu.ProjectPath("."))
			})
		}
	}
}
