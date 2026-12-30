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
}

// Normalized treats an unnamed namespace as the default and ignores name case.
func (r Run) Normalized() Run {
	r.Namespace = strings.ToLower(r.Namespace)
	if r.Namespace == namespace.DefaultName {
		r.Namespace = ""
	}
	return r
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
