// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// The records below also read the keys that older versions wrote for a
// namespace, under its old name project. When both keys are present, the
// current one wins.

func (p *dispatchAdmissionAttemptPayload) UnmarshalJSON(data []byte) error {
	type plain dispatchAdmissionAttemptPayload
	var decoded struct {
		plain
		LegacyNamespace *dispatch.NamespaceScope `json:"project"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = dispatchAdmissionAttemptPayload(decoded.plain)
	if p.Namespace == (dispatch.NamespaceScope{}) && decoded.LegacyNamespace != nil {
		p.Namespace = *decoded.LegacyNamespace
	}
	return nil
}

func (p *dispatchAdmissionSlotPayload) UnmarshalJSON(data []byte) error {
	type plain dispatchAdmissionSlotPayload
	var decoded struct {
		plain
		LegacyNamespace *dispatch.NamespaceScope `json:"project"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = dispatchAdmissionSlotPayload(decoded.plain)
	if p.Namespace == (dispatch.NamespaceScope{}) && decoded.LegacyNamespace != nil {
		p.Namespace = *decoded.LegacyNamespace
	}
	return nil
}

func (x *queueReadIndex) UnmarshalJSON(data []byte) error {
	type plain queueReadIndex
	var decoded struct {
		plain
		LegacyNamespaces         []string `json:"projects"`
		LegacyHighNamespaces     []int    `json:"highProjects"`
		LegacyLowNamespaces      []int    `json:"lowProjects"`
		LegacyNamespacesRecorded bool     `json:"projectsRecorded"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*x = queueReadIndex(decoded.plain)
	if x.Namespaces == nil {
		x.Namespaces = decoded.LegacyNamespaces
	}
	if x.HighNamespaces == nil {
		x.HighNamespaces = decoded.LegacyHighNamespaces
	}
	if x.LowNamespaces == nil {
		x.LowNamespaces = decoded.LegacyLowNamespaces
	}
	x.NamespacesRecorded = x.NamespacesRecorded || decoded.LegacyNamespacesRecorded
	return nil
}

func (p *queueItemPayload) UnmarshalJSON(data []byte) error {
	type plain queueItemPayload
	var decoded struct {
		plain
		LegacyNamespace string `json:"project"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = queueItemPayload(decoded.plain)
	if p.Namespace == "" {
		p.Namespace = decoded.LegacyNamespace
	}
	return nil
}

func (r *restartBackoffRecord) UnmarshalJSON(data []byte) error {
	type plain restartBackoffRecord
	var decoded struct {
		plain
		LegacyNamespaces map[string]map[string]schedulerstate.RestartBackoff `json:"projects"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = restartBackoffRecord(decoded.plain)
	if r.Namespaces == nil {
		r.Namespaces = decoded.LegacyNamespaces
	}
	return nil
}

func (p *admittedPayload) UnmarshalJSON(data []byte) error {
	type plain admittedPayload
	var decoded struct {
		plain
		LegacyNamespace string `json:"project"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*p = admittedPayload(decoded.plain)
	if p.Namespace == "" {
		p.Namespace = decoded.LegacyNamespace
	}
	return nil
}
