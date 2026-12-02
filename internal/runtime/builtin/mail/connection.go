// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mail

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// stepConnection returns the connection whose token step sends: that of
// the mail account it names in a literal mailbox, or, without a mailbox,
// that of the DAG's smtp. It returns "" for a mailbox known only at run
// time.
func stepConnection(dag *ir.DAG, step ir.Step) string {
	if dag == nil {
		return ""
	}
	mailbox, named := step.ExecutorConfig.Config["mailbox"].(string)
	if !named || mailbox == "" {
		if op := stepOperation(step); (op != "" && op != opSend) || dag.SMTP == nil {
			return ""
		}
		return dag.SMTP.Connection
	}
	if account := dag.MailAccounts[accountAddress(mailbox)]; account != nil {
		return account.Connection
	}
	return ""
}

// resolveConnection returns the token of the connection named name in the
// run's connections.
func resolveConnection(ctx context.Context, name string) (*mailauth.Token, error) {
	return mailauth.Resolve(ctx, runtime.GetDAGContext(ctx).Connections, name)
}
