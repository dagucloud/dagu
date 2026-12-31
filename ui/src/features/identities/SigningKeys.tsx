// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useLicenseState } from '@/hooks/useLicense';
import React, { useId, useState } from 'react';
import {
  IdentityKeyState,
  IdentityRotationStep,
  type components,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import RelativeTime from '@/components/ui/relative-time';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient, useQuery } from '@/hooks/api';
import { useClock } from '@/hooks/useClock';
import { useI18n } from '@/i18n/I18nProvider';
import { formatAbsoluteTime } from '@/lib/dagRunTiming';
import { getQueryErrorMessage } from '@/lib/queryErrors';

type CloudUpload = components['schemas']['IdentityCloudUpload'];

/**
 * How long after a rotation the page reads the state again. The server sends
 * the new keys to Dagu Cloud only after its answer, and this is mostly enough.
 */
const UPLOAD_MS = 3_000;

/** What each state means, as keys of the static messages. */
const STATE_TEXTS: Record<IdentityKeyState, string> = {
  [IdentityKeyState.next]: 'Next (does not sign yet)',
  [IdentityKeyState.current]: 'Current (signs)',
  [IdentityKeyState.retired]: 'Retired (no longer signs)',
};

/**
 * The keys that sign the server's identity tokens, whether Dagu Cloud has
 * them, and the steps of a rotation with what an admin does at the providers.
 * Only an admin can read them. For a server without a key that it can read,
 * it shows only why the server signs no token, and nothing when it can sign or
 * is not connected to Dagu Cloud.
 */
export function SigningKeys(): React.ReactElement | null {
  const { t, ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  // Only a license that checks in with Dagu Cloud has a server ID.
  const connected = Boolean(useLicenseState().license.serverId);
  const { data: status, mutate } = useQuery('/identity', {
    params: { query: { remoteNode } },
  });
  const [rotating, setRotating] = useState(false);
  const [refusal, setRefusal] = useState<string>();
  const [asking, setAsking] = useState(false);
  const [replaced, setReplaced] = useState(false);

  async function rotate(step: IdentityRotationStep) {
    setRotating(true);
    setRefusal(undefined);
    try {
      const { data, error } = await client.POST('/identity/rotate', {
        params: { query: { remoteNode } },
        body: { step },
      });
      if (!data) throw error;
      await mutate(data, { revalidate: false });
      setReplaced(step === IdentityRotationStep.replace);
      setTimeout(() => void mutate(), UPLOAD_MS);
    } catch (err) {
      setRefusal(getQueryErrorMessage(err, t('common.requestFailed')));
      // Another admin, or this request before it failed, may have changed the
      // keys.
      void mutate();
    } finally {
      setRotating(false);
    }
  }

  // A server that is not connected has an error even if it never needed a key,
  // and nobody who uses no identity should see it.
  if (!status || (!status.keys.length && !(status.error && connected))) {
    return null;
  }
  const hasNext = status.keys.some(
    (key) => key.state === IdentityKeyState.next
  );
  const task = hasNext
    ? 'Every provider needs the next key before you activate it:'
    : replaced
      ? 'Each provider trusts the old keys, also a leaked one, until it has the new key:'
      : undefined;

  return (
    <section
      aria-labelledby="signing-keys-heading"
      className="flex flex-col gap-4"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h2 id="signing-keys-heading" className="text-sm font-semibold">
            {ts('Signing keys')}
          </h2>
          <p className="text-sm text-muted-foreground">
            {ts('They sign the tokens of the identities on this server.')}
          </p>
        </div>
        {status.keys.length > 0 && (
          <div className="flex flex-wrap items-center gap-2">
            {!hasNext && (
              <Button
                size="sm"
                variant="outline"
                disabled={rotating}
                onClick={() => void rotate(IdentityRotationStep.add)}
              >
                {ts('Add next key')}
              </Button>
            )}
            <Button
              size="sm"
              variant="outline"
              disabled={rotating}
              onClick={() => setAsking(true)}
            >
              {ts('Replace all keys')}
            </Button>
          </div>
        )}
      </div>

      {status.error && <Problem>{status.error}</Problem>}
      {refusal && <Problem>{refusal}</Problem>}

      {status.keys.length > 0 && (
        <div className="card-obsidian overflow-auto">
          <Table className="text-xs">
            <TableHeader>
              <TableRow>
                <TableHead>{ts('Key ID')}</TableHead>
                <TableHead>{ts('State')}</TableHead>
                <TableHead>{ts('Created')}</TableHead>
                <TableHead>
                  <span className="sr-only">{ts('Actions')}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {status.keys.map((key) => (
                <TableRow key={key.kid}>
                  <TableCell className="whitespace-nowrap font-mono">
                    {key.kid}
                  </TableCell>
                  <TableCell>{ts(STATE_TEXTS[key.state])}</TableCell>
                  <TableCell>
                    <RelativeTime timestamp={key.createdAt} />
                  </TableCell>
                  <TableCell>
                    {key.state === IdentityKeyState.next && (
                      <Activate
                        from={key.activatableAt}
                        disabled={rotating}
                        onClick={() =>
                          void rotate(IdentityRotationStep.activate)
                        }
                      />
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      {/* A server that signs no token sends no keys, and tells no upload. */}
      {status.error && status.keys.length > 0 && (
        <p className="text-sm text-warning">
          {ts('Dagu Cloud gets no new keys until the error above is fixed.')}
        </p>
      )}
      {status.cloudUpload && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <CloudUploadText upload={status.cloudUpload} />
          {!status.cloudUpload.acknowledgedAt && (
            <Button size="xs" variant="outline" onClick={() => void mutate()}>
              {ts('Check again')}
            </Button>
          )}
        </div>
      )}

      {task && (
        <div role="status" className="rounded-md bg-warning/10 p-3 text-sm">
          <p className="font-medium">{ts(task)}</p>
          <ul className="mt-1 list-disc space-y-1 pl-5">
            <li>
              {ts(
                'Google Cloud and Vault get it only from you. Run the script under “Keys only” in the setup of an identity, on the page of a DAG or a connection. Do this once for each pool provider and auth mount. If Terraform manages it, apply the configuration under “Terraform” again.'
              )}
            </li>
            <li>
              {ts(
                'AWS, Azure, and other services fetch it once Dagu Cloud has it and their copy of the keys expires.'
              )}
            </li>
          </ul>
        </div>
      )}

      <ConfirmDialog
        title={ts('Replace all keys')}
        buttonText={ts('Replace all keys')}
        visible={asking}
        dismissModal={() => setAsking(false)}
        onSubmit={() => {
          setAsking(false);
          void rotate(IdentityRotationStep.replace);
        }}
        initialFocus="cancel"
        restoreFocus
      >
        <div className="space-y-2 text-sm">
          <p>
            {ts(
              'Do this if a key leaked. One new key replaces all keys at once.'
            )}
          </p>
          <ul className="list-disc space-y-1 pl-5">
            <li>
              {ts(
                'Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key.'
              )}
            </li>
            <li>
              {ts(
                'AWS, Azure, and other services trust the old keys until Dagu Cloud has the new key and their copy of the keys expires.'
              )}
            </li>
            <li>
              {ts(
                'Each provider refuses new tokens until it has the new key. A running step can fail until it gets a new token.'
              )}
            </li>
          </ul>
        </div>
      </ConfirmDialog>
    </section>
  );
}

/** What is wrong, in the words of the server. */
function Problem({ children }: { children: string }): React.ReactElement {
  return (
    <p
      role="alert"
      className="whitespace-pre-line break-words rounded-md bg-destructive/10 p-2 text-sm text-destructive"
    >
      {children}
    </p>
  );
}

/** Whether Dagu Cloud has the keys, or why it does not. */
function CloudUploadText({
  upload: { acknowledgedAt, error },
}: {
  upload: CloudUpload;
}): React.ReactElement {
  const { ts } = useI18n();
  if (acknowledgedAt) {
    return (
      <span className="text-muted-foreground">
        {ts('Dagu Cloud has had the keys since {time}.', {
          time: formatAbsoluteTime(acknowledgedAt, { seconds: false }) ?? '',
        })}
      </span>
    );
  }
  return (
    <span className="min-w-0 break-words text-warning">
      {error
        ? ts('Dagu Cloud does not have the keys: {reason}', { reason: error })
        : ts(
            'Dagu Cloud does not have the keys yet. The server is sending them.'
          )}
    </span>
  );
}

/**
 * Makes the next key sign, once from has passed. Until then the time stands
 * beside it. from is undefined until Dagu Cloud has the key.
 */
function Activate({
  from,
  disabled,
  onClick,
}: {
  from?: string;
  disabled: boolean;
  onClick: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const id = useId();
  const due = useClock(
    from ? 1000 : null,
    (now) => !!from && now >= Date.parse(from)
  );
  return (
    <div className="flex items-center justify-end gap-2">
      {!due && (
        <span id={id} className="text-muted-foreground">
          {from
            ? ts('From {time}', {
                time: formatAbsoluteTime(from, { seconds: false }) ?? '',
              })
            : ts('One hour after Dagu Cloud has it')}
        </span>
      )}
      <Button
        size="xs"
        variant="outline"
        disabled={disabled || !due}
        aria-describedby={due ? undefined : id}
        onClick={onClick}
      >
        {ts('Activate')}
      </Button>
    </div>
  );
}
