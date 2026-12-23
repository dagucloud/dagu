// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/peercert"
)

func TestStartAllCommand(t *testing.T) {
	t.Parallel()

	t.Run("StartAll", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithCoordinatorEnabled())
		cancelWhenLogContains(t, th, "Scheduler initialization", "Coordinator initialization")
		th.RunCommand(t, cmd.StartAll(), test.CmdTest{
			Args: []string{
				"start-all",
				fmt.Sprintf("--port=%s", findPort(t)),
				"--coordinator.host=0.0.0.0",
				fmt.Sprintf("--coordinator.port=%s", findPort(t)),
			},
			ExpectedOut: []string{"Server initialization", "Scheduler initialization", "Coordinator initialization", "Scheduler stopped"},
		})

	})
	t.Run("StartAllWithConfig", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		cancelWhenLogContains(t, th, "Scheduler initialization", "Coordinator initialization")
		th.RunCommand(t, cmd.StartAll(), test.CmdTest{
			Args: []string{
				"start-all",
				"--config", test.TestdataPath(t, "cli/config_startall.yaml"),
				// The test's home keeps the scheduler lock apart from other tests.
				"--dagu-home", filepath.Dir(th.Config.Paths.DataDir),
				fmt.Sprintf("--coordinator.port=%s", findPort(t)),
			},
			ExpectedOut: []string{"54322", "dagu_test", "Coordinator initialization"},
		})
	})
	// The scheduler and the server share one process, which warns once.
	t.Run("WarnTestNamedDAG", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		th.CreateDAGFile(t, "smoke.test.yaml", testNamedDAG)
		cancelWhenLogContains(t, th, "Scheduler started", "Server is starting")
		th.RunCommand(t, cmd.StartAll(), test.CmdTest{
			Args: []string{"start-all", fmt.Sprintf("--port=%s", findPort(t))},
		})
		require.Equal(t, 1, strings.Count(th.LoggingOutput.String(), "smoke.test.yaml reads as a DAG"))
	})
	// start-all dials its own coordinator with peer.cert_file, which mTLS
	// refuses when the certificate lacks client authentication. It warns and
	// still starts, since local runs do not dial.
	t.Run("WarnServerOnlyCertificate", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithCoordinatorEnabled())
		certFile, keyFile := peercert.Write(t, t.TempDir(), peercert.Options{
			Name:        "server",
			DNSNames:    []string{"localhost"},
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		cancelWhenLogContains(t, th, "Scheduler started", coordinatorServing)
		th.RunCommand(t, cmd.StartAll(), test.CmdTest{
			Args: []string{
				"start-all",
				fmt.Sprintf("--port=%s", findPort(t)),
				fmt.Sprintf("--coordinator.port=%s", findPort(t)),
				"--coordinator.advertise=localhost",
				"--peer.insecure=false",
				"--peer.cert-file=" + certFile,
				"--peer.key-file=" + keyFile,
				"--peer.client-ca-file=" + certFile,
			},
			ExpectedOut: []string{"Peer certificate does not allow client authentication"},
		})
	})
	t.Run("WebPortInUse", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		_, port := test.ReserveServerListener(t)
		err := commandError(t, th, cmd.StartAll(), "start-all", "--host=127.0.0.1", "--port="+port)
		require.ErrorContains(t, err, "--port")
		require.ErrorContains(t, err, "DAGU_PORT")
	})
	t.Run("CoordinatorPortInUse", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithCoordinatorEnabled())
		_, coordinatorPort := test.ReserveServerListener(t)
		err := commandError(t, th, cmd.StartAll(),
			"start-all",
			"--host=127.0.0.1",
			"--port="+findPort(t),
			"--coordinator.host=127.0.0.1",
			"--coordinator.port="+coordinatorPort,
		)
		require.ErrorContains(t, err, "DAGU_COORDINATOR_ENABLED=false")
	})
}

// Every command that serves the API sends the identity keys to Dagu Cloud, and
// says while it cannot.
func TestServersUploadIdentityKeys(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]*cobra.Command{"server": cmd.Server(), "start-all": cmd.StartAll()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			th := test.SetupCommand(t, test.WithConfigMutator(func(cfg *config.Config) {
				cfg.WorkloadIdentityEnabled = true
				cfg.Server.Auth.Mode = config.AuthModeNone
				test.ConnectToCloud(t, cfg)
			}))
			_, err := identity.EnsureKeys(t.Context(), file.NewServerStores(th.Config).IdentityKeyStore(), time.Now())
			require.NoError(t, err)

			port := findPort(t)
			status := make(chan api.IdentityStatus, 1)
			go func() {
				defer th.Cancel()
				deadline := time.Now().Add(commandLogWaitTimeout())
				var got api.IdentityStatus
				for time.Now().Before(deadline) && (got.CloudUpload == nil || got.CloudUpload.Error == nil) {
					time.Sleep(50 * time.Millisecond)
					got = api.IdentityStatus{}
					if resp, err := http.Get("http://127.0.0.1:" + port + "/api/v1/identity"); err == nil {
						_ = json.NewDecoder(resp.Body).Decode(&got)
						_ = resp.Body.Close()
					}
				}
				status <- got
			}()
			th.RunCommand(t, command, test.CmdTest{Args: []string{name, "--host=127.0.0.1", "--port=" + port}})

			got := <-status
			require.NotNil(t, got.CloudUpload)
			require.NotNil(t, got.CloudUpload.Error)
			assert.Contains(t, *got.CloudUpload.Error, "reaching Dagu Cloud")
		})
	}
}

// A server that uses no identity gets neither a server ID nor a key, and does
// not need the license directory that would hold the ID.
func TestServersWithoutIdentities(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]func() *cobra.Command{
		"server": func() *cobra.Command { return cmd.Server() }, "start-all": cmd.StartAll,
	} {
		for _, licenseDirUsable := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/LicenseDirUsable=%t", name, licenseDirUsable), func(t *testing.T) {
				t.Parallel()
				th := test.SetupCommand(t)
				if !licenseDirUsable {
					// A file in its place fails for root and on Windows too.
					require.NoError(t, os.MkdirAll(th.Config.Paths.DataDir, 0o750))
					require.NoError(t, os.WriteFile(file.LicenseDir(th.Config), nil, 0o600))
				}
				cancelWhenLogContains(t, th, "Server is starting")
				th.RunCommand(t, command(), test.CmdTest{Args: []string{name, "--host=127.0.0.1", "--port=" + findPort(t)}})

				for _, path := range []string{"license/server_id", "identity", "cloud"} {
					_, err := os.Lstat(filepath.Join(th.Config.Paths.DataDir, filepath.FromSlash(path)))
					assert.Error(t, err, path)
				}
			})
		}
	}
}

func TestStartAllSecondInterruptTerminatesBlockedCleanup(t *testing.T) {
	t.Parallel()

	assertSecondInterruptTerminatesBlockedCleanup(t, "start-all", "All services stopped gracefully")
}
