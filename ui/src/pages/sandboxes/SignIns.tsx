// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { KeyRound, LogOut, Server } from 'lucide-react';
import React from 'react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { useShellAccess } from './access';
import { HostLoadError } from './HostLoadError';
import {
  canMakeOn,
  hostID,
  isAnswerLost,
  isNotTaken,
  type SandboxHost,
} from './hosts';
import { SignInDialog } from './SignInDialog';
import { type SignInTarget, useSignIns } from './useSignIns';

// The columns of the table: the CLI, whether it is signed in, the actions.
const COLUMNS = 3;

/**
 * Lists, for each host, the agent CLIs that a person can sign in for the
 * agent steps of namespace there, and whether each is, with Sign in and
 * Sign out. namespace is empty on a node that lists none. The host of the
 * server comes first, unless Dagu runs no sandbox there, then the hosts of
 * workers. The sign-ins of a host are read when it shows, when reads
 * counts up, and after a sign-in or a sign-out; never by a poll.
 */
export function SignIns({
  remoteNode,
  namespace,
  serverSupported,
  serverReady,
  workers,
  reads,
}: {
  remoteNode: string;
  namespace: string;
  serverSupported: boolean | undefined;
  /** Whether a sandbox can start on the host of the server now. */
  serverReady: boolean;
  workers: SandboxHost[];
  reads: number;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const [signingIn, setSigningIn] = React.useState<SignInTarget | null>(null);
  const [signingOut, setSigningOut] = React.useState<SignInTarget | null>(null);
  const showServer = serverSupported !== false;
  if (!showServer && workers.length === 0) return null;
  const rows = {
    remoteNode,
    namespace,
    reads,
    named: workers.length > 0,
    onSignIn: setSigningIn,
    onSignOut: setSigningOut,
  };
  return (
    <section aria-labelledby="sandbox-sign-ins" className="space-y-2">
      <h2 id="sandbox-sign-ins" className="text-sm font-semibold">
        {ts('Agent sign-ins')}
      </h2>
      <p className="text-sm text-muted-foreground">
        {namespace
          ? ts(
              'An agent step of the namespace {namespace} that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.',
              { namespace }
            )
          : ts(
              'An agent step that runs a CLI without a model connection or a credential of its own uses the sign-in of the CLI on the host where it runs.'
            )}{' '}
        {ts(
          'Every agent that uses a sign-in can read it and use it. For a team, or for steps on several workers, use a model connection instead.'
        )}
      </p>
      <div className="card-obsidian overflow-auto">
        <Table className="text-xs">
          <TableHeader>
            <TableRow>
              <TableHead>{ts('CLI')}</TableHead>
              <TableHead>{ts('State')}</TableHead>
              <TableHead className="w-[1%]">
                <span className="sr-only">{ts('Actions')}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          {showServer && (
            <HostSignIns host={null} canRun={serverReady} {...rows} />
          )}
          {workers.map((host) => (
            <HostSignIns
              key={host.id}
              host={host}
              canRun={canMakeOn(host)}
              {...rows}
            />
          ))}
        </Table>
      </div>
      {signingIn && (
        <SignInDialog target={signingIn} onClose={() => setSigningIn(null)} />
      )}
      <SignOutDialog target={signingOut} onClose={() => setSigningOut(null)} />
    </section>
  );
}

/**
 * The rows of the sign-ins of host, the host of a worker, or of the server
 * for null, under a row that names the host when named.
 */
function HostSignIns({
  remoteNode,
  namespace,
  reads,
  named,
  host,
  canRun,
  onSignIn,
  onSignOut,
}: {
  remoteNode: string;
  namespace: string;
  reads: number;
  named: boolean;
  host: SandboxHost | null;
  canRun: boolean;
  onSignIn: (target: SignInTarget) => void;
  onSignOut: (target: SignInTarget) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const access = useShellAccess(remoteNode, namespace);
  const id = host ? hostID(host) : '';
  const connected = !host || host.connected;
  const list = useSignIns(remoteNode, id, namespace, connected);
  const { mutate } = list;
  const readsSeen = React.useRef(reads);
  React.useEffect(() => {
    if (reads === readsSeen.current) return;
    readsSeen.current = reads;
    void mutate();
  }, [reads, mutate]);

  const hostName = named && host ? host.name : undefined;
  let body: React.ReactNode;
  if (!connected) {
    body = <NoteRow>{ts('No worker of this host is connected.')}</NoteRow>;
  } else if (list.error) {
    body = (
      <NoteRow>
        <HostLoadError
          error={list.error}
          host={host?.name ?? ''}
          onRetry={() => void mutate()}
        />
      </NoteRow>
    );
  } else if (!list.data) {
    body = (
      <NoteRow>
        <span role="status">{ts('Loading…')}</span>
      </NoteRow>
    );
  } else {
    body = list.data.signIns.map((signIn) => {
      const target: SignInTarget = {
        remoteNode,
        host: id,
        hostName,
        namespace,
        cli: signIn.cli,
      };
      return (
        <TableRow key={signIn.cli}>
          <TableCell className="font-mono font-medium">{signIn.cli}</TableCell>
          <TableCell>
            {signIn.signedIn ? (
              <Badge variant="success" size="sm">
                {ts('Signed in')}
              </Badge>
            ) : (
              <span className="text-muted-foreground">
                {ts('Not signed in')}
              </span>
            )}
          </TableCell>
          <TableCell>
            <div className="flex justify-end gap-1.5">
              {access !== null && (
                <Button
                  variant="outline"
                  size="xs"
                  disabled={access === 'open' && !canRun}
                  onClick={() => onSignIn(target)}
                  aria-label={ts('Sign in {cli}', { cli: signIn.cli })}
                >
                  <KeyRound aria-hidden="true" />
                  {signIn.signedIn ? ts('Sign in again') : ts('Sign in')}
                </Button>
              )}
              {isAdmin && signIn.signedIn && (
                <Button
                  variant="ghost"
                  size="xs"
                  className="text-destructive"
                  onClick={() => onSignOut(target)}
                  aria-label={ts('Sign out {cli}', { cli: signIn.cli })}
                >
                  <LogOut aria-hidden="true" />
                  {ts('Sign out')}
                </Button>
              )}
            </div>
          </TableCell>
        </TableRow>
      );
    });
  }
  return (
    <TableBody>
      {named && (
        <TableRow className="bg-muted/40 hover:bg-muted/40">
          <th
            scope="rowgroup"
            colSpan={COLUMNS}
            className="px-2 py-1.5 text-left font-medium"
          >
            <span className="flex flex-wrap items-center gap-2">
              <Server
                className="h-3.5 w-3.5 shrink-0 text-muted-foreground"
                aria-hidden="true"
              />
              <span className="break-all">
                {host ? host.name : ts('This server')}
              </span>
            </span>
          </th>
        </TableRow>
      )}
      {body}
    </TableBody>
  );
}

/** A row of the table that says something of a host. */
function NoteRow({
  children,
}: {
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <TableRow>
      <TableCell
        colSpan={COLUMNS}
        className="whitespace-normal text-muted-foreground"
      >
        {children}
      </TableCell>
    </TableRow>
  );
}

/**
 * Asks before the sign-out of target, and sends it once. When the answer of
 * the worker was lost, it says that the outcome is unknown and reads the
 * sign-ins again; when no worker got it, it says that nothing changed.
 */
function SignOutDialog({
  target,
  onClose,
}: {
  target: SignInTarget | null;
  onClose: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [unknown, setUnknown] = React.useState(false);
  const { mutate } = useSignIns(
    target?.remoteNode ?? '',
    target?.host ?? '',
    target?.namespace ?? '',
    !!target
  );

  React.useEffect(() => {
    setSubmitting(false);
    setError(null);
    setUnknown(false);
  }, [target]);

  const submit = async () => {
    if (!target || submitting || unknown) return;
    setSubmitting(true);
    setError(null);
    const query: {
      remoteNode: string;
      cli: string;
      host?: string;
      namespace?: string;
    } = { remoteNode: target.remoteNode, cli: target.cli };
    if (target.host) query.host = target.host;
    if (target.namespace) query.namespace = target.namespace;
    try {
      const { error: apiError, response } = await client.DELETE(
        '/sandboxes/sign-ins',
        { params: { query } }
      );
      if (apiError && isAnswerLost(apiError)) {
        setUnknown(true);
        setError(
          ts(
            'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.'
          )
        );
        void mutate();
        return;
      }
      if (apiError) {
        const reason = getQueryErrorMessage(
          apiError,
          ts('The request failed.')
        );
        setError(
          target.host && isNotTaken(apiError, response.status)
            ? ts('Nothing changed on the host: {reason}', { reason })
            : reason
        );
        return;
      }
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
      return;
    } finally {
      setSubmitting(false);
    }
    await mutate();
    onClose();
  };

  const cli = target?.cli ?? '';
  return (
    <ConfirmDialog
      title={ts('Sign out {cli}', { cli })}
      buttonText={ts('Sign out')}
      visible={!!target}
      dismissModal={() => !submitting && onClose()}
      cancelDisabled={submitting}
      submitDisabled={submitting || unknown}
      onSubmit={() => void submit()}
      initialFocus="cancel"
    >
      <div className="space-y-2 text-sm">
        {target?.hostName && (
          <p>{ts('It is on the host {host}.', { host: target.hostName })}</p>
        )}
        <p>
          {ts(
            'This deletes the credential of {cli}. Agent steps that used it run without it until a person signs {cli} in again.',
            { cli }
          )}
        </p>
        {error && (
          <p role="alert" className="text-destructive">
            {error}
          </p>
        )}
      </div>
    </ConfirmDialog>
  );
}
