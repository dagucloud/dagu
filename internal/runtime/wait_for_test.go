// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/require"
)

// waitLimit is the limit of a wait that a test lets run out. The first check
// has to end within it, also on a busy runner.
const waitLimit = time.Second

func withWaitFor(condition string, timeout time.Duration) stepOption {
	return func(step *ir.Step) {
		step.WaitFor = &ir.WaitFor{Conditions: []string{condition}, Timeout: timeout}
	}
}

// flakyService is an HTTP service that drops every connection without an
// answer while it is down, as a host does that the network cannot reach, and
// answers 404 while it is up.
type flakyService struct {
	*httptest.Server
	down atomic.Bool
}

func newFlakyService(t *testing.T) *flakyService {
	t.Helper()
	s := &flakyService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if s.down.Load() {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(s.Close)
	return s
}

// closedAddr returns a local TCP address that refuses connections.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// downURL returns the URL of a service that never answers. Unlike a closed
// port, no other test can take it.
func downURL(t *testing.T) string {
	t.Helper()
	service := newFlakyService(t)
	service.down.Store(true)
	return service.URL
}

// registerAttemptExecutor registers, for one test, an action that runs
// attempt in process with the number of the execution, from 1.
func registerAttemptExecutor(t *testing.T, attempt func(n int32) error) string {
	t.Helper()
	executorType := "test-attempt-" + t.Name()
	var count atomic.Int32
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return attemptExecutor(func() error { return attempt(count.Add(1)) }), nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType
}

type attemptExecutor func() error

func (attemptExecutor) SetStdout(io.Writer) {}

func (attemptExecutor) SetStderr(io.Writer) {}

func (attemptExecutor) Kill(os.Signal) error { return nil }

func (e attemptExecutor) Run(context.Context) error { return e() }

// waitUntilWaiting reports whether node waits for its service before the
// timeout expires.
func waitUntilWaiting(node func() *runtime.Node, timeout time.Duration) bool {
	return waitUntil(func() bool {
		n := node()
		return n != nil && n.State().WaitingFor != nil
	}, timeout)
}

// waitUntil reports whether done holds before the timeout expires.
func waitUntil(done func() bool, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for !done() {
		select {
		case <-deadline:
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
	return true
}

func stderrOf(t *testing.T, node *runtime.Node) string {
	t.Helper()
	data, err := os.ReadFile(node.State().Stderr)
	require.NoError(t, err)
	return string(data)
}

// Any HTTP response but 502, 503 and 504 counts as an answer, so the step
// starts at once.
func TestWaitForAnswerWithAnyStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		answer http.HandlerFunc
	}{
		{name: "NotFound", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}},
		// A redirect is not followed, so its target need not even parse.
		{name: "MalformedRedirect", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/%zz")
			w.WriteHeader(http.StatusFound)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			service := httptest.NewServer(tt.answer)
			t.Cleanup(service.Close)
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(service.URL, 10*time.Second)))

			result := plan.assertRun(t, ir.Succeeded)

			node := result.nodeByName(t, "publish")
			require.Nil(t, node.State().WaitingFor)
			require.Empty(t, stderrOf(t, node))
		})
	}
}

// A proxy or a load balancer answers 502, 503 or 504 when it cannot reach the
// service behind it, so these statuses do not end a wait.
func TestWaitForUnavailableStatus(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			t.Cleanup(service.Close)
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(service.URL, waitLimit)))

			result := plan.assertRun(t, ir.Failed)

			require.ErrorContains(t, result.nodeByName(t, "publish").State().Error,
				fmt.Sprintf("was not available within 1s: got status %d", status))
		})
	}
}

// A relative path starts at the working directory of the step, and the wait
// ends once something is at the path.
func TestWaitForFileAppears(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	dir := t.TempDir()
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("import",
		withExecutorType(succeedExecutorType),
		withWaitFor("./ready", 0),
		withWorkingDir(dir),
	))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("import") }, 10*time.Second) {
			_ = os.Mkdir(filepath.Join(dir, "ready"), 0o700)
		}
	}()

	result := plan.assertRun(t, ir.Succeeded)

	require.Regexp(t, "^wait_for: waiting for ./ready: does not exist\n"+
		"wait_for: ./ready exists after \\d+s\n$", stderrOf(t, result.nodeByName(t, "import")))
}

// A path is read as the command of the step reads it, without cleaning: ..
// leaves the folder that a symbolic link in the working directory points to,
// and a / at the end needs a folder, also after ~.
func TestWaitForPathAsWritten(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Windows resolves .. in the text of a path, also for the command of the step")
	}
	root := t.TempDir()
	release := filepath.Join(root, "releases", "v2")
	require.NoError(t, os.MkdirAll(release, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "releases", "ready"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(release, "inbox"), nil, 0o600))
	current := filepath.Join(root, "current")
	require.NoError(t, os.Symlink(release, current))
	// The home folder of the user that runs Dagu.
	t.Setenv("HOME", release)

	for _, tt := range []struct {
		name      string
		condition string
		met       bool
	}{
		{name: "ParentOfLink", condition: "../ready", met: true},
		{name: "FileAsFolder", condition: "./inbox/"},
		{name: "HomeFileAsFolder", condition: "~/inbox/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("import",
				withExecutorType(succeedExecutorType),
				withWaitFor(tt.condition, waitLimit),
				withWorkingDir(current),
			))

			if tt.met {
				plan.assertRun(t, ir.Succeeded)
				return
			}
			result := plan.assertRun(t, ir.Failed)
			require.ErrorContains(t, result.nodeByName(t, "import").State().Error, "did not exist within 1s: does not exist")
		})
	}
}

// A path is missing also when a folder in it is a file. The error names the
// path.
func TestWaitForFileTimeout(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600))
	for _, path := range []string{"missing", "notes.txt/missing"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t)
			full := filepath.Join(dir, path)
			plan := r.newPlan(t, newStep("import", withExecutorType(succeedExecutorType), withWaitFor(full, waitLimit)))

			result := plan.assertRun(t, ir.Failed)

			require.EqualError(t, result.nodeByName(t, "import").State().Error,
				"wait_for: "+full+" did not exist within 1s: does not exist")
		})
	}
}

// A path that Dagu may not look at fails the step at once, as a wait for it
// would never end.
func TestWaitForFileWithoutAccess(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the owner of a folder without permissions can still look into it")
	}

	blocked := filepath.Join(t.TempDir(), "blocked")
	require.NoError(t, os.Mkdir(blocked, 0o700))
	require.NoError(t, os.Chmod(blocked, 0))
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("import",
		withExecutorType(succeedExecutorType),
		withWaitFor(filepath.Join(blocked, "ready"), 0),
		withRetryPolicy(1, 0),
	))

	result := plan.assertRun(t, ir.Failed)

	state := result.nodeByName(t, "import").State()
	require.Equal(t, 1, state.RetryCount, "the retry_policy applies")
	require.ErrorContains(t, state.Error, "wait_for: Dagu is not allowed to look at "+filepath.Join(blocked, "ready")+": permission denied")
}

// A reference without a value fails the step, since the text left with it is
// still a valid path that never exists. Only a path checks plain variables.
// The error does not repeat the condition, which can hold a secret.
func TestWaitForReferenceWithoutValue(t *testing.T) {
	t.Parallel()

	tests := []struct{ condition, reference string }{
		{condition: "/data/${params.TYPO}/in", reference: "${params.TYPO}"},
		{condition: "/data/$INBOX/in", reference: "$INBOX"},
		{condition: "/data/${INBOX}/in", reference: "${INBOX}"},
		{condition: "https://${params.TYPO}.example.com/health", reference: "${params.TYPO}"},
	}
	for _, tt := range tests {
		t.Run(tt.condition, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("import",
				withExecutorType(succeedExecutorType),
				withWaitFor(tt.condition, waitLimit),
			))

			result := plan.assertRun(t, ir.Failed)

			require.EqualError(t, result.nodeByName(t, "import").State().Error,
				"wait_for: "+tt.reference+" has no value; give it one, or correct the reference")
		})
	}
}

// A plain variable of the run resolves.
func TestWaitForPlainVariable(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("import",
		withExecutorType(succeedExecutorType),
		withWaitFor("$INBOX", waitLimit),
		withEnvVars("INBOX="+t.TempDir()),
	))

	plan.assertRun(t, ir.Succeeded)
}

// In a URL, a $ without a variable of that name is text, as in a query such
// as $top=1.
func TestWaitForDollarInURL(t *testing.T) {
	t.Parallel()

	var query atomic.Value
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(service.Close)
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("import",
		withExecutorType(succeedExecutorType),
		withWaitFor(service.URL+"/items?$top=1", waitLimit),
	))

	plan.assertRun(t, ir.Succeeded)

	require.Equal(t, "$top=1", query.Load())
}

// A path written for Windows cannot exist on another system, so the step
// fails there, instead of waiting for good.
func TestWaitForWindowsPathElsewhere(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("Windows checks the path")
	}

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("import", withExecutorType(succeedExecutorType), withWaitFor(`C:\data\ready`, 0)))

	result := plan.assertRun(t, ir.Failed)

	require.ErrorContains(t, result.nodeByName(t, "import").State().Error, "names a path of Windows")
}

// A wait that reaches its timeout_sec fails the step, which its retry_policy
// does not run again, and counts no execution. The error gives the reason of
// the last check.
func TestWaitForTimeoutIsNotRetried(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish",
		withExecutorType(succeedExecutorType),
		withWaitFor("tcp://"+closedAddr(t), waitLimit),
		withRetryPolicy(2, 0),
	))

	result := plan.assertRun(t, ir.Failed)

	state := result.nodeByName(t, "publish").State()
	require.Equal(t, ir.NodeFailed, state.Status)
	require.Zero(t, state.RetryCount)
	require.Zero(t, state.DoneCount)
	require.ErrorContains(t, state.Error, "was not available within 1s: dial tcp ")
	require.Nil(t, state.WaitingFor)
}

// A wait that ends during the check of a later condition names that one, since
// those before it are met.
func TestWaitForTimeoutNamesLaterCondition(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	first := newFlakyService(t)
	first.down.Store(true)
	second := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(second.Close)
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), func(step *ir.Step) {
		step.WaitFor = &ir.WaitFor{Conditions: []string{first.URL, second.URL}, Timeout: waitLimit}
	}))
	go func() {
		waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second)
		first.down.Store(false)
	}()

	result := plan.assertRun(t, ir.Failed)

	require.EqualError(t, result.nodeByName(t, "publish").State().Error,
		"wait_for: "+strings.TrimPrefix(second.URL, "http://")+" was not available within 1s")
}

// The log of a wait names the host of the service, so a secret in the host is
// masked there, as in the rest of the step's log.
func TestWaitForMasksSecretsInLog(t *testing.T) {
	t.Parallel()

	addr := closedAddr(t)
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish",
		withExecutorType(succeedExecutorType),
		withWaitFor("tcp://${DB_ADDR}", waitLimit),
	))
	plan.contextOpts = []runtime.ContextOption{runtime.WithSecrets([]string{"DB_ADDR=" + addr})}

	result := plan.assertRun(t, ir.Failed)

	log := stderrOf(t, result.nodeByName(t, "publish"))
	require.Contains(t, log, "wait_for: waiting for *******: ")
	require.NotContains(t, log, addr)
}

// A condition that is wrong once its references resolve fails the step. The
// error names the entry of the list, and leaves out the value, which can hold
// a secret.
func TestWaitForInvalidAfterResolve(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish",
		withExecutorType(succeedExecutorType),
		withEnvVars("TARGET=ftp://files.example.com/?token=secret"),
		func(step *ir.Step) {
			step.WaitFor = &ir.WaitFor{Conditions: []string{"tcp://" + closedAddr(t), "${TARGET}"}, Timeout: waitLimit}
		},
	))

	result := plan.assertRun(t, ir.Failed)

	err := result.nodeByName(t, "publish").State().Error
	require.ErrorContains(t, err, "wait_for[1]: ")
	require.NotContains(t, err.Error(), "token=secret")
}

// A wait that reaches its timeout_sec is not the step's own timeout, so
// on_timeout does not retry it, also after an attempt that the step's own
// timeout ended.
func TestWaitForTimeoutIgnoresOnTimeout(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		retries int
	}{
		{name: "FirstAttempt"},
		{name: "AfterStepTimeout", retries: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			service := newFlakyService(t)
			service.down.Store(tt.retries == 0)
			executorType := "test-hang-" + t.Name()
			runtimeexec.RegisterExecutor(executorType, func(ctx context.Context, _ ir.Step) (runtimeexec.Executor, error) {
				return attemptExecutor(func() error {
					// The service goes away while the attempt runs to its timeout.
					service.down.Store(true)
					<-ctx.Done()
					return ctx.Err()
				}), nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("publish",
				withExecutorType(executorType),
				withWaitFor(service.URL, waitLimit),
				withStepTimeout(200*time.Millisecond),
				withRetryPolicy(2, 0),
				func(step *ir.Step) { step.RetryPolicy.OnTimeout = true },
			))

			result := plan.assertRun(t, ir.Failed)

			state := result.nodeByName(t, "publish").State()
			require.Equal(t, tt.retries, state.RetryCount)
			require.ErrorContains(t, state.Error, "was not available within 1s")
		})
	}
}

// A failed execution repeats a step with repeat_policy until, but a wait that
// reaches its timeout_sec fails the step, as the step's own timeout does.
func TestWaitForTimeoutIsNotRepeated(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish",
		withExecutorType(succeedExecutorType),
		withWaitFor("tcp://"+closedAddr(t), waitLimit),
		func(step *ir.Step) {
			step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
			step.RepeatPolicy.Limit = 3
		},
	))

	result := plan.assertRun(t, ir.Failed)

	node := result.nodeByName(t, "publish")
	require.Equal(t, ir.NodeFailed, node.State().Status)
	require.ErrorContains(t, node.State().Error, "was not available within 1s")
	require.Equal(t, 1, strings.Count(stderrOf(t, node), "wait_for: waiting for "), "the step waited more than once")
}

// A service that goes away during an attempt is waited for again before the
// retry.
func TestWaitForBeforeRetry(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	service := newFlakyService(t)
	attempt := registerAttemptExecutor(t, func(n int32) error {
		if n == 1 {
			service.down.Store(true)
			return errors.New("connection reset by peer")
		}
		return nil
	})
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish",
		withExecutorType(attempt),
		withWaitFor(service.URL, 0),
		withRetryPolicy(1, 0),
	))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second) {
			service.down.Store(false)
		}
	}()

	result := plan.assertRun(t, ir.Succeeded)

	node := result.nodeByName(t, "publish")
	require.Equal(t, 1, node.State().RetryCount)
	require.Nil(t, node.State().WaitingFor)
	host := strings.TrimPrefix(service.URL, "http://")
	log := stderrOf(t, node)
	require.Contains(t, log, "wait_for: waiting for "+host+": EOF\n")
	require.Contains(t, log, "wait_for: "+host+" answered after ")
}

// The log of a step tells why it waits while the wait lasts, and not only
// once an attempt has run.
func TestWaitForLogsWhileWaiting(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	service := newFlakyService(t)
	service.down.Store(true)
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(service.URL, 0)))
	line := "wait_for: waiting for " + strings.TrimPrefix(service.URL, "http://") + ": EOF\n"
	logged := make(chan bool, 1)
	go func() {
		defer service.down.Store(false)
		node := func() *runtime.Node { return plan.GetNodeByName("publish") }
		logged <- waitUntilWaiting(node, 10*time.Second) && waitUntil(func() bool {
			data, err := os.ReadFile(node().State().Stderr)
			return err == nil && strings.Contains(string(data), line)
		}, 10*time.Second)
	}()

	plan.assertRun(t, ir.Succeeded)

	require.True(t, <-logged, "the log of the step lacks %q while it waits", line)
}

// The status of a waiting step is written when the reason of its wait
// changes, and not after each check that gives the same reason.
func TestWaitForReportsReasonChange(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)
	const checks = 5 * 20 * time.Millisecond

	// The service drops each request, and then goes away.
	service := newFlakyService(t)
	service.down.Store(true)
	address := strings.TrimPrefix(service.URL, "http://")
	step := ir.Step{
		Name:           "publish",
		ExecutorConfig: ir.ExecutorConfig{Type: succeedExecutorType},
		WaitFor:        &ir.WaitFor{Conditions: []string{service.URL}},
	}
	node := runtime.NewNode(step, runtime.NodeState{})
	ctx, cancel := context.WithCancel(runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log"))
	var mu sync.Mutex
	var reasons []string
	reported := func(n int) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return len(reasons) >= n }
	}
	go func() {
		defer cancel()
		// Each step goes on for several checks with the same reason.
		if waitUntil(reported(1), 10*time.Second) {
			time.Sleep(checks)
			service.Close()
		}
		if waitUntil(reported(2), 10*time.Second) {
			time.Sleep(checks)
		}
	}()

	err := runtime.NewStepExecutor().ExecuteWithProgress(ctx, node, nil, func() {
		if wait := node.State().WaitingFor; wait != nil {
			mu.Lock()
			defer mu.Unlock()
			reasons = append(reasons, wait.Reason)
		}
	})

	require.ErrorIs(t, err, context.Canceled)
	// A check that the service cuts as it goes away can give a reason of its
	// own between the two.
	require.GreaterOrEqual(t, len(reasons), 2, "reasons: %q", reasons)
	require.Equal(t, slices.Compact(slices.Clone(reasons)), reasons)
	require.Equal(t, "EOF", reasons[0])
	require.Contains(t, reasons[len(reasons)-1], address)
}

// Conditions are checked in their order. The wait names the first one that is
// not met, and goes on with the next one once it is.
func TestWaitForSeveralConditions(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	first, second := newFlakyService(t), newFlakyService(t)
	first.down.Store(true)
	second.down.Store(true)
	host := func(s *flakyService) string { return strings.TrimPrefix(s.URL, "http://") }
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), func(step *ir.Step) {
		step.WaitFor = &ir.WaitFor{Conditions: []string{first.URL, second.URL}}
	}))
	since := make(chan string, 2)
	go func() {
		for _, service := range []*flakyService{first, second} {
			waitUntil(func() bool {
				node := plan.GetNodeByName("publish")
				if node == nil {
					return false
				}
				wait := node.State().WaitingFor
				if wait == nil || wait.Target != host(service) {
					return false
				}
				since <- wait.Since
				return true
			}, 10*time.Second)
			service.down.Store(false)
		}
		close(since)
	}()

	result := plan.assertRun(t, ir.Succeeded)

	began := <-since
	require.NotEmpty(t, began, "the wait did not name the first service")
	require.Equal(t, began, <-since, "the wait began again with the second service")
	log := stderrOf(t, result.nodeByName(t, "publish"))
	require.Regexp(t, "(?s)^wait_for: waiting for "+host(first)+": EOF\n"+
		"wait_for: waiting for "+host(second)+": EOF\n"+
		"wait_for: "+host(second)+" answered after \\d+s\n$", log)
}

// A stop ends the wait at once: on a retry, whose step still holds the
// command of the attempt before, and on a repetition, which a stop that is
// not forced lets finish.
func TestWaitForEndsOnStop(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	tests := []struct {
		name   string
		err    error
		policy stepOption
	}{
		{name: "Retry", err: errors.New("connection reset by peer"), policy: withRetryPolicy(1, 0)},
		{name: "Repeat", policy: withRepeatPolicy(true, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newFlakyService(t)
			attempt := registerAttemptExecutor(t, func(int32) error {
				service.down.Store(true)
				return tt.err
			})
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("publish", withExecutorType(attempt), withWaitFor(service.URL, 0), tt.policy))
			go func() {
				if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second) {
					plan.signal(syscall.SIGTERM)
				}
			}()

			result := plan.assertRun(t, ir.Aborted)

			result.assertNodeStatus(t, "publish", ir.NodeAborted)
			require.Nil(t, result.nodeByName(t, "publish").State().WaitingFor)
		})
	}
}

// A run that ends early without a stop, as Runner.Cancel ends it on an error
// in a precondition of another step, ends the wait too.
func TestWaitForEndsOnCancel(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor("tcp://"+closedAddr(t), 0)))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second) {
			plan.cancel(t)
		}
	}()

	result := plan.assertRun(t, ir.Aborted)

	result.assertNodeStatus(t, "publish", ir.NodeAborted)
	require.Nil(t, result.nodeByName(t, "publish").State().WaitingFor)
}

// A stop requested while a check runs wins over the answer of that check, on
// the first check and on a later one. The step has a repeat_policy, which a
// stop that is not forced lets finish, so only the wait keeps it from running.
func TestWaitForStopWinsOverAnswer(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	tests := []struct {
		name string
		// drops is the number of checks that fail before the service answers.
		drops int32
	}{
		{name: "FirstCheck"},
		{name: "LaterCheck", drops: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ran atomic.Bool
			attempt := registerAttemptExecutor(t, func(int32) error {
				ran.Store(true)
				return nil
			})
			r := setupRunner(t)
			var plan planHelper
			var checks atomic.Int32
			service := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if checks.Add(1) <= tt.drops {
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
					return
				}
				// The service answers only once the stop has been requested.
				plan.signal(syscall.SIGTERM)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(service.Close)
			plan = r.newPlan(t, newStep("publish",
				withExecutorType(attempt),
				withWaitFor("http://"+service.Listener.Addr().String(), 0),
				withRepeatPolicy(true, 0),
			))
			service.Start()

			result := plan.assertRun(t, ir.Aborted)

			result.assertNodeStatus(t, "publish", ir.NodeAborted)
			require.False(t, ran.Load(), "the step ran after the stop")
		})
	}
}

// handlerWait is the longest wait of a handler in a test that never reaches
// it.
const handlerWait = 20 * time.Second

// stoppedWait is the text of a wait that a stop of the run ended.
const stoppedWait = " when the run was stopped"

// A stop ends the wait of a handler past its first round at once, but not the
// handler: also of init, which runs before the steps, and also when the stop is
// forced. The wait counts as one that reached its longest time, so the handler
// is not retried.
func TestWaitForInHandlerEndsOnStop(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	terminate := func(plan planHelper) { plan.signal(syscall.SIGTERM) }
	force := func(plan planHelper) {
		plan.runner.Stop(plan.Context, plan.Plan, cmdutil.ForceTermination(), nil, false)
	}
	tests := []struct {
		name    string
		handler ir.HandlerType
		on      func(ir.Step) runnerOption
		stop    func(planHelper)
	}{
		{name: "Init", handler: ir.HandlerOnInit, on: withOnInit, stop: terminate},
		{name: "ForcedInit", handler: ir.HandlerOnInit, on: withOnInit, stop: force},
		{name: "Exit", handler: ir.HandlerOnExit, on: withOnExit, stop: terminate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := setupRunner(t, tt.on(newStep("notify",
				withExecutorType(succeedExecutorType),
				withWaitFor(downURL(t), handlerWait),
				withRetryPolicy(1, 0),
			)))
			plan := r.newPlan(t, successStep("publish"))
			go func() {
				if waitUntilWaiting(func() *runtime.Node { return r.runner.HandlerNode(tt.handler) }, 10*time.Second) {
					tt.stop(plan)
				}
			}()

			start := time.Now()
			plan.run()

			require.Less(t, time.Since(start), handlerWait/2)
			state := r.runner.HandlerNode(tt.handler).State()
			require.Equal(t, ir.NodeFailed, state.Status)
			require.ErrorContains(t, state.Error, "was not available"+stoppedWait+": EOF")
			require.Zero(t, state.RetryCount)
			require.Nil(t, state.WaitingFor)
		})
	}
}

// A stop during the first round of a handler does not cut it off, so the
// handler runs when its service answers.
func TestWaitForInHandlerFinishesFirstRound(t *testing.T) {
	checking, answer := make(chan struct{}), make(chan struct{})
	var checks atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if checks.Add(1) == 1 {
			close(checking)
		}
		select {
		case <-answer:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(service.Close)
	r := setupRunner(t, withOnExit(newStep("onExit",
		withExecutorType(succeedExecutorType),
		withWaitFor(service.URL, handlerWait),
	)))
	plan := r.newPlan(t, successStep("publish"))
	go func() {
		<-checking
		plan.signal(syscall.SIGTERM)
		// The service answers once the stop had time to cut the check off.
		time.Sleep(100 * time.Millisecond)
		close(answer)
	}()

	_, result := plan.run()

	result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
}

// A handler that starts after the stop checks its conditions once. When they
// are met, it runs. When they are not, on_wait_timeout decides, as for a wait
// that reached its longest time.
func TestWaitForInAbortHandlerChecksOnce(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	tests := []struct {
		name   string
		down   bool
		skip   bool
		status ir.NodeStatus
	}{
		{name: "ServiceDown", down: true, status: ir.NodeFailed},
		{name: "ServiceDownWithSkip", down: true, skip: true, status: ir.NodeSkipped},
		{name: "ServiceUp", status: ir.NodeSucceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newFlakyService(t)
			handler.down.Store(tt.down)
			opts := []stepOption{withExecutorType(succeedExecutorType), withWaitFor(handler.URL, handlerWait)}
			if tt.skip {
				opts = append(opts, skipOnWaitTimeout)
			}
			r := setupRunner(t, withOnAbort(newStep("onAbort", opts...)))
			plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(downURL(t), 0)))
			go func() {
				if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second) {
					plan.signal(syscall.SIGTERM)
				}
			}()

			start := time.Now()
			_, result := plan.run()

			require.Less(t, time.Since(start), handlerWait/2)
			result.assertNodeStatus(t, "publish", ir.NodeAborted)
			result.assertNodeStatus(t, "onAbort", tt.status)
			if tt.down {
				require.ErrorContains(t, result.nodeByName(t, "onAbort").State().Error, stoppedWait+": EOF")
			}
		})
	}
}

// A step in the foreach of a handler belongs to the handler: after a stop, it
// checks its conditions once.
func TestWaitForInHandlerForeachChecksOnce(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	r := setupRunner(t, withOnAbort(ir.Step{
		Name:           "onAbort",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
		Foreach: &ir.ForeachConfig{
			Items:         []any{"one"},
			As:            "item",
			MaxConcurrent: 1,
			Steps: []ir.Step{newStep("notify",
				withExecutorType(succeedExecutorType),
				withWaitFor(downURL(t), handlerWait),
			)},
		},
	}))
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(downURL(t), 0)))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return plan.GetNodeByName("publish") }, 10*time.Second) {
			plan.signal(syscall.SIGTERM)
		}
	}()

	start := time.Now()
	_, result := plan.run()

	require.Less(t, time.Since(start), handlerWait/2)
	result.assertNodeStatus(t, "onAbort", ir.NodeFailed)
}

// The timeout of the DAG aborts a step that waits, also one with a timeout of
// its own, which counts only for its attempts.
func TestWaitForEndsOnDAGTimeout(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name        string
		stepTimeout time.Duration
	}{
		{name: "WithoutStepTimeout"},
		{name: "WithStepTimeout", stepTimeout: time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t, withTimeout(500*time.Millisecond))
			plan := r.newPlan(t, newStep("publish",
				withExecutorType(succeedExecutorType),
				withWaitFor(downURL(t), 0),
				withStepTimeout(tt.stepTimeout),
			))

			result := plan.assertRun(t, ir.Failed)

			result.assertNodeStatus(t, "publish", ir.NodeAborted)
			require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		})
	}
}

// The deadline of the run reaches a step some time after the run, and by then
// the run has ended the wait. The error still names the deadline, and that of a
// stop the stop.
func TestWaitForErrorNamesEndOfRun(t *testing.T) {
	t.Parallel()

	timedOut, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for name, tt := range map[string]struct {
		run  context.Context
		want error
	}{
		"Deadline": {run: timedOut, want: context.DeadlineExceeded},
		"Stop":     {run: stopped, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := runtime.NewContext(t.Context(), &ir.DAG{Name: "wait"}, "run", "")
			node := runtime.NewNode(newStep("publish", withWaitFor(downURL(t), 0)), runtime.NodeState{})
			require.ErrorIs(t, runtime.WaitForConditions(ctx, node, tt.run), tt.want)
		})
	}
}

// The timeout of the DAG is no stop for the handlers after it: a handler waits
// as usual, so its message goes out once its service is back.
func TestWaitForInHandlerAfterDAGTimeout(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	service := newFlakyService(t)
	service.down.Store(true)
	r := setupRunner(t,
		withTimeout(500*time.Millisecond),
		withOnFailure(newStep("onFailure",
			withExecutorType(succeedExecutorType),
			withWaitFor(service.URL, handlerWait),
		)),
	)
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor(downURL(t), 0)))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return r.runner.HandlerNode(ir.HandlerOnFailure) }, 10*time.Second) {
			service.down.Store(false)
		}
	}()

	result := plan.assertRun(t, ir.Failed)

	result.assertNodeStatus(t, "publish", ir.NodeAborted)
	result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
}

// A run that ends early from within, as on an unmet precondition, is not
// stopped, so its handlers wait as usual.
func TestWaitForInHandlerAfterUnmetPrecondition(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	service := newFlakyService(t)
	service.down.Store(true)
	r := setupRunner(t, withOnExit(newStep("onExit",
		withExecutorType(succeedExecutorType),
		withWaitFor(service.URL, handlerWait),
	)))
	plan := r.newPlan(t, successStep("publish"))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return r.runner.HandlerNode(ir.HandlerOnExit) }, 10*time.Second) {
			service.down.Store(false)
		}
	}()
	dag := &ir.DAG{Name: "test_dag", Preconditions: []*ir.Condition{{Condition: "exit 1"}}}
	ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, filepath.Join(r.cfg.LogDir, "run.log"))

	require.NoError(t, r.runner.Run(ctx, plan.Plan, nil))

	require.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	require.Equal(t, ir.NodeSucceeded, r.runner.HandlerNode(ir.HandlerOnExit).State().Status)
}

// A handler waits before each of its attempts: its service goes away during
// the first, and the retry waits until the service is back.
func TestWaitForBeforeHandlerRetry(t *testing.T) {
	runtime.SetWaitCheckInterval(t, 20*time.Millisecond)

	service := newFlakyService(t)
	attempt := registerAttemptExecutor(t, func(n int32) error {
		if n == 1 {
			service.down.Store(true)
			return errors.New("connection reset by peer")
		}
		return nil
	})
	r := setupRunner(t, withOnExit(newStep("onExit",
		withExecutorType(attempt),
		withWaitFor(service.URL, time.Minute),
		withRetryPolicy(1, 0),
	)))
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType)))
	go func() {
		if waitUntilWaiting(func() *runtime.Node { return r.runner.HandlerNode(ir.HandlerOnExit) }, 10*time.Second) {
			service.down.Store(false)
		}
	}()

	result := plan.assertRun(t, ir.Succeeded)

	handler := result.nodeByName(t, "onExit")
	require.Equal(t, ir.NodeSucceeded, handler.State().Status)
	require.Equal(t, 1, handler.State().RetryCount)
	require.Contains(t, stderrOf(t, handler), " answered after ")
}

// A workflow test does not wait.
func TestWaitForSkippedWithoutWaits(t *testing.T) {
	t.Parallel()

	r := setupRunner(t, withSkipWaits())
	plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType), withWaitFor("tcp://"+closedAddr(t), 0)))

	plan.assertRun(t, ir.Succeeded)
}

// skipOnWaitTimeout makes a wait_for that reaches its longest time skip the
// step. It follows withWaitFor.
func skipOnWaitTimeout(step *ir.Step) {
	step.WaitFor.OnTimeout = ir.WaitTimeoutSkip
}

// A wait that reaches its longest time before the first attempt skips the
// step, as a precondition that is not met does: a later step is skipped too,
// unless the skipped step continues on skipped, and the run succeeds. The
// step names the condition, and its retry_policy does not run it.
func TestWaitForSkipBeforeFirstAttempt(t *testing.T) {
	t.Parallel()

	addr := closedAddr(t)
	var ran atomic.Bool
	r := setupRunner(t)
	plan := r.newPlan(t,
		newStep("upload",
			withProcess(t, func(context.Context, io.Writer, io.Writer) error {
				ran.Store(true)
				return nil
			}),
			withWaitFor("tcp://"+addr, waitLimit),
			skipOnWaitTimeout,
			withRetryPolicy(2, 0),
		),
		newStep("notify", withExecutorType(succeedExecutorType), withDepends("upload")),
		newStep("archive",
			withExecutorType(succeedExecutorType),
			withWaitFor("tcp://"+addr, waitLimit),
			skipOnWaitTimeout,
			withContinueOn(ir.ContinueOn{Skipped: true}),
		),
		newStep("cleanup", withExecutorType(succeedExecutorType), withDepends("archive")),
	)

	result := plan.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "upload", ir.NodeSkipped)
	result.assertNodeStatus(t, "notify", ir.NodeSkipped)
	result.assertNodeStatus(t, "archive", ir.NodeSkipped)
	result.assertNodeStatus(t, "cleanup", ir.NodeSucceeded)
	state := result.nodeByName(t, "upload").State()
	require.False(t, ran.Load(), "the skipped step ran")
	require.Zero(t, state.RetryCount)
	require.Zero(t, state.DoneCount)
	require.ErrorContains(t, state.Error, "wait_for: "+addr+" ")
	require.ErrorContains(t, state.Error, " within 1s")
	require.Nil(t, state.WaitingFor)
}

// After an attempt, a skipped wait keeps the result of that attempt: a step
// whose attempt failed fails, also after its own timeout and on_timeout, and
// a repeating step keeps the result and the output of its last execution.
// None runs again, and the attempt that ended in its wait is not counted.
func TestWaitForSkipAfterAttempt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// attempt runs the attempt, which takes the service away.
		attempt func(ctx context.Context, stdout io.Writer) error
		policy  []stepOption
		run     ir.Status
		step    ir.NodeStatus
	}{
		{
			name:    "FailedAttempt",
			attempt: func(context.Context, io.Writer) error { return errors.New("connection reset by peer") },
			policy:  []stepOption{withRetryPolicy(2, 0)},
			run:     ir.Failed,
			step:    ir.NodeFailed,
		},
		{
			name: "StepTimeout",
			attempt: func(ctx context.Context, _ io.Writer) error {
				<-ctx.Done()
				return ctx.Err()
			},
			policy: []stepOption{
				withStepTimeout(200 * time.Millisecond),
				withRetryPolicy(2, 0),
				func(step *ir.Step) { step.RetryPolicy.OnTimeout = true },
			},
			run:  ir.Failed,
			step: ir.NodeFailed,
		},
		{
			name:    "FailedRepetition",
			attempt: func(context.Context, io.Writer) error { return errors.New("connection reset by peer") },
			policy: []stepOption{func(step *ir.Step) {
				step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
				step.RepeatPolicy.Limit = 3
			}},
			run:  ir.Failed,
			step: ir.NodeFailed,
		},
		{
			name: "Repetition",
			attempt: func(_ context.Context, stdout io.Writer) error {
				_, err := io.WriteString(stdout, "uploaded\n")
				return err
			},
			policy: []stepOption{
				withRepeatPolicy(true, 0),
				func(step *ir.Step) { step.RepeatPolicy.Limit = 3 },
				withOutput("RESULT"),
			},
			run:  ir.Succeeded,
			step: ir.NodeSucceeded,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			service := newFlakyService(t)
			var attempts atomic.Int32
			opts := append([]stepOption{
				withProcess(t, func(ctx context.Context, stdout, _ io.Writer) error {
					attempts.Add(1)
					service.down.Store(true)
					return tt.attempt(ctx, stdout)
				}),
				withWaitFor(service.URL, waitLimit),
				skipOnWaitTimeout,
			}, tt.policy...)
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("upload", opts...))

			result := plan.assertRun(t, tt.run)

			node := result.nodeByName(t, "upload")
			state := node.State()
			require.Equal(t, tt.step, state.Status)
			require.Equal(t, int32(1), attempts.Load())
			require.Equal(t, 1, state.RetryCount+state.DoneCount, "the counts of the step name another number of executions")
			require.ErrorContains(t, state.Error, " within 1s")
			if tt.step == ir.NodeSucceeded {
				output := state.OutputValue
				require.NotNil(t, output, "the step lost the output of its last execution")
				require.Equal(t, "uploaded", *output)
			}
		})
	}
}

// A skipped wait before the turn that answers a person does not end the chat:
// the step waits for the person again, with the error and its last reply. A
// first turn, which no person has joined, is skipped as any step.
func TestWaitForSkipInChat(t *testing.T) {
	t.Parallel()

	reply := &ir.ChatReply{Stdout: "reply.out"}
	for _, tt := range []struct {
		name           string
		chat           *ir.NodeChat
		previousStdout string
		goesOn         bool
	}{
		{name: "Message", chat: &ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: reply}, goesOn: true},
		{name: "PushBack", previousStdout: "before.out", goesOn: true},
		{name: "FirstTurn"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			turn := &acpTurn{run: func(context.Context, io.Writer) error { return nil }}
			plan := newACPChatPlan(t, turn,
				withWaitFor("tcp://"+closedAddr(t), waitLimit), skipOnWaitTimeout)
			node := plan.GetNodeByName("plan")
			node.SetChat(tt.chat)
			if tt.chat != nil {
				node.SetOutputValue(new("earlier"))
			}
			if tt.previousStdout != "" {
				node.SetApprovalIteration(1)
				node.SetPushBackPreviousStdout(tt.previousStdout)
			}

			if !tt.goesOn {
				plan.assertRun(t, ir.Succeeded).assertNodeStatus(t, "plan", ir.NodeSkipped)
				return
			}
			result := plan.assertRun(t, ir.Waiting)
			result.assertNodeStatus(t, "plan", ir.NodeWaiting)
			result.assertNodeStatus(t, "after", ir.NodeNotStarted)
			state := node.State()
			require.Zero(t, turn.turns)
			require.ErrorContains(t, state.Error, " within 1s")
			require.Nil(t, state.WaitingFor)
			if tt.chat != nil {
				require.Equal(t, &ir.NodeChat{Reply: reply}, state.Chat)
				require.NotNil(t, state.OutputValue)
				require.Equal(t, "earlier", *state.OutputValue)
			}
		})
	}
}

// A handler skips as a step does before its first attempt, which leaves the
// status of the run alone, and fails after a failed attempt.
func TestWaitForSkipInHandler(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// attempt is nil when the handler must not run.
		attempt func() error
		run     ir.Status
		handler ir.NodeStatus
	}{
		{name: "BeforeFirstAttempt", run: ir.Succeeded, handler: ir.NodeSkipped},
		{
			name:    "AfterFailedAttempt",
			attempt: func() error { return errors.New("connection reset by peer") },
			run:     ir.Failed,
			handler: ir.NodeFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			service := newFlakyService(t)
			service.down.Store(tt.attempt == nil)
			r := setupRunner(t, withOnExit(newStep("onExit",
				withProcess(t, func(context.Context, io.Writer, io.Writer) error {
					service.down.Store(true)
					return tt.attempt()
				}),
				withWaitFor(service.URL, waitLimit),
				skipOnWaitTimeout,
				withRetryPolicy(1, 0),
			)))
			plan := r.newPlan(t, newStep("publish", withExecutorType(succeedExecutorType)))

			result := plan.assertRun(t, tt.run)

			handler := result.nodeByName(t, "onExit").State()
			require.Equal(t, tt.handler, handler.Status)
			require.ErrorContains(t, handler.Error, " within 1s")
		})
	}
}

// A step of a foreach body is skipped without running, and the foreach step
// succeeds.
func TestWaitForSkipInForeachBody(t *testing.T) {
	t.Parallel()

	var ran atomic.Bool
	body := newStep("upload",
		withProcess(t, func(context.Context, io.Writer, io.Writer) error {
			ran.Store(true)
			return nil
		}),
		withWaitFor("tcp://"+closedAddr(t), waitLimit),
		skipOnWaitTimeout,
	)
	r := setupRunner(t)
	plan := r.newPlan(t, ir.Step{
		Name:           "each",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
		Foreach:        &ir.ForeachConfig{Items: []any{"a"}, As: "item", MaxConcurrent: 1, Steps: []ir.Step{body}},
	})

	result := plan.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "each", ir.NodeSucceeded)
	require.False(t, ran.Load(), "the skipped step ran")
}
