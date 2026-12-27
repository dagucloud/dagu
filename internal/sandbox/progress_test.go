// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

// A slow download reports each twentieth of it, a fast one every few
// seconds, and one that is done at once nothing.
func TestProgress(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	for name, tc := range map[string]struct {
		perSecond int
		reports   int
		first     string
	}{
		"slow":    {mib, 19, "Dagu downloaded 20MiB of the 400MiB of node:26."},
		"fast":    {20 * mib, 3, "Dagu downloaded 100MiB of the 400MiB of node:26."},
		"instant": {400 * mib, 0, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			var reports []string
			p := NewProgress("node:26", 400*mib, func(text string) { reports = append(reports, text) })
			for done := 0; done < 400*mib; done += tc.perSecond {
				time.Sleep(time.Second)
				_, _ = p.Write(make([]byte, tc.perSecond))
			}
			assert.Len(t, reports, tc.reports, name)
			if len(reports) > 0 {
				assert.Equal(t, tc.first, reports[0], name)
			}
		})
	}
}
