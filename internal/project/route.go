// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package project

import (
	"errors"
	"fmt"
	"strings"
)

// ErrWorkerRun refuses a scheduled or queued run of a project other than the
// default one that would go to a worker: the scheduler units do not send
// other projects' runs to workers yet.
var ErrWorkerRun = errors.New("cannot send scheduled or queued runs to workers yet")

// RefuseOtherProject returns an error wrapping err for the project called
// name, unless name is empty, as while projects are off, or names the
// default project.
func RefuseOtherProject(name string, err error) error {
	if name == "" || strings.EqualFold(name, DefaultName) {
		return nil
	}
	return fmt.Errorf("project %s %w", name, err)
}
