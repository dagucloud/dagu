// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
)

// Another step can fetch a secret while a message waits for what follows it.
// The message then hides the secret also where it is indented, and still
// matches the reply, which the log does not show.
func TestLiveViewLateSecret(t *testing.T) {
	t.Parallel()
	const secret = "alpha-key\nbeta-key"
	message := agentcli.Activity{Kind: agentcli.ActivityMessage, Text: "It holds " + secret + ".", Nested: true}
	for name, tc := range map[string]struct {
		next agentcli.Activity
		log  string
	}{
		"call":  {agentcli.Activity{Kind: agentcli.ActivityCall, Tool: "Read", Text: "a.go"}, "  It holds *******.\n[Read] a.go\n"},
		"reply": {agentcli.Activity{Kind: agentcli.ActivityReply, Text: message.Text}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var log strings.Builder
			view := &liveView{stepLog: &log, masker: masking.NewValueMasker(nil)}
			view.show(message)
			view.masker.Add(secret)
			view.show(tc.next)
			assert.Equal(t, tc.log, log.String())
		})
	}
}
