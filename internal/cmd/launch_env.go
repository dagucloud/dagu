// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
)

// launchEnv is what a Dagu process that launched this command passed to it
// through the environment. Each value describes the launched command's own
// run, so no step of that run may inherit it: a step that starts dagu would
// otherwise place, name, or retry its own run as this one.
type launchEnv struct {
	// runPlaced is set when the launching process placed the run on this
	// host.
	runPlaced bool
	// definitionID is the stable identity of the DAG the run persists
	// under, or empty.
	definitionID string
	// queueDispatchRetry is set when a retry consumes a run that is
	// already queued.
	queueDispatchRetry bool
	// resumeWatch identifies the resume watch that a retry removes once it
	// claims its run, or is empty.
	resumeWatch string
}

// claimLaunchEnv reads launchEnv and removes its variables from the
// environment. It runs before the configuration copies the environment, which
// the steps of a run inherit.
func claimLaunchEnv() launchEnv {
	return launchEnv{
		runPlaced:          claimEnv(runenv.EnvKeyRunPlaced) != "",
		definitionID:       claimEnv(runenv.EnvKeyDAGDefinitionID),
		queueDispatchRetry: claimEnv(runenv.EnvKeyQueueDispatchRetry) != "",
		resumeWatch:        claimEnv(runenv.EnvKeyResumeWatch),
	}
}

func claimEnv(key string) string {
	value := os.Getenv(key)
	_ = os.Unsetenv(key)
	return value
}
