// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestSchedulerServesEveryNamespace proves two Spec 102 "Scheduling"
// bullets: the runs waiting in each namespace's queues start in that
// namespace, and a namespace created while the scheduler runs is scheduled
// without a restart.
func TestSchedulerServesEveryNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	env := append(slices.Clone(in.env), fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t)))
	scheduler := in.dagu.StartWithEnv(env, "scheduler")
	t.Cleanup(func() {
		if t.Failed() {
			scheduler.Stop()
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})

	in.run(t, "enqueue", "--namespace", "intraday", "forecast").ExpectExitCode(0)
	require.Equal(t, "intraday", in.waitNamespaceOf(t, "forecast"))

	in.run(t, "namespace", "create", "weather").ExpectExitCode(0)
	in.writeDAG(t, "namespaces/weather/nowcast.yaml")
	in.run(t, "enqueue", "--namespace", "weather", "nowcast").ExpectExitCode(0)
	require.Equal(t, "weather", in.waitNamespaceOf(t, "nowcast"))
}

// TestSchedulerServesMigratedNamespace proves Spec 102 "Changed on Disk" and
// "Scheduling" for a v2 workspace: the namespace migration makes of it has an
// empty DAG directory, since its DAG file runs in place, it is not missing,
// and the runs waiting in its queues start in it.
func TestSchedulerServesMigratedNamespace(t *testing.T) {
	t.Parallel()
	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "invoices")
	invoices := in.write(t, "dags/invoices.yaml", fmt.Sprintf("labels:\n  - workspace: billing\n"+
		"steps:\n  - run: printf '%%s' \"$DAGU_NAMESPACE\" > '%s'\n", filepath.ToSlash(out)))
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}
	in.serve(t, false, auth, func(base string) {
		code, body := post(t, base+"/workspaces", login(t, base), `{"name":"billing"}`)
		require.Equal(t, http.StatusCreated, code, body)
	})

	scheduler := in.dagu.StartWithEnv(append(slices.Clone(in.env), "DAGU_EXPERIMENTAL_NAMESPACES=true",
		fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", harness.FreePort(t))), "scheduler")
	t.Cleanup(func() {
		if t.Failed() {
			scheduler.Stop()
			t.Logf("scheduler output:\n%s", scheduler.FailureOutput())
		}
	})
	require.Eventually(t, func() bool {
		list := in.run(true, nil, "namespace", "list")
		return list.ExitCode() == 0 && regexp.MustCompile(`(?m)^billing\s+billing\s+active\s`).MatchString(list.Stdout())
	}, harness.WaitTimeout(t), 200*time.Millisecond, "billing is not listed as active")
	entries, err := os.ReadDir(filepath.Join(in.home, "namespaces", "billing"))
	require.NoError(t, err)
	require.Empty(t, entries)
	require.FileExists(t, invoices)

	in.run(true, nil, "enqueue", "--namespace", "billing", invoices).ExpectExitCode(0)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(out)
		return err == nil && string(data) == "billing"
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the queued run did not start in billing")
}

// waitNamespaceOf waits until the DAG name has run and returns the
// DAGU_NAMESPACE its run got.
func (in namespacesInstall) waitNamespaceOf(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(in.out, name)
	require.Eventually(t, func() bool {
		info, err := os.Stat(path)
		return err == nil && info.Size() > 0
	}, harness.WaitTimeout(t), 100*time.Millisecond, "%s did not run", name)
	return in.namespaceOf(t, name)
}
