// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestWaitForBuilds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want ir.WaitFor
	}{
		{
			name: "URL",
			yaml: "wait_for: https://api.github.com",
			want: ir.WaitFor{Conditions: []string{"https://api.github.com"}},
		},
		{
			name: "Object",
			yaml: "wait_for: {url: 'tcp://db.example.com:5432', timeout_sec: 60}",
			want: ir.WaitFor{Conditions: []string{"tcp://db.example.com:5432"}, Timeout: time.Minute},
		},
		{
			// The step waits in the run of each node.
			name: "CommandStepWithNodes",
			yaml: "wait_for: https://api.github.com\n    nodes: web",
			want: ir.WaitFor{Conditions: []string{"https://api.github.com"}},
		},
		{
			// The URL is checked once the reference resolves.
			name: "Reference",
			yaml: "wait_for: ${env.API_URL}",
			want: ir.WaitFor{Conditions: []string{"${env.API_URL}"}},
		},
		{
			name: "Internet",
			yaml: "wait_for: internet",
			want: ir.WaitFor{Conditions: []string{"internet"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
    `+tt.yaml+`
`))
			require.NoError(t, err)
			require.Equal(t, &tt.want, dag.Steps[0].WaitFor)
		})
	}
}

// A path counts as one on every system, also when it is written for Windows,
// so a DAG loads on Linux and runs on a Windows worker.
func TestWaitForPathBuilds(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/Volumes/nas/reports",
		"./ready",
		"../incoming/orders.done",
		"~/inbox",
		`C:\data\ready`,
		"C:/data/ready",
		`\\nas\reports`,
		`.\ready`,
		`..\incoming`,
		`~\inbox`,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
    wait_for: '`+path+`'
`))
			require.NoError(t, err)
			require.Equal(t, []string{path}, dag.Steps[0].WaitFor.Conditions)
		})
	}
}

func TestWaitForRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		message string
	}{
		{
			name:    "Scheme",
			yaml:    "wait_for: ftp://files.example.com",
			message: "must start with http://, https://, or tcp://",
		},
		{
			name:    "NoHost",
			yaml:    "wait_for: https:///path",
			message: "has no host",
		},
		{
			name:    "TCPWithoutPort",
			yaml:    "wait_for: tcp://db.example.com",
			message: "needs a port",
		},
		{
			name:    "TCPWithPath",
			yaml:    "wait_for: tcp://db.example.com:5432/orders",
			message: "has more than a host and a port",
		},
		{
			name:    "NoURL",
			yaml:    "wait_for: {timeout_sec: 60}",
			message: "wait_for.url",
		},
		{
			name:    "ZeroTimeout",
			yaml:    "wait_for: {url: 'https://api.github.com', timeout_sec: 0}",
			message: "must be a whole number greater than 0",
		},
		{
			name:    "UnknownKey",
			yaml:    "wait_for: {url: 'https://api.github.com', interval_sec: 1}",
			message: "is not a key of wait_for",
		},
		{
			name:    "List",
			yaml:    "wait_for: [https://api.github.com]",
			message: "must be a URL, or an object with url and timeout_sec",
		},
		{
			// A typing mistake does not become a file that never exists.
			name:    "Typo",
			yaml:    "wait_for: internt",
			message: "field 'wait_for': must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../",
		},
		{
			// A drive without a separator names a folder relative to the
			// current one of that drive.
			name:    "DriveRelative",
			yaml:    "wait_for: 'C:data'",
			message: "must be internet, none, a URL, or a path",
		},
		{
			name:    "FileURL",
			yaml:    "wait_for: file:///data/ready",
			message: "must start with http://, https://, or tcp://",
		},
		{
			name:    "HomeOfAnotherUser",
			yaml:    "wait_for: ~bob/inbox",
			message: "must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
    `+tt.yaml+`
`))
			require.ErrorContains(t, err, tt.message)
		})
	}
}

// A stop does not end a handler, so only its timeout_sec ends its wait.
func TestWaitForInHandlerNeedsTimeout(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
handler_on:
  failure:
    run: ./notify.sh
    wait_for: https://hooks.slack.com
`))
	require.ErrorContains(t, err, "wait_for.timeout_sec")

	_, err = LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
handler_on:
  failure:
    foreach:
      items: [a, b]
      steps:
        - id: notify
          run: ./notify.sh
          wait_for: https://hooks.slack.com
`))
	require.ErrorContains(t, err, "wait_for.timeout_sec")

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
handler_on:
  failure:
    run: ./notify.sh
    wait_for: {url: 'https://hooks.slack.com', timeout_sec: 3600}
`))
	require.NoError(t, err)
	require.Equal(t, time.Hour, dag.HandlerOn.Failure.WaitFor.Timeout)
}
