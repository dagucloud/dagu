// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package proc

import (
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// WriteProcFileAtomicWithCreateTempForTest exposes the proc writer retry path to external tests.
func WriteProcFileAtomicWithCreateTempForTest(path string, data []byte, createTemp fileutil.CreateTempFunc) error {
	return writeProcFileAtomicWithCreateTemp(path, data, createTemp)
}
