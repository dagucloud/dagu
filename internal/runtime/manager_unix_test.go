// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package runtime_test

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/require"
)

func TestAttemptRetryUmask(t *testing.T) {
	// umask is process-wide. Only change it in a dedicated test process.
	if os.Getenv("DAGU_TEST_RETRY_UMASK") == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAttemptRetryUmask$")
		cmd.Env = append(os.Environ(), "DAGU_TEST_RETRY_UMASK=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return
	}
	cfg := &config.Config{}
	cfg.Paths.DataDir = t.TempDir()
	mgr := runtime.NewManager(nil, nil, cfg)
	req := runtime.StepRetryRequest{Run: ir.NewDAGRunRef("test", "run"), AttemptID: "attempt", StepName: "B", FailureID: "one"}
	stop := startSocketServer(t, t.Context(), mgr.SocketAddr(req.Run), func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		got, verifyErr := mgr.VerifyStepRetry(string(body), req.Run)
		if err != nil || verifyErr != nil || got != req {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	defer stop()
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)
	require.NoError(t, mgr.RetryFailedStep(t.Context(), req))
	dir := filepath.Join(cfg.Paths.DataDir, "auth", "step-retry")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	require.NoError(t, os.Chmod(dir, 0o500))
	require.NoError(t, fileutil.EnsurePrivateDir(t.Context(), dir))
	info, err = os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o500), info.Mode().Perm())
}
