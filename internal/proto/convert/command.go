// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert

import (
	"encoding/json"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// CommandsToProto converts commands for the run of attemptKey to proto.
func CommandsToProto(attemptKey string, commands []dagrun.Command) ([]*coordinatorv1.RunCommand, error) {
	var out []*coordinatorv1.RunCommand
	for _, cmd := range commands {
		data, err := json.Marshal(cmd)
		if err != nil {
			return nil, fmt.Errorf("encode command %s: %w", cmd.ID, err)
		}
		out = append(out, &coordinatorv1.RunCommand{AttemptKey: attemptKey, JsonData: string(data)})
	}
	return out, nil
}

// ProtoToCommand converts proto to a command. Its error does not show the command,
// which can hold the message of a person.
func ProtoToCommand(p *coordinatorv1.RunCommand) (dagrun.Command, error) {
	var cmd dagrun.Command
	if err := json.Unmarshal([]byte(p.GetJsonData()), &cmd); err != nil {
		return dagrun.Command{}, fmt.Errorf("decode command: %T", err)
	}
	return cmd, nil
}
