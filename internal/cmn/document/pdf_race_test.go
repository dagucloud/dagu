// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build race

package document

import (
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// The race detector instruments the compiler that turns PDFium into machine
// code, which then takes over a minute on a small runner. Race builds run the
// same module on the interpreter, with the features go-pdfium enables; other
// builds keep the compiler that production uses.
func init() {
	pdfiumRuntime = wazero.NewRuntimeConfigInterpreter().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling)
}
