// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailbox"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/workpath"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/go-viper/mapstructure/v2"
)

var (
	_ executor.Executor          = (*mail)(nil)
	_ executor.SecretMaskerAware = (*mail)(nil)
)

// Operations of the mail executor. A step without an operation sends.
const (
	opSend     = "send"
	opSearch   = "search"
	opOrganize = "organize"
)

type mail struct {
	stdout io.Writer
	stderr io.Writer
	mailer *mailer.Client
	cfg    *mailConfig
	// address is the mail account sending the message, if any.
	address string
	// replyTo is the ID of the email this message answers.
	replyTo string
	// account is the mailbox the message is sent from, if any. It reads the
	// answered email and, for a Gmail API account, sends the message.
	account mailboxAccount
	// auth is the token of the connection that signs in to the SMTP server,
	// if any: the account's, or the DAG's smtp's.
	auth *mailauth.Token
}

type mailConfig struct {
	Mailbox     string   `mapstructure:"mailbox"`
	From        string   `mapstructure:"from"`
	To          any      `mapstructure:"to"`
	Subject     string   `mapstructure:"subject"`
	Message     string   `mapstructure:"message"`
	Attachments []string `mapstructure:"attachments"`
	InReplyTo   any      `mapstructure:"in_reply_to"`
}

func newMail(ctx context.Context, step ir.Step) (executor.Executor, error) {
	switch operation := stepOperation(step); operation {
	case "", opSend:
		return newSend(ctx, step)
	case opSearch:
		return newSearch(ctx, step)
	case opOrganize:
		return newOrganize(ctx, step)
	default:
		return nil, fmt.Errorf("unsupported mail operation %q", operation)
	}
}

func stepOperation(step ir.Step) string {
	if len(step.Commands) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(step.Commands[0].Command))
}

func validateStep(step ir.Step) error {
	switch operation := stepOperation(step); operation {
	case "", opSend, opSearch, opOrganize:
		return nil
	default:
		return fmt.Errorf("unsupported mail operation %q", operation)
	}
}

func newSend(ctx context.Context, step ir.Step) (executor.Executor, error) {
	var cfg mailConfig
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return nil, fmt.Errorf("failed to decode mail config: %w", err)
	}
	env := runtime.NewEnv(ctx, step)
	workDir := env.WorkingDir
	if stepEnv, ok := runtime.LookupEnv(ctx); ok && stepEnv.WorkingDir != "" {
		workDir = stepEnv.WorkingDir
	}
	if len(cfg.Attachments) > 0 {
		resolved := make([]string, len(cfg.Attachments))
		for i, attachment := range cfg.Attachments {
			resolved[i] = workpath.Resolve(workDir, attachment)
		}
		cfg.Attachments = resolved
	}

	exec := &mail{cfg: &cfg}
	if cfg.InReplyTo != nil {
		if cfg.Mailbox == "" {
			return nil, errors.New("in_reply_to requires mailbox")
		}
		items, err := parseEmails(cfg.InReplyTo)
		if err != nil {
			return nil, fmt.Errorf("in_reply_to: %w", err)
		}
		if len(items) != 1 {
			return nil, errors.New("in_reply_to must name exactly one email")
		}
		if !mailbox.ValidID(items[0].ID) {
			return nil, fmt.Errorf("in_reply_to: malformed email ID %q", items[0].ID)
		}
		exec.replyTo = items[0].ID
	}
	if cfg.Mailbox != "" {
		exec.address = accountAddress(cfg.Mailbox)
		account, err := env.MailAccount(ctx, exec.address)
		if err != nil {
			return nil, err
		}
		if exec.account, err = newMailboxAccount(ctx, exec.address, account); err != nil {
			return nil, err
		}
		// A Gmail API account sends through the API, so the mailer only composes.
		var mailerConfig mailer.Config
		if !exec.account.gmail {
			if mailerConfig, err = exec.account.smtpConfig(exec.address, account); err != nil {
				return nil, err
			}
		}
		if cfg.From == "" {
			cfg.From = exec.address
		}
		mailerConfig.RequireAttachments = true
		exec.mailer = mailer.New(mailerConfig)
		exec.auth = exec.account.auth
		return exec, nil
	}

	mailerConfig, err := env.MailerConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to substitute string fields: %w", err)
	}
	if env.DAG != nil && env.DAG.SMTP != nil && env.DAG.SMTP.Connection != "" {
		if exec.auth, err = resolveConnection(ctx, env.DAG.SMTP.Connection); err != nil {
			return nil, fmt.Errorf("smtp: %w", err)
		}
		if mailerConfig, err = exec.auth.SignSMTP(mailerConfig); err != nil {
			return nil, fmt.Errorf("smtp: %w", err)
		}
	}

	// The workflow names these attachments, so a missing one must not be
	// dropped silently.
	mailerConfig.RequireAttachments = true
	exec.mailer = mailer.New(mailerConfig)

	return exec, nil
}

func (e *mail) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *mail) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *mail) SetSecretMasker(mask func(...string)) {
	e.auth.SetMask(mask)
}

func (*mail) Kill(_ os.Signal) error {
	return nil
}

const mailLogTemplate = `sending email
-----
from: %s
to: %s
subject: %s
message: %s
-----
`

func (e *mail) Run(ctx context.Context) error {
	// Convert To field to []string
	var toAddresses []string
	switch v := e.cfg.To.(type) {
	case string:
		if v != "" {
			toAddresses = []string{v}
		}
	case []string:
		toAddresses = v
	case []any:
		for _, addr := range v {
			if str, ok := addr.(string); ok && str != "" {
				toAddresses = append(toAddresses, str)
			}
		}
	case nil:
	default:
		return fmt.Errorf("invalid type for 'to' field: expected string or array, got %T", v)
	}

	msg := mailer.Message{
		From:        e.cfg.From,
		To:          toAddresses,
		Subject:     e.cfg.Subject,
		Body:        e.cfg.Message,
		Attachments: e.cfg.Attachments,
	}
	var threadID string
	if e.replyTo != "" {
		info, err := e.replyInfo(ctx)
		if err != nil {
			return accountError(e.address, err)
		}
		if len(msg.To) == 0 && info.ReplyTo != "" {
			msg.To = []string{info.ReplyTo}
		}
		if msg.Subject == "" {
			msg.Subject = replySubject(info.Subject)
		}
		msg.InReplyTo, msg.References = info.MessageID, info.References
		threadID = info.ThreadID
	}

	if len(msg.To) == 0 {
		return fmt.Errorf("no valid recipients specified")
	}

	_, _ = fmt.Fprintf(e.stdout, mailLogTemplate, msg.From, strings.Join(msg.To, ", "), msg.Subject, msg.Body)
	var err error
	if e.account.gmail {
		err = e.sendThroughGmail(ctx, msg, threadID)
	} else {
		err = e.auth.Do(ctx, func() error { return e.mailer.SendMessage(ctx, msg) })
	}
	if err != nil {
		_, _ = e.stderr.Write([]byte("error occurred."))
		if e.address != "" {
			return accountError(e.address, err)
		}
	} else {
		_, _ = e.stdout.Write([]byte("sending email succeed."))
	}
	return err
}

// sendThroughGmail sends msg with the Gmail API, in the conversation of the
// answered email when there is one.
func (e *mail) sendThroughGmail(ctx context.Context, msg mailer.Message, threadID string) error {
	raw, err := e.mailer.Compose(msg)
	if err != nil {
		return fmt.Errorf("failed to compose email: %w", err)
	}
	client, err := mailbox.DialGmail(ctx, e.account.account)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	return client.Send(raw, threadID)
}

// replyInfo reads the answered email without changing it.
func (e *mail) replyInfo(ctx context.Context) (*mailbox.ReplyInfo, error) {
	client, err := e.account.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	info, err := client.ReplyInfo(e.replyTo)
	if err != nil {
		return nil, fmt.Errorf("in_reply_to: %w", err)
	}
	return info, nil
}

// replySubject prefixes Re: unless the subject already carries it.
func replySubject(subject string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(subject)), "re:") {
		return subject
	}
	return "Re: " + subject
}

func decodeConfig(dat map[string]any, cfg any) error {
	md, _ := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		WeaklyTypedInput: true,
		ErrorUnused:      false,
		Result:           cfg,
	})
	return md.Decode(dat)
}

func init() {
	executor.RegisterExecutor("mail", newMail, validateStep, registry.ExecutorCapabilities{
		Command:                true,
		PathInputs:             []string{"attachments"},
		ActionPublishesOutputs: publishesOutputs,
		Connection:             stepConnection,
		AcceptsConnection:      mailauth.Accepts,
	})
}

// publishesOutputs reports whether the step's operation publishes named
// outputs. Search and organize do; send does not.
func publishesOutputs(step ir.Step) bool {
	op := stepOperation(step)
	return op == opSearch || op == opOrganize
}
