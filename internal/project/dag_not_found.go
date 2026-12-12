// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package project

import (
	"fmt"
	"strings"
)

// DAGNotFoundMessage says that the project called in has no DAG called dag,
// and names others, the projects that have one, when there are any.
func DAGNotFoundMessage(dag, in string, others []string) string {
	message := fmt.Sprintf("DAG %s not found in project %s", dag, in)
	if len(others) > 0 {
		message += "; projects with a DAG of that name: " + strings.Join(others, ", ")
	}
	return message
}
