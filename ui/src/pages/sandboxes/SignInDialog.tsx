// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { WebTerminal } from '@/features/terminal/WebTerminal';
import { useI18n } from '@/i18n/I18nProvider';
import { NAMESPACE_PARAM } from '@/lib/namespace';
import { useShellAccess } from './access';
import { SANDBOX_HOST_PARAM } from './paths';
import { ShellCommand, signInCommand } from './ShellCommand';
import { type SignInTarget, useSignIns } from './useSignIns';

/**
 * Signs the agent CLI of target in. The web terminal runs the sign-in in a
 * sandbox of its own once the dialog opens; where the terminal cannot open,
 * the dialog gives the command to run on the host, which names the
 * namespace as that host knows it. When the sign-in ends, the dialog reads
 * the sign-ins again and says whether the CLI is signed in, which onClose
 * gets. retry tells that a step waits for the sign-in: 'manual' when the
 * person retries it then, and 'onClose' when the caller opens its retry
 * once the dialog closes signed in.
 */
export function SignInDialog({
  target,
  retry,
  onClose,
}: {
  target: SignInTarget;
  retry?: 'manual' | 'onClose';
  onClose: (signedIn: boolean) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const access = useShellAccess(target.remoteNode, target.namespace);
  // Each start counts up, which opens a new terminal.
  const [session, setSession] = React.useState(1);
  // Whether the CLI is signed in as read once the last terminal ended, or
  // undefined while one runs or the read did not answer.
  const [signedIn, setSignedIn] = React.useState<boolean>();
  const { data, mutate } = useSignIns(
    target.remoteNode,
    target.host,
    target.namespace
  );

  const start = () => {
    setSignedIn(undefined);
    setSession((count) => count + 1);
  };
  const end = async () => {
    const data = await mutate();
    setSignedIn(
      data?.signIns.find((item) => item.cli === target.cli)?.signedIn
    );
  };

  let body: React.ReactNode;
  if (access === null) {
    body = null;
  } else if (access !== 'open') {
    body = (
      <ShellCommand
        block={access}
        remoteNode={target.remoteNode}
        host={target.host ? target.hostName || target.host : undefined}
        command={signInCommand(
          target.cli,
          data?.namespaceId ?? target.namespace
        )}
      />
    );
  } else {
    const params: Record<string, string> = { signIn: target.cli };
    if (target.host) params[SANDBOX_HOST_PARAM] = target.host;
    if (target.namespace) params[NAMESPACE_PARAM] = target.namespace;
    body = (
      <WebTerminal
        key={session}
        params={params}
        reopenLabel={ts('Sign in again')}
        onReopen={start}
        onEnd={() => void end()}
        className="h-[24rem]"
      />
    );
  }

  return (
    <Dialog open onOpenChange={(next) => !next && onClose(!!signedIn)}>
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{ts('Sign in {cli}', { cli: target.cli })}</DialogTitle>
          <DialogDescription>
            {target.namespace
              ? ts(
                  'The agent steps of the namespace {namespace} that run {cli} on this host without a model connection or a credential of their own use this sign-in.',
                  { namespace: target.namespace, cli: target.cli }
                )
              : ts(
                  'The agent steps that run {cli} on this host without a model connection or a credential of their own use this sign-in.',
                  { cli: target.cli }
                )}{' '}
            {ts(
              'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.'
            )}
          </DialogDescription>
        </DialogHeader>
        <div className="min-w-0 space-y-3 text-sm">
          {target.hostName && (
            <p>{ts('It is on the host {host}.', { host: target.hostName })}</p>
          )}
          {access === 'open' && (
            <p className="text-muted-foreground">
              {ts(
                'Dagu runs the sign-in in a sandbox of its own, which it deletes when {cli} ends. Open the link that {cli} shows in any browser.',
                { cli: target.cli }
              )}
            </p>
          )}
          {body}
          {signedIn !== undefined && (
            <p role="status" className={signedIn ? '' : 'text-destructive'}>
              {!signedIn
                ? ts('{cli} has no sign-in yet.', { cli: target.cli })
                : retry === 'onClose'
                  ? ts(
                      '{cli} is signed in. Closing this dialog opens the retry of the step, which uses the sign-in when it runs on this host.',
                      { cli: target.cli }
                    )
                  : retry === 'manual'
                    ? ts(
                        '{cli} is signed in. A retry of the step uses the sign-in when it runs on this host.',
                        { cli: target.cli }
                      )
                    : ts('{cli} is signed in.', { cli: target.cli })}
            </p>
          )}
        </div>
      </DialogContent>
    </Dialog>
  );
}
