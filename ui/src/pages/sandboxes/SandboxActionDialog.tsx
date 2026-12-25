// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import type { components } from '@/api/v1/schema';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';

type Sandbox = components['schemas']['Sandbox'];

/** A stop or a deletion that the user asked for and has not confirmed. */
export type PendingAction = { kind: 'stop' | 'delete'; sandbox: Sandbox };

/** Asks before a stop or a deletion, and sends it. */
export function SandboxActionDialog({
  pending,
  remoteNode,
  onClose,
  onDone,
}: {
  pending: PendingAction | null;
  remoteNode: string;
  onClose: () => void;
  /** Called once the server did what pending asks. */
  onDone: (done: PendingAction) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  React.useEffect(() => {
    setSubmitting(false);
    setError(null);
  }, [pending]);

  const submit = async () => {
    if (!pending || submitting) return;
    setSubmitting(true);
    setError(null);
    const params = {
      path: {
        // The path names a namespace that no longer exists by its ID.
        namespace:
          pending.sandbox.deletedNamespaceId ?? pending.sandbox.namespace,
        name: pending.sandbox.name,
      },
      query: { remoteNode },
    };
    try {
      const { error: apiError } =
        pending.kind === 'stop'
          ? await client.POST('/sandboxes/{namespace}/{name}/stop', { params })
          : await client.DELETE('/sandboxes/{namespace}/{name}', { params });
      if (apiError) {
        setError(getQueryErrorMessage(apiError, ts('The request failed.')));
        return;
      }
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
      return;
    } finally {
      setSubmitting(false);
    }
    onDone(pending);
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
      submitDisabled={submitting}
      onSubmit={() => void submit()}
      initialFocus={deleting ? 'cancel' : 'confirm'}
    >
      <div className="space-y-2 text-sm">
        {pending?.sandbox.deletedNamespaceId && (
          <p>
            {ts('It belongs to the deleted namespace {namespace}.', {
              namespace: pending.sandbox.namespace,
            })}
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
