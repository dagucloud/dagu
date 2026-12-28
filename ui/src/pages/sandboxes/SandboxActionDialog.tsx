// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { components } from '@/api/v1/schema';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { isAnswerLost, isNotTaken } from './hosts';
import { pathNamespace, sandboxesQuery } from './paths';

type Sandbox = components['schemas']['Sandbox'];

// The status of the answer to a stop or a deletion that goes on.
const STILL_STOPPING = 202;

/**
 * A stop or a deletion that the user asked for and has not confirmed, of a
 * sandbox of host: the ID of the host of a worker, or empty for the
 * server's. hostName, set where the page shows more than one host, names
 * the host in the dialog.
 */
export type PendingAction = {
  kind: 'stop' | 'delete';
  sandbox: Sandbox;
  host: string;
  hostName?: string;
};

/**
 * Asks before a stop or a deletion, and sends it once. When the answer of
 * the worker was lost, the dialog says that the outcome is unknown, never
 * sends it again, and has the page read the sandboxes again with onUnknown.
 * When no worker got it, the dialog says that nothing changed. A stop or a
 * deletion that the sandbox agreed to but that goes on, while it saves its
 * files, is done for the dialog too.
 */
export function SandboxActionDialog({
  pending,
  remoteNode,
  onClose,
  onDone,
  onUnknown,
}: {
  pending: PendingAction | null;
  remoteNode: string;
  onClose: () => void;
  /**
   * Called once the server did what pending asks, with ended false while
   * the sandbox still stops.
   */
  onDone: (done: PendingAction, ended: boolean) => void;
  onUnknown: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const [unknown, setUnknown] = React.useState(false);

  React.useEffect(() => {
    setSubmitting(false);
    setError(null);
    setUnknown(false);
  }, [pending]);

  const submit = async () => {
    if (!pending || submitting || unknown) return;
    setSubmitting(true);
    setError(null);
    const params = {
      path: {
        namespace: pathNamespace(pending.sandbox),
        name: pending.sandbox.name,
      },
      query: sandboxesQuery(remoteNode, pending.host),
    };
    let ended: boolean;
    try {
      const { error: apiError, response } =
        pending.kind === 'stop'
          ? await client.POST('/sandboxes/{namespace}/{name}/stop', { params })
          : await client.DELETE('/sandboxes/{namespace}/{name}', { params });
      if (apiError && isAnswerLost(apiError)) {
        setUnknown(true);
        setError(
          ts(
            'The answer of the worker was lost, so whether it happened is unknown. The list now shows what the host has.'
          )
        );
        onUnknown();
        return;
      }
      if (apiError) {
        const reason = getQueryErrorMessage(
          apiError,
          ts('The request failed.')
        );
        setError(
          pending.host && isNotTaken(apiError, response.status)
            ? ts('Nothing changed on the host: {reason}', { reason })
            : reason
        );
        return;
      }
      ended = response.status !== STILL_STOPPING;
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
      return;
    } finally {
      setSubmitting(false);
    }
    onDone(pending, ended);
  };

  const name = pending?.sandbox.name ?? '';
  const deleting = pending?.kind === 'delete';
  return (
    <ConfirmDialog
      title={
        deleting
          ? ts('Delete sandbox {name}', { name })
          : ts('Stop sandbox {name}', { name })
      }
      buttonText={deleting ? ts('Delete') : ts('Stop')}
      visible={!!pending}
      dismissModal={() => !submitting && onClose()}
      cancelDisabled={submitting}
      submitDisabled={submitting || unknown}
      onSubmit={() => void submit()}
      initialFocus={deleting ? 'cancel' : 'confirm'}
    >
      <div className="space-y-2 text-sm">
        {pending?.hostName && (
          <p>{ts('It is on the host {host}.', { host: pending.hostName })}</p>
        )}
        {pending?.sandbox.deletedNamespaceId && (
          <p>
            {ts('It belongs to the deleted namespace {namespace}.', {
              namespace: pending.sandbox.namespace,
            })}
          </p>
        )}
        {pending?.sandbox.hostNamespaceId && (
          <p>
            {ts(
              'It belongs to the namespace {namespace} of its host, which this server does not have.',
              { namespace: pending.sandbox.namespace }
            )}
          </p>
        )}
        <p>
          {deleting
            ? ts(
                'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.'
              )
            : ts(
                'This stops it and keeps its files. The next step that names it starts it again.'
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
