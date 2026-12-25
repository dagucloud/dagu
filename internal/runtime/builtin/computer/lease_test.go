// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Every application's lock lies in the directory of application locks,
// whatever the application is named, and names that compare equal ignoring
// case share one.
func TestAppLockNames(t *testing.T) {
	t.Parallel()

	apps := filepath.Join(t.TempDir(), appLocksDir)
	for _, app := range []string{"EXCEL", "Microsoft Excel", "a/b", `c:\d`, ".", "..", "...", ""} {
		lock := filepath.Join(apps, appLockName(app))
		assert.Equal(t, apps, filepath.Dir(lock), "%q", app)
	}
	assert.Equal(t, appLockName("Excel"), appLockName("EXCEL"))
	assert.Equal(t, appLockName("stop"), appLockName("ſtop"), "names strings.EqualFold takes for one name one lock")
}

// Steps on two X displays of a host do not wait for each other, while a
// display's first screen named or left out is one desktop.
func TestDesktopLockPerDisplay(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has more than one display for a user")
	}
	lock := func(display string) string {
		t.Setenv("DISPLAY", display)
		return userDesktopLock()
	}
	assert.NotEqual(t, lock(":1"), lock(":2"))
	assert.Equal(t, lock(":1"), lock(":1.0"))
}
