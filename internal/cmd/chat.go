// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/user"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/chatstep"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	fileaudit "github.com/dagucloud/dagu/v3/internal/persis/file/audit"
	"github.com/spf13/cobra"
)

// chatAuditSource is the source of the audit entries of dagu chat.
const chatAuditSource = "cli"

var (
	chatRunIDFlag = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "DAG-run ID containing the chat step",
		required:  true,
	}
	chatSubRunIDFlag = commandLineFlag{
		name:      "sub-run-id",
		shorthand: "s",
		usage:     "Sub DAG-run ID containing the chat step, under the DAG-run of --run-id",
	}
	chatStepFlag = commandLineFlag{
		name:     "step",
		usage:    "Name of the chat step",
		required: true,
	}
	chatFlags = []commandLineFlag{chatRunIDFlag, chatSubRunIDFlag, chatStepFlag}
)

// Chat returns the command for talking with the agents of chat steps.
func Chat() *cobra.Command {
	command := newCommandGroup(&cobra.Command{
		Use:   "chat",
		Short: "Talk with the agent of a waiting chat step",
	})
	command.AddCommand(chatShowCommand(), chatSendCommand(), chatEndCommand())
	return command
}

func chatShowCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "show [flags] <DAG name or file>",
		Short: "Print the conversation of a chat step",
		Args:  cobra.ExactArgs(1),
	}, chatFlags, func(ctx *Context, args []string) error {
		return runChatShow(ctx, args)
	})
}

func chatSendCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "send [flags] <DAG name or file> <message>",
		Short: "Send a message to a waiting chat step and run its next turn",
		Long: `Send a message to a waiting chat step. The DAG-run resumes in the
foreground, and the command prints the reply once the step waits again. It
fails when the turn failed, also when the step waits for the next message.
A DAG-run whose queue is configured, or that runs on a worker, is left to
the scheduler instead. A DAG-run that is running takes the message itself,
and the command does not wait for the reply.`,
		Args: cobra.ExactArgs(2),
	}, chatFlags, func(ctx *Context, args []string) error {
		return runChatSend(ctx, args, defaultChatDeps())
	})
}

func chatEndCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "end [flags] <DAG name or file>",
		Short: "End the chat of a waiting chat step",
		Long: `End the chat of a waiting chat step. The step succeeds with the
outputs of its last turn, or waits for its approval gate. A DAG-run that
can go on resumes in the foreground, or is left to the scheduler when its
queue is configured or it runs on a worker. A DAG-run that is running ends
the chat itself.`,
		Args: cobra.ExactArgs(1),
	}, chatFlags, func(ctx *Context, args []string) error {
		return runChatEnd(ctx, args, defaultChatDeps())
	})
}

// chatDeps are what dagu chat takes from its host, replaceable in tests.
type chatDeps struct {
	now         func() time.Time
	currentUser func() (*user.User, error)
	// run runs a command to its end.
	run func(ctx context.Context, spec launcher.CmdSpec) error
}

func defaultChatDeps() chatDeps {
	return chatDeps{now: time.Now, currentUser: user.Current, run: launcher.Run}
}

func runChatShow(ctx *Context, args []string) error {
	target, err := readChatTarget(ctx, args)
	if err != nil {
		return err
	}
	service := &chatstep.Service{DAGRunRepository: ctx.Persistence.DAGRunRepository}
	conversation, err := service.Conversation(ctx, target)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	for _, message := range conversation.Messages {
		if err := printChatMessage(out, message); err != nil {
			return err
		}
	}
	if conversation.Failure != "" {
		if _, err := fmt.Fprintf(out, "The last turn failed: %s\n", conversation.Failure); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, chatState(target.Step, conversation)); err != nil {
		return err
	}
	return printWorkerWait(out, conversation.WorkerWait)
}

func runChatSend(ctx *Context, args []string, deps chatDeps) error {
	target, err := readChatTarget(ctx, args)
	if err != nil {
		return err
	}
	service, resumer := newLocalChatService(ctx, args[0], deps)
	result, err := service.Send(ctx, target, args[1], chatSubject(deps))
	if err != nil {
		return err
	}
	runErr, err := resumer.launch(ctx)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if outcome := chatOutcome(result, resumer); outcome != "" {
		if _, err := fmt.Fprintf(out, "Sent the message to step %s; %s.\n", target.Step, outcome); err != nil {
			return err
		}
		return printWorkerWait(out, result.WorkerWait)
	}
	conversation, err := service.Conversation(ctx, target)
	if err != nil {
		return errors.Join(runErr, err)
	}
	// A turn of an ask_user step that asks nothing ends the conversation;
	// its reply is still the answer to the message. After a failed turn, the
	// last message is no answer to it.
	if conversation.Failure != "" {
		runErr = errors.Join(runErr, fmt.Errorf("the turn of step %s failed: %s", target.Step, conversation.Failure))
	} else if (conversation.Waiting || conversation.Ended) && len(conversation.Messages) > 0 {
		if err := printChatMessage(out, conversation.Messages[len(conversation.Messages)-1]); err != nil {
			return errors.Join(runErr, err)
		}
	}
	if _, err = fmt.Fprintln(out, chatState(target.Step, conversation)); err == nil {
		err = printWorkerWait(out, conversation.WorkerWait)
	}
	return errors.Join(runErr, err)
}

func runChatEnd(ctx *Context, args []string, deps chatDeps) error {
	target, err := readChatTarget(ctx, args)
	if err != nil {
		return err
	}
	service, resumer := newLocalChatService(ctx, args[0], deps)
	result, err := service.End(ctx, target, chatSubject(deps))
	if err != nil {
		return err
	}
	runErr, err := resumer.launch(ctx)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if runErr != nil {
		conversation, err := service.Conversation(ctx, target)
		if err != nil {
			return errors.Join(runErr, err)
		}
		_, err = fmt.Fprintln(out, chatState(target.Step, conversation))
		return errors.Join(runErr, err)
	}
	outcome := chatOutcome(result, resumer)
	switch {
	case outcome != "":
	case result.Resumed:
		outcome = "DAG-run resumed"
	default:
		outcome = "DAG-run remains waiting"
	}
	if _, err := fmt.Fprintf(out, "Ended the chat of step %s; %s.\n", target.Step, outcome); err != nil {
		return err
	}
	return printWorkerWait(out, result.WorkerWait)
}

// chatOutcome tells who goes on with the DAG-run in place of the command, or "".
func chatOutcome(result chatstep.Result, resumer *localChatResumer) string {
	if result.Running {
		return "the running DAG-run goes on"
	}
	return resumer.outcome()
}

func readChatTarget(ctx *Context, args []string) (chatstep.Target, error) {
	if ctx.IsRemote() {
		return chatstep.Target{}, fmt.Errorf("chat only supports the local context")
	}
	if ctx.Persistence.DAGRunRepository == nil {
		return chatstep.Target{}, fmt.Errorf("DAG-run repository is not configured")
	}
	runID, err := ctx.StringParam(chatRunIDFlag.name)
	if err != nil {
		return chatstep.Target{}, err
	}
	subRunID, err := ctx.StringParam(chatSubRunIDFlag.name)
	if err != nil {
		return chatstep.Target{}, err
	}
	step, err := ctx.StringParam(chatStepFlag.name)
	if err != nil {
		return chatstep.Target{}, err
	}
	step = strings.TrimSpace(step)
	if step == "" {
		return chatstep.Target{}, fmt.Errorf("--step must not be empty")
	}
	name, err := extractDAGName(ctx, args[0])
	if err != nil {
		return chatstep.Target{}, err
	}
	return chatstep.Target{
		Root:        ir.NewDAGRunRef(name, runID),
		SubDAGRunID: strings.TrimSpace(subRunID),
		Step:        step,
	}, nil
}

// newLocalChatService returns the service that acts on the chat steps of
// the runs of this host, and the resumer of the run that dagArg addresses.
func newLocalChatService(ctx *Context, dagArg string, deps chatDeps) (*chatstep.Service, *localChatResumer) {
	resumer := newLocalChatResumer(ctx, dagArg, deps.run)
	service := &chatstep.Service{
		DAGRunRepository: ctx.Persistence.DAGRunRepository,
		ProcRepository:   ctx.Persistence.ProcRepository,
		Owner:            ctx.runOwner(),
		Resumer:          resumer,
		Audit: func(auditCtx context.Context, action string, details map[string]any) {
			if err := auditChatAction(ctx, deps, action, details); err != nil {
				logger.Warn(auditCtx, "Failed to record chat action in the audit log", tag.Error(err))
			}
		},
		Now: deps.now,
	}
	// No scheduler settles the watches of a library.
	if !ctx.inLibrary() {
		service.Watches = ctx.Persistence.DAGRunRepository.ResumeWatches()
	}
	return service, resumer
}

// auditChatAction records a chat action of the local OS user. It records
// nothing when audit logging is disabled.
func auditChatAction(ctx *Context, deps chatDeps, action string, details map[string]any) error {
	if !ctx.Config.Server.Audit.Enabled {
		return nil
	}
	store, err := ctx.serverStores.AuditStore(0, fileaudit.WithMasker(audit.NewMasker(ctx.settings.SecretStore(ctx))))
	if err != nil {
		return err
	}
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	username, userID := localOSSubject(deps.currentUser)
	entry := audit.NewEntry(audit.CategoryDAG, action, userID, username).WithDetails(string(data))
	entry.Source = chatAuditSource
	return store.Append(ctx, entry)
}

func chatSubject(deps chatDeps) chatstep.Actor {
	name, id := localOSSubject(deps.currentUser)
	return chatstep.Actor{Name: name, ID: id}
}

// printChatMessage prints a message that a person or the agent wrote. Other
// messages, such as system prompts and tool results, are left out.
func printChatMessage(out io.Writer, message ir.LLMMessage) error {
	if message.Content == "" || (message.Role != ir.LLMRoleUser && message.Role != ir.LLMRoleAssistant) {
		return nil
	}
	_, err := fmt.Fprintf(out, "%s:\n%s\n\n", message.Role, strings.TrimRight(message.Content, "\n"))
	return err
}

// printWorkerWait prints which worker a DAG-run waits for, if any.
func printWorkerWait(out io.Writer, wait *ir.DAGRunCondition) error {
	if wait == nil {
		return nil
	}
	worker := "a worker"
	if len(wait.WorkerSelector) > 0 {
		worker += " with " + ir.FormatWorkerSelector(wait.WorkerSelector)
	}
	_, err := fmt.Fprintf(out, "The DAG-run waits for %s. %s\n", worker, wait.Message)
	return err
}

func chatState(step string, conversation *chatstep.Conversation) string {
	switch {
	case conversation.Waiting:
		return fmt.Sprintf("Step %s waits for a message.", step)
	case conversation.Ended:
		return fmt.Sprintf("The chat of step %s has ended.", step)
	default:
		return fmt.Sprintf("Step %s is %s.", step, conversation.Status)
	}
}
