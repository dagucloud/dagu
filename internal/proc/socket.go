// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package proc owns process liveness and control addressing.
package proc

import (
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// DAGSocketAddr returns the control socket address for a DAG run of the
// default namespace of the install whose data lives in dataDir.
func DAGSocketAddr(dataDir string, dagRun ir.DAGRunRef) string {
	return NamespaceDAGSocketAddr(dataDir, "", dagRun)
}

// NamespaceDAGSocketAddr returns the control socket address for a DAG run of
// the named namespace of the install whose data lives in dataDir. The default
// namespace, and an empty name, keep the address of DAGSocketAddr. Runs of DAGs
// of the same name never share an address across two namespaces or two
// installs.
func NamespaceDAGSocketAddr(dataDir, namespaceName string, dagRun ir.DAGRunRef) string {
	identity := dagRun.Name
	if namespaceName != "" && !strings.EqualFold(namespaceName, namespace.DefaultName) {
		// A DAG name holds no "/", so no run of the default namespace has
		// this identity.
		identity = namespaceName + "/" + dagRun.Name
	}
	return sock.Addr(dataDir, identity, dagRun.ID)
}
