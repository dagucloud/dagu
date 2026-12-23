// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package runtime_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/require"
)

// Mounting a volume with a Kubernetes fsGroup makes every directory in it
// writable by the group, the grant directory of an earlier pod included.
func TestAttemptRetryGroupVolume(t *testing.T) {
	cfg := &config.Config{}
	cfg.Paths.DataDir = t.TempDir()
	mgr := runtime.NewManager(nil, nil, cfg)
	req := runtime.StepRetryRequest{Run: ir.NewDAGRunRef("test", "run"), AttemptID: "attempt", StepName: "B", FailureID: "one"}
	auth := filepath.Join(cfg.Paths.DataDir, "auth")
	grants := filepath.Join(auth, "step-retry")
	require.NoError(t, os.MkdirAll(grants, 0o700))
	for _, dir := range []string{grants, auth} {
		require.NoError(t, os.Chmod(dir, 0o770|os.ModeSetgid))
	}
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

	require.NoError(t, mgr.RetryFailedStep(t.Context(), req))
	require.NoError(t, fileutil.CheckPrivate(grants))
	info, err := os.Stat(auth)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o770), info.Mode().Perm())
}
