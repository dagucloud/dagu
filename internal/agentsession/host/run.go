// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package host identifies the runs that keep browser and computer sessions on a host.
package host

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// Run identifies a run across all the namespaces that use one host.
type Run struct {
	Namespace string `json:"namespace,omitempty"`
	Library   bool   `json:"library,omitempty"`
	DAGName   string `json:"dagName"`
	DAGRunID  string `json:"dagRunId"`
	// NamespaceAlias is the ID-based scope used before a worker knew the name.
	NamespaceAlias string `json:"-"`
}

// Normalized drops lookup aliases, folds namespace case and treats an unnamed namespace as the default.
func (r Run) Normalized() Run {
	r.NamespaceAlias = ""
	r.Namespace = strings.ToLower(r.Namespace)
	if r.Namespace == namespace.DefaultName {
		r.Namespace = ""
	}
	return r
}

// AliasRun returns the earlier worker scope, if it differs from this one.
func (r Run) AliasRun() (Run, bool) {
	if r.NamespaceAlias == "" || strings.EqualFold(r.NamespaceAlias, r.Namespace) {
		return Run{}, false
	}
	r.Namespace, r.NamespaceAlias = r.NamespaceAlias, ""
	return r, true
}

// OwnsChild checks a child's recorded root and scope when the coordinator
// did not name the child DAG. Only an old, unscoped file may omit the root.
func (r Run) OwnsChild(child Run, rootName, rootID string, legacy bool) bool {
	unscoped := legacy && child.Namespace == "" && !child.Library
	if rootName == "" || rootID == "" {
		return unscoped && rootName == "" && rootID == ""
	}
	if unscoped {
		return rootName == r.DAGName && rootID == r.DAGRunID
	}
	owner := Run{Namespace: child.Namespace, Library: child.Library, DAGName: rootName, DAGRunID: rootID}
	if owner.Normalized() == r.Normalized() {
		return true
	}
	alias, ok := r.AliasRun()
	return ok && owner.Normalized() == alias.Normalized()
}

// Key separates runs whose IDs are unique only within a DAG.
func (r Run) Key() string {
	return r.Normalized().Namespace + "\x00" + strconv.FormatBool(r.Library) + "\x00" + r.DAGName + "\x00" + r.DAGRunID
}

// RecordID hashes the parts of a record name into a single path component.
func RecordID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}
