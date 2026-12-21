// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runpath_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/stretchr/testify/assert"
)

func TestWindowsPaths(t *testing.T) {
	namespace := runpath.Dirs{Log: `C:\Dagu\data\namespaces\default\logs`}
	m := runpath.New(namespace, runpath.Dirs{Log: `C:\Dagu\logs`}, true)

	// Windows ignores case in names and the volume letter.
	assert.Equal(t, "./etl/run/x.log", m.StoreLog(`c:\dagu\DATA\namespaces\default\logs\etl\run\x.log`))
	assert.Equal(t, `C:\Dagu\data\namespaces\default\logs\etl\run\x.log`, m.ResolveLog("./etl/run/x.log"))
	assert.Equal(t, `C:\Dagu\data\namespaces\default\logs\etl\run\x.log`, m.ResolveLog(`c:\DAGU\Logs\etl\run\x.log`))

	// A path on another volume or share is kept as written.
	for _, path := range []string{`D:\Dagu\logs\etl\x.log`, `\\host\share\logs\etl\x.log`} {
		assert.Equal(t, path, m.StoreLog(path))
		assert.Equal(t, path, m.ResolveLog(path))
	}
}
