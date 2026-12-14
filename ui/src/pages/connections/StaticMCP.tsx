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
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { fetchWithTimeout } from '@/lib/requestTimeout';
import { Loader2 } from 'lucide-react';
import React, { useRef, useState } from 'react';
import { BLANK_URL, ServerURLField } from './MCPSteps';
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

// The server ends a listing of the tools within two minutes, waits for
// another listing included; a request waits a little longer.
const TOOL_LISTING_TIMEOUT_MS = (120 + 10) * 1000;

/** The fetch of a request that may list a connection's tools. */
export function toolListingFetch(request: Request): Promise<Response> {
  return fetchWithTimeout(request, undefined, TOOL_LISTING_TIMEOUT_MS);
}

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
 * not be listed.
 */
export function StaticSummary({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  return (
    <>
      {connection.host}
      <span className="text-muted-foreground">
        {' · '}
        <CredentialState connection={connection} />
      </span>
      <ToolCount connection={connection} />
    </>
  );
}

/**
 * The tool count of the catalog that the list read as stored, or why its
 * last listing failed. A connection that is not connected shows the
 * reason of its status instead, since no listing reaches its server.
 */
function ToolCount({
  connection,
}: {
  connection: Connection;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const failure =
    connection.status === ConnectionStatus.connected
      ? connection.catalog?.error
      : connection.statusReason;
  if (failure) {
    return <span className="mt-1 block text-warning">{failure}</span>;
  }
  const count = connection.catalog?.toolCount;
  if (count === undefined) return null;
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
 * its current headers, and replaces the stored set with them, with a new
 * URL of the server when one is given. A broken connection, whose create
 * may have stopped before its URL was stored, needs the URL. The values
 * and the URL stay in their fields, which each request clears, and in no
 * state.
 */
export function RotateCredentialsDialog({
  connection,
  onClose,
  onSettled,
}: {
  connection: Connection;
  onClose: () => void;
  /** Called once each request settles, whatever its outcome. */
  onSettled: () => void;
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
  const urlRef = useRef<HTMLInputElement>(null);
  const [url, setURL] = useState(BLANK_URL);
  const urlRequired = connection.status === ConnectionStatus.broken;
  const ready =
    form.ready(kind) && url.static === null && !(urlRequired && url.blank);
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
    const resource = urlRef.current?.value.trim() ?? '';
    try {
      const { error: apiError } = await client.PATCH('/connections/{name}', {
        params: {
          path: { name: connection.name },
          query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
        },
        // The headers replace the whole stored set, so the empty set of a
        // token or of no credential removes the other values. A new URL
        // goes with the values, as the server requires.
        body: {
          headers: {},
          ...form.values(kind),
          ...(resource ? { resource } : {}),
        },
      });
      if (apiError) failure = apiError.message || failed;
    } catch (err) {
      failure = err instanceof Error && err.message ? err.message : failed;
    } finally {
      // A failed rotation asks for the values again rather than keep them.
      form.clear();
      if (urlRef.current) urlRef.current.value = '';
      setURL(BLANK_URL);
      setSaving(false);
    }
    onSettled();
    if (failure) {
      setError(failure);
      return;
    }
    onClose();
  }

  return (
    <Dialog open onOpenChange={(isOpen) => !isOpen && close()}>
      <DialogContent className="max-h-[90dvh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-lg">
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
        {/* The form's children are the dialog's rows: its fields scroll,
            and its buttons stay in view. */}
        <form
          className="contents"
          onSubmit={(event) => {
            event.preventDefault();
            if (ready && !saving) void rotate();
          }}
        >
          <div className="min-h-0 space-y-3 overflow-y-auto text-sm">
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
            <ServerURLField
              id="rotate-url"
              inputRef={urlRef}
              problem={url.static}
              onCheck={setURL}
              label={
                urlRequired ? ts('MCP server URL') : ts('New MCP server URL')
              }
              hint={
                urlRequired
                  ? ts(
                      'The connection holds no URL that Dagu can read. Enter the server’s URL again.'
                    )
                  : ts('Optional. Leave it empty to keep the URL of {host}.', {
                      host: connection.host ?? '',
                    })
              }
            />
          </div>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={close}>
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={!ready || saving}>
              {saving && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Rotate credentials')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
