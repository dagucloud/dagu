// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// SetRunningStatusSnapshotForTest makes the agent write its delayed
// running-status snapshot when snapshot is closed, instead of after a fixed
// delay.
func SetRunningStatusSnapshotForTest(a *Agent, snapshot <-chan time.Time) {
	a.runningStatusSnapshot = snapshot
}

// SetCancelRequestPollForTest makes the agent check for a durable cancel
// request at interval instead of the default interval.
func SetCancelRequestPollForTest(a *Agent, interval time.Duration) {
	a.cancelRequestPoll = interval
}

// SetStopResendForTest makes the agent send a stop that is under way again
// at interval instead of the default interval.
func SetStopResendForTest(a *Agent, interval time.Duration) {
	a.stopResend = interval
}

// RetryNodesForTest returns runtime retry nodes for the supplied DAG and status.
func RetryNodesForTest(dag *ir.DAG, status *ir.DAGRunStatus) ([]*runtime.Node, error) {
	a := &Agent{
		dag:         dag,
		retryTarget: status,
	}
	return a.retryNodes()
}

// RetryPlanForTest builds the agent's default retry plan from a persisted
// status so tests cover forwarding of checkpoint-resume intent.
func RetryPlanForTest(dag *ir.DAG, status *ir.DAGRunStatus) (*runtime.Plan, error) {
	a := &Agent{dag: dag, retryTarget: status}
	nodes, err := a.retryNodes()
	if err != nil {
		return nil, err
	}
	return a.setupDefaultRetryPlan(context.Background(), nodes)
}

func RuntimeConfigVarsForTest(
	defaultEnvs []string,
	defaultSecrets []string,
	dagEnv []string,
	selectedEnvs []string,
	selectedSecrets []string,
	secretEnvs []string,
) map[string]string {
	return runtimeConfigScope(nil, dagEnv, resolvedProfileValues{
		defaultEnvs:     defaultEnvs,
		defaultSecrets:  defaultSecrets,
		selectedEnvs:    selectedEnvs,
		selectedSecrets: selectedSecrets,
	}, secretEnvs).ToMap()
}
