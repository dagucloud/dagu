// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import "time"

// ModelCatalog is the models that a model connection's provider lists at its
// models URL, as its last reads left them. It holds no secret.
type ModelCatalog struct {
	// Models are those of the last good read, in the provider's order.
	Models []Model
	// Truncated reports that the last good read stopped at its limit of
	// models or pages.
	Truncated bool
	// RefreshedAt is the time of the last good read, or zero before one.
	RefreshedAt time.Time
	// Error is why the last read failed, or empty when it succeeded.
	// ErrorAt is the time of that read.
	Error   string
	ErrorAt time.Time
	// Generation is the credential generation of the token state that the
	// last read used. A catalog is saved only while it is current.
	Generation int64
}

// Model is one model of a catalog.
type Model struct {
	// ID is the model ID as the provider gives it.
	ID string
	// DisplayName is empty when the provider gives none.
	DisplayName string
	// Efforts are the effort levels that the model supports, from the
	// lowest. Empty when the provider gives none.
	Efforts []string
}
