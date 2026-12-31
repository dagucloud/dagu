// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin && !windows

package skill

import "errors"

func exchangeSkillDirs(_, _ string) error { return errors.ErrUnsupported }
