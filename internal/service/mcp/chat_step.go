// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// What a waiting chat or ask_user step waits for from a person.
const (
	chatWaitsForMessage  = "message"
	chatWaitsForAnswer   = "answer"
	chatWaitsForApproval = "approval"
)

// Conversations go into a model's context, so a step shows at most
// chatMessagesMaxCount messages, and the waiting chat steps of one run share
// chatMessagesMaxBytes of text.
const (
	chatMessagesMaxCount = 20
	chatMessagesMaxBytes = 16 << 10
)

// runDetails returns the run detail model of the run at addr: its details,
// its outputs, and the latest messages of its waiting chat steps, and of the
// step messagedStep, when set, whether or not it still waits.
func (svc *Service) runDetails(ctx context.Context, result frontendapi.DAGRunDetailsWithOutputs, addr runAddress, messagedStep string) (map[string]any, error) {
	run, err := dagRunDetailsFromResponse(result.Details)
	if err != nil {
		return nil, err
	}
	details, err := normalizeRunDetails(result.Details, addr)
	if err != nil {
		return nil, err
	}
	maps.Copy(details, runOutputFields(result, run))

	// An alias such as latest does not address the messages of a step.
	if addr.subRunID == "" {
		addr.name, addr.dagRunID = run.Name, run.DagRunId
	}
	svc.addChatMessages(ctx, addr, details, messagedStep)
	return details, nil
}

// addChatMessages adds the latest messages of each waiting chat step, and of
// messagedStep, to its chat entry in details, the model of the run at addr.
func (svc *Service) addChatMessages(ctx context.Context, addr runAddress, details map[string]any, messagedStep string) {
	type chatStep struct {
		name  string
		entry map[string]any
	}
	var chats []chatStep
	steps, _ := details["steps"].([]map[string]any)
	for _, step := range steps {
		name, _ := step["name"].(string)
		entry, ok := step["chat"].(map[string]any)
		if !ok && messagedStep != "" && name == messagedStep {
			entry, ok = map[string]any{}, true
			step["chat"] = entry
		}
		if ok {
			chats = append(chats, chatStep{name: name, entry: entry})
		}
	}
	for _, chat := range chats {
		messages, err := svc.stepMessages(ctx, addr, chat.name)
		if err != nil {
			// The error can name server paths, so only the log has it.
			logger.Error(ctx, "Failed to read chat messages",
				tag.Error(err), tag.DAG(addr.name), tag.RunID(addr.dagRunID), tag.SubRunID(addr.subRunID), tag.Step(chat.name))
			chat.entry["messagesError"] = "messages could not be read"
			continue
		}
		latest, omitted := latestChatMessages(messages, chatMessagesMaxBytes/len(chats))
		chat.entry["messages"] = latest
		if omitted > 0 {
			chat.entry["messagesOmitted"] = omitted
		}
	}
}

func (svc *Service) stepMessages(ctx context.Context, addr runAddress, stepName string) ([]daguapi.ChatMessage, error) {
	var (
		resp any
		err  error
	)
	if addr.subRunID == "" {
		resp, err = svc.apiIn(ctx).GetDAGRunStepMessages(ctx, daguapi.GetDAGRunStepMessagesRequestObject{
			Name: addr.name, DagRunId: addr.dagRunID, StepName: stepName,
		})
	} else {
		resp, err = svc.apiIn(ctx).GetSubDAGRunStepMessages(ctx, daguapi.GetSubDAGRunStepMessagesRequestObject{
			Name: addr.name, DagRunId: addr.dagRunID, SubDAGRunId: addr.subRunID, StepName: stepName,
		})
	}
	if err != nil {
		return nil, err
	}
	switch r := resp.(type) {
	case daguapi.GetDAGRunStepMessages200JSONResponse:
		return r.Messages, nil
	case daguapi.GetSubDAGRunStepMessages200JSONResponse:
		return r.Messages, nil
	default:
		return nil, fmt.Errorf("unexpected step messages response %T", resp)
	}
}

// chatWaitsFor returns what the waiting step of node waits for, or "" when the
// step does not talk with a person.
func chatWaitsFor(node daguapi.Node) string {
	asksUser := node.Step.AskUser != nil && *node.Step.AskUser
	switch {
	case !asksUser && (node.Step.Chat == nil || !*node.Step.Chat):
		return ""
	case node.Chat != nil && node.Chat.EndedAt != nil && *node.Chat.EndedAt != "":
		return chatWaitsForApproval
	case asksUser:
		return chatWaitsForAnswer
	default:
		return chatWaitsForMessage
	}
}

// latestChatMessages returns the newest user and assistant messages that fit
// maxBytes, oldest first, and how many earlier ones it leaves out. A message
// is left out whole, except the newest, which keeps the end that fits: a reply
// asks its question there.
func latestChatMessages(messages []daguapi.ChatMessage, maxBytes int) ([]map[string]any, int) {
	latest := []map[string]any{}
	omitted := 0
	for _, message := range slices.Backward(messages) {
		spoken := message.Role == daguapi.ChatMessageRoleUser || message.Role == daguapi.ChatMessageRoleAssistant
		if !spoken || strings.TrimSpace(message.Content) == "" {
			continue
		}
		content := message.Content
		truncated := len(latest) == 0 && len(content) > maxBytes
		if truncated {
			content = textEnd(content, maxBytes)
		}
		if omitted > 0 || len(latest) == chatMessagesMaxCount || len(content) > maxBytes {
			omitted++
			continue
		}
		maxBytes -= len(content)
		entry := map[string]any{"role": string(message.Role), "content": content}
		if truncated {
			entry["truncated"] = true
		}
		if message.Metadata != nil && message.Metadata.SentBy != nil {
			entry["sentBy"] = *message.Metadata.SentBy
		}
		latest = append(latest, entry)
	}
	slices.Reverse(latest)
	return latest, omitted
}

// textEnd returns the longest end of text that has at most maxBytes bytes and
// starts at a character.
func textEnd(text string, maxBytes int) string {
	start := max(len(text)-maxBytes, 0)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}

// isChatAction reports whether action is a person's part in the conversation
// of a waiting chat step.
func isChatAction(action string) bool {
	return action == executeActionSendMessage || action == executeActionEndChat
}

// followedRun returns the address of the run whose progress shows the effect
// of input on the run dagRunID. A root run waits on through the turns of a sub
// DAG-run's chat, so a chat action is followed in the run that has the step.
func (input executeInput) followedRun(dagRunID string) runAddress {
	addr := runAddress{name: input.Name, dagRunID: dagRunID}
	if isChatAction(input.Action) {
		addr.subRunID = input.SubDAGRunID
	}
	return addr
}

// actOnChat sends the message of input to its chat step, or ends the chat,
// through the REST handler of the action, which checks that the step takes it.
func (svc *Service) actOnChat(ctx context.Context, input executeInput) error {
	if input.AttemptID != "" {
		if _, err := svc.decidedRun(ctx, input); err != nil {
			return err
		}
	}

	body := &daguapi.SendStepMessageRequest{Message: input.Message}
	var err error
	switch {
	case input.Action == executeActionSendMessage && input.SubDAGRunID == "":
		_, err = svc.apiIn(ctx).SendDAGRunStepMessage(ctx, daguapi.SendDAGRunStepMessageRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName, Body: body,
		})
	case input.Action == executeActionSendMessage:
		_, err = svc.apiIn(ctx).SendSubDAGRunStepMessage(ctx, daguapi.SendSubDAGRunStepMessageRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName, Body: body,
		})
	case input.SubDAGRunID == "":
		_, err = svc.apiIn(ctx).EndDAGRunStepChat(ctx, daguapi.EndDAGRunStepChatRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName,
		})
	default:
		_, err = svc.apiIn(ctx).EndSubDAGRunStepChat(ctx, daguapi.EndSubDAGRunStepChatRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName,
		})
	}
	return err
}
