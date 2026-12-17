// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"time"
)

// NullableTime is a request field that may hold a time, be null, or be left
// out. Set is false when the field was left out, and Time is nil when it was
// null.
type NullableTime struct {
	Set  bool
	Time *time.Time
}

// UnmarshalJSON records that the field was present, with its time unless it
// was null.
func (n *NullableTime) UnmarshalJSON(data []byte) error {
	n.Set, n.Time = true, nil
	if string(data) == "null" {
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(data, &t); err != nil {
		return err
	}
	n.Time = &t
	return nil
}

// MarshalJSON writes the time, or null when there is none. A field left out
// is the zero value, which an omitzero tag leaves out.
func (n NullableTime) MarshalJSON() ([]byte, error) {
	if n.Time == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*n.Time)
}
