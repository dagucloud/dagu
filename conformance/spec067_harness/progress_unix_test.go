// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package spec067_harness_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// eventsStub is a CLI of the provider claude that writes the events of an
// agent when its options ask for them, and else its reply.
const eventsStub = `#!/bin/sh
cat > /dev/null
case "$*" in
*stream-json*)
	cat <<'END'
{"type":"system","subtype":"init","session_id":"s"}
{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"I look at the tests."}]}}
{"type":"assistant","session_id":"s","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test"}}]}}
{"type":"user","session_id":"s","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"Exit code 1"}]}}
{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"One test fails."}]}}
{"type":"result","subtype":"success","session_id":"s","result":"One test fails."}
END
	;;
*) echo "One test fails." ;;
esac
`

// The stderr of a claude step tells what the agent says and does, and its
// stdout holds the reply alone, for the next step. A step that sets the form of
// the output itself has no progress.
func TestHarnessProgress(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	dagu.WriteExecutable("bin/claude", eventsStub)
	dagu.WriteFile("progress.yaml", `
working_dir: .
env:
  - PATH: `+dagu.ProjectPath("bin")+`:/usr/bin:/bin
type: chain
steps:
  - id: review
    action: harness.run
    with: { provider: claude, prompt: Test. }
    output: REPLY
  - id: own_format
    action: harness.run
    with: { provider: claude, prompt: Test., args: [--output-format, text] }
  - id: next
    run: printf '%s' "${REPLY}" > reply.txt
`)
	result := dagu.Run("start", "progress.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("reply.txt", "One test fails.")
	requireLines(t, stepStdout(t, result.Stdout(), 0), "One test fails.")
	requireLines(t, stepStderr(t, result.Stdout(), 0), "I look at the tests.", "[Bash] npm test", "[Bash] failed: Exit code 1")
	requireLines(t, stepStdout(t, result.Stdout(), 1), "One test fails.")
}
