// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// WorkerSandboxesForTest returns what reaches the sandboxes of the hosts of
// workers through c, as the server does.
func WorkerSandboxesForTest(c coordinator.Client) apiv1.WorkerSandboxes {
	return workerSandboxes{coordinator: c}
}
