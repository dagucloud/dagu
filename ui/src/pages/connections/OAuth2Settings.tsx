// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionGrant, ConnectionStatus } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { Loader2, Pencil } from 'lucide-react';
import React, { useState } from 'react';
import { ScopeList } from './ConnectDialog';
import { Field, describedBy } from './OAuth2Steps';
import {
  invalidBoundHosts,
  invalidScopes,
  scopesWithComma,
  splitList,
  splitScopes,
} from './oauth2';
import {
  type Connection,
  LOCAL_NODE,
  useCanReadOAuthApps,
  useConnectionAccess,
} from './shared';

/**
 * The OAuth app, grant, scopes, and bound hosts of an oauth2 connection.
 * A manager changes the scopes and bound hosts, and only an admin those of
 * a client credentials connection (Spec 107, Permissions).
 */
export function OAuth2Settings({
  connection,
  onChanged,
}: {
  connection: Connection;
  onChanged: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const isAdmin = useIsAdmin();
  const { canManage } = useConnectionAccess(connection.workspace);
  const canReadApps = useCanReadOAuthApps();
  const clientCredentials =
    connection.grant === ConnectionGrant.client_credentials;
  const canEdit = canManage && (!clientCredentials || isAdmin);
  // Those who may not read apps see the app's ID.
  const { data: app } = useQuery(
    '/oauth-apps/{appId}',
    whenEnabled(canReadApps, {
      params: {
        path: { appId: connection.app },
        query: { remoteNode: LOCAL_NODE },
      },
    })
  );
  const [editing, setEditing] = useState(false);
  const [scopes, setScopes] = useState('');
  const [hosts, setHosts] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [reconnectNeeded, setReconnectNeeded] = useState(false);
  const scopeList = splitScopes(scopes);
  const hostList = splitList(hosts);
  const badScopes = invalidScopes(scopeList);
  const commaScopes = scopesWithComma(scopeList);
  const badHosts = invalidBoundHosts(hostList);
  const ready =
    scopeList.length > 0 &&
    badScopes.length === 0 &&
    hostList.length > 0 &&
    badHosts.length === 0;

  function edit() {
    setScopes(connection.scopes.join(' '));
    setHosts(connection.boundHosts.join(' '));
    setError(null);
    setEditing(true);
  }

  async function save() {
    if (!ready || saving) return;
    setSaving(true);
    setError(null);
    const failed = ts('Could not change the connection.');
    const rescoped = scopeList.join(' ') !== connection.scopes.join(' ');
    try {
      const { error: apiError } = await client.PATCH('/connections/{name}', {
        params: {
          path: { name: connection.name },
          query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
        },
        // Scopes go only when they change, so a hosts-only edit never
        // rewrites them, nor rescopes a client credentials token.
        body: rescoped
          ? { scopes: scopeList, boundHosts: hostList }
          : { boundHosts: hostList },
      });
      if (apiError) throw new Error(apiError.message || failed);
      // A signed-in grant keeps its token until a reconnect asks for the
      // new scopes; a client credentials one is fetched again at once.
      setReconnectNeeded(
        (current) =>
          current ||
          (rescoped &&
            !clientCredentials &&
            connection.status !== ConnectionStatus.pending)
      );
      setEditing(false);
      onChanged();
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="card-obsidian space-y-3 p-3 text-sm">
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-sm font-semibold">{ts('OAuth 2.0')}</h2>
        {canEdit && !editing && (
          <Button size="sm" onClick={edit}>
            <Pencil className="h-3.5 w-3.5" />
            {ts('Edit scopes and hosts')}
          </Button>
        )}
      </div>
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
        <dt className="text-muted-foreground">{ts('OAuth app')}</dt>
        <dd className="min-w-0 break-words">{app?.name ?? connection.app}</dd>
        <dt className="text-muted-foreground">{ts('Grant')}</dt>
        <dd>
          {clientCredentials
            ? ts('Client credentials')
            : ts('Sign in an account')}
        </dd>
        {!editing && (
          <>
            <dt className="text-muted-foreground">{ts('Scopes')}</dt>
            <dd className="min-w-0">
              <ScopeList scopes={connection.scopes} />
            </dd>
            <dt className="text-muted-foreground">{ts('Bound hosts')}</dt>
            <dd className="min-w-0">
              <ScopeList scopes={connection.boundHosts} />
            </dd>
          </>
        )}
      </dl>
      {reconnectNeeded && !editing && (
        <p role="status" className="rounded-md bg-warning/10 p-2">
          {ts('Reconnect to ask for the new scopes.')}
        </p>
      )}
      {editing && (
        <div className="space-y-2.5">
          {error && (
            <p
              role="alert"
              className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
            >
              {error}
            </p>
          )}
          <Field
            id="oauth2-edit-scopes"
            label={ts('Scopes')}
            error={
              badScopes.length > 0
                ? ts(
                    'Not a scope: {scopes}. A scope is one word of printable ASCII, without quotes or backslashes.',
                    { scopes: badScopes.join(' ') }
                  )
                : undefined
            }
            warning={
              commaScopes.length > 0
                ? ts(
                    'A comma does not separate scopes: {scopes}. Separate scopes with spaces.',
                    { scopes: commaScopes.join(' ') }
                  )
                : undefined
            }
            hint={
              clientCredentials
                ? ts('Saving new scopes fetches a token for them at once.')
                : ts(
                    'The token keeps its scopes until the next reconnect asks for the new ones.'
                  )
            }
          >
            <Input
              id="oauth2-edit-scopes"
              value={scopes}
              onChange={(event) => setScopes(event.target.value)}
              autoComplete="off"
              className="h-8"
              aria-invalid={badScopes.length > 0}
              aria-describedby={describedBy('oauth2-edit-scopes', {
                error: badScopes.length > 0,
                warning: commaScopes.length > 0,
              })}
            />
          </Field>
          <Field
            id="oauth2-edit-hosts"
            label={ts('Bound hosts')}
            error={
              badHosts.length > 0
                ? ts(
                    'Not a host: {hosts}. Give a hostname or host:port, without a scheme, path, or wildcard.',
                    { hosts: badHosts.join(' ') }
                  )
                : undefined
            }
          >
            <Input
              id="oauth2-edit-hosts"
              value={hosts}
              onChange={(event) => setHosts(event.target.value)}
              autoComplete="off"
              className="h-8"
              aria-invalid={badHosts.length > 0}
              aria-describedby={
                badHosts.length > 0 ? 'oauth2-edit-hosts-error' : undefined
              }
            />
          </Field>
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="primary"
              disabled={!ready || saving}
              onClick={() => void save()}
            >
              {saving && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Save')}
            </Button>
            <Button
              size="sm"
              variant="ghost"
              disabled={saving}
              onClick={() => setEditing(false)}
            >
              {ts('Cancel')}
            </Button>
          </div>
        </div>
      )}
      {connection.grantedScopes.length > 0 && (
        <div className="space-y-1">
          <h3 className="text-xs font-medium text-muted-foreground">
            {ts('Granted scopes')}
          </h3>
          <ScopeList scopes={connection.grantedScopes} />
        </div>
      )}
    </section>
  );
}
