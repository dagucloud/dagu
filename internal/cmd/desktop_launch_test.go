// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The report pipe carries one line of JSON and then closes; a pipe that
// gets no report closes empty.
func TestReportPipe(t *testing.T) {
	t.Parallel()

	t.Run("Report", func(t *testing.T) {
		t.Parallel()
		reader, writer, err := os.Pipe()
		require.NoError(t, err)
		pipe := &reportPipe{file: writer}
		url := "http://127.0.0.1:8080"

		pipe.send(context.Background(), launchReport{InstanceID: "instance", URL: &url, StoreKeyFingerprint: "fingerprint"})
		pipe.send(context.Background(), launchReport{InstanceID: "again"})
		pipe.close()

		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		assert.JSONEq(t, `{"instanceId":"instance","url":"http://127.0.0.1:8080","storeKeyFingerprint":"fingerprint"}`, string(data))
		assert.Equal(t, byte('\n'), data[len(data)-1])
	})

	t.Run("NoReport", func(t *testing.T) {
		t.Parallel()
		reader, writer, err := os.Pipe()
		require.NoError(t, err)

		(&reportPipe{file: writer}).close()

		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		assert.Empty(t, data)
	})
}

// A report names the listeners that do not listen and why, and the
// fingerprint of the store key, never the key.
func TestNewLaunchReport(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	key, err := crypto.ResolveKey(dataDir)
	require.NoError(t, err)

	report := newLaunchReport(context.Background(), "instance", "", errors.New("port in use"), errors.New("no socket"), dataDir)

	assert.Equal(t, launchReport{
		InstanceID:          "instance",
		TCPError:            "port in use",
		SocketError:         "no socket",
		StoreKeyFingerprint: crypto.Fingerprint(key),
	}, report)
}

func TestCheckLaunchFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "Service", args: []string{"--lifeline=stdin", "--launch-id=Launch-1", "--report-pipe=3"}},
		{name: "NoService", args: nil},
		{name: "LaunchIDWithoutLifeline", args: []string{"--launch-id=a"}, wantErr: "--launch-id needs --lifeline=stdin"},
		{name: "ReportPipeWithoutLifeline", args: []string{"--report-pipe=3"}, wantErr: "--report-pipe needs --lifeline=stdin"},
		{name: "LaunchIDForm", args: []string{"--lifeline=stdin", "--launch-id=a_b"}, wantErr: `launch ID "a_b" must be 1 to 64 letters, digits, and hyphens`},
		{name: "EmptyLaunchID", args: []string{"--lifeline=stdin", "--launch-id="}, wantErr: "must be 1 to 64"},
		{name: "ReportPipeForm", args: []string{"--lifeline=stdin", "--report-pipe=fd3"}, wantErr: `--report-pipe takes the number of an inherited pipe, not "fd3"`},
		{name: "ReportPipeRange", args: []string{"--lifeline=stdin", "--report-pipe=4294967300"}, wantErr: `not "4294967300"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := &cobra.Command{Use: "start-all"}
			for _, flag := range []commandLineFlag{lifelineFlag, launchIDFlag, reportPipeFlag} {
				registerFlag(cmd, flag)
			}
			require.NoError(t, cmd.ParseFlags(tc.args))

			_, err := runsDesktopService(cmd)

			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
