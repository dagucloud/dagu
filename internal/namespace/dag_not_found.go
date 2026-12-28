// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespace

import (
	"fmt"
	"strings"
)

// DAGNotFoundMessage says that the namespace called in has no DAG called dag,
// and names others, the namespaces that have one, when there are any.
func DAGNotFoundMessage(dag, in string, others []string) string {
	message := fmt.Sprintf("DAG %s not found in namespace %s", dag, in)
	if len(others) > 0 {
		message += "; namespaces with a DAG of that name: " + strings.Join(others, ", ")
	}
	return message
}
