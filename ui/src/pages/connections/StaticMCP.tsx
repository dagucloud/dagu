// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionStatus } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { Loader2 } from 'lucide-react';
import React, { useState } from 'react';
import { MCPCredential } from './mcp';
import {
  CredentialChoice,
  StaticCredentialFields,
  useStaticCredential,
} from './StaticCredential';
import { type Connection, LOCAL_NODE } from './shared';

const ROTATION_KINDS = [
  MCPCredential.token,
  MCPCredential.headers,
  MCPCredential.none,
] as const;

function headerNames(connection: Connection): string[] {
  return (connection.headers ?? []).map((header) => header.name);
}

/** What a static mcp connection holds: a token, its header names, or none. */
function CredentialState({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  const names = headerNames(connection);
  if (connection.tokenSet) return <>{ts('Token set')}</>;
  if (names.length > 0) {
    return <>{ts('Headers {names}', { names: names.join(', ') })}</>;
  }
  return <>{ts('No credential')}</>;
}

/**
 * The list row's summary of a static mcp connection: the host of its MCP
 * server, its credential, and the count of its tools or why they could
 * not be listed. canList tells whether the user may list them.
 */
export function StaticSummary({
  connection,
  canList,
}: {
  connection: Connection;
  canList: boolean;
}): React.ReactElement {
  return (
    <>
      {connection.host}
      <span className="text-muted-foreground">
        {' · '}
        <CredentialState connection={connection} />
      </span>
      <ToolCount connection={connection} canList={canList} />
    </>
  );
}

/**
 * The count of a connected static connection's tools, or why they could
 * not be listed. Any other status shows its reason, since a listing would
 * send nothing.
 */
function ToolCount({
  connection,
  canList,
}: {
  connection: Connection;
  canList: boolean;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const connected = connection.status === ConnectionStatus.connected;
  const { data, error } = useQuery(
    '/connections/{name}/tools',
    whenEnabled(canList && connected, {
      params: {
        path: { name: connection.name },
        query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
      },
    }),
    // A stale catalog makes the server list the tools again, so a focus
    // of the tab does not ask for them.
    { revalidateOnFocus: false }
  );
  const failure = !connected
    ? connection.statusReason
    : error
      ? getQueryErrorMessage(error, ts('Could not list the tools.'))
      : data?.servers.find((server) => server.error)?.error;
  if (failure) {
    return <span className="mt-1 block text-warning">{failure}</span>;
  }
  if (!data) return null;
  const count = data.servers.reduce(
    (total, server) => total + server.tools.length,
    0
  );
  return (
    <span className="text-muted-foreground">
      {' · '}
      {count === 1 ? ts('1 tool') : ts('{count} tools', { count })}
    </span>
  );
}

/** The host and the credential of a static mcp connection, read-only. */
export function StaticSettings({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <section className="card-obsidian space-y-3 p-3 text-sm">
      <h2 className="text-sm font-semibold">{ts('MCP server')}</h2>
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
        <dt className="text-muted-foreground">{ts('Host')}</dt>
        <dd className="min-w-0 break-words">{connection.host}</dd>
        <dt className="text-muted-foreground">{ts('Credential')}</dt>
        <dd className="min-w-0 break-words">
          <CredentialState connection={connection} />
        </dd>
      </dl>
    </section>
  );
}

/**
 * Asks for every value of a static mcp connection again, with the names of
 * its current headers, and replaces the stored set with them. The values
 * stay in their fields, which each request clears, and in no state.
 */
export function RotateCredentialsDialog({
  connection,
  onClose,
  onRotated,
}: {
  connection: Connection;
  onClose: () => void;
  onRotated: () => void;
}): React.ReactElement {
  const client = useClient();
  const { ts } = useI18n();
  const names = headerNames(connection);
  const [kind, setKind] = useState(
    names.length > 0
      ? MCPCredential.headers
      : connection.tokenSet
        ? MCPCredential.token
        : MCPCredential.none
  );
  const form = useStaticCredential(names);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function close() {
    if (!saving) onClose();
  }

  async function rotate() {
    const failed = ts('Could not rotate the credential.');
    setSaving(true);
    setError(null);
    let failure: string | null = null;
    try {
      const { error: apiError } = await client.PATCH('/connections/{name}', {
        params: {
          path: { name: connection.name },
          query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
        },
        // The headers replace the whole stored set, so the empty set of a
        // token or of no credential removes the other values.
        body: { headers: {}, ...form.values(kind) },
      });
      if (apiError) failure = apiError.message || failed;
    } catch (err) {
      failure = err instanceof Error && err.message ? err.message : failed;
    } finally {
      // A failed rotation asks for the values again rather than keep them.
      form.clear();
      setSaving(false);
    }
    if (failure) {
      setError(failure);
      return;
    }
    onRotated();
    onClose();
  }

  return (
    <Dialog open onOpenChange={(isOpen) => !isOpen && close()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {ts('Rotate the credential of {name}', { name: connection.name })}
          </DialogTitle>
          <DialogDescription>
            {ts(
              'The new values replace every stored one, and Dagu lists the server’s tools with them.'
            )}
          </DialogDescription>
        </DialogHeader>
        <form
          className="space-y-3 text-sm"
          onSubmit={(event) => {
            event.preventDefault();
            if (form.ready(kind) && !saving) void rotate();
          }}
        >
          {error && (
            <p
              role="alert"
              className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
            >
              {error}
            </p>
          )}
          <CredentialChoice
            kinds={ROTATION_KINDS}
            value={kind}
            onChange={(next) => {
              form.clear();
              setKind(next);
            }}
            disabled={saving}
          />
          <StaticCredentialFields kind={kind} form={form} />
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={close}>
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={!form.ready(kind) || saving}
            >
              {saving && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Rotate credentials')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
