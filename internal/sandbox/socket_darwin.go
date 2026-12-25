// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// inDir calls f with name, on a thread whose working folder is dir, so that
// name leads to the file in dir. The thread ends after the call, so that no
// other goroutine runs in dir.
func inDir(dir, name string, f func(path string) error) error {
	d, err := os.Open(dir) //nolint:gosec // a folder of sandboxes
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	done := make(chan error, 1)
	go func() {
		// A goroutine that ends locked to its thread ends the thread.
		runtime.LockOSThread()
		if err := unix.PthreadFchdir(int(d.Fd())); err != nil {
			done <- fmt.Errorf("enter %s: %w", dir, err)
			return
		}
		done <- f(name)
	}()
	return <-done
}
