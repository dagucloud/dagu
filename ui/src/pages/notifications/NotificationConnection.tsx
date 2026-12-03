// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
  CreateNotificationConnectionRequestGrant,
  OAuthAppKind,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { Input } from '@/components/ui/input';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useClient, useQuery } from '@/hooks/api';
import { useConnectionAttention } from '@/hooks/useConnectionAttention';
import { useI18n } from '@/i18n/I18nProvider';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import { ConnectDialog } from '@/pages/connections/ConnectDialog';
import { splitList, splitScopes } from '@/pages/connections/oauth2';
import { ConnectionStatusBadge, LOCAL_NODE } from '@/pages/connections/shared';
import { Loader2, PlugZap, Trash2 } from 'lucide-react';
import React, { useEffect, useRef, useState } from 'react';

const QUERY = { params: { query: { remoteNode: LOCAL_NODE } } };

/**
 * The notification connection, which the notification SMTP settings sign
 * in through: its status, with connect, reconnect, a token fetch for
 * client credentials, and remove, or a form that creates it. Its status is
 * read again when the attention stream reports a change, so the panel adds
 * no polling.
 */
export function NotificationConnectionPanel({
  smtpHost,
}: {
  /** The saved SMTP host, which the bound hosts start with. */
  smtpHost: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const attention = useConnectionAttention();
  const {
    data: connection,
    error: loadError,
    isLoading,
    mutate,
  } = useQuery('/notification-settings/connection', QUERY, {
    revalidateOnFocus: false,
  });
  const [connecting, setConnecting] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  // The attention stream already wakes on each status change, so its
  // value changing is the cue to read the connection again.
  const seenAttention = useRef(attention.notificationConnection);
  useEffect(() => {
    if (seenAttention.current === attention.notificationConnection) return;
    seenAttention.current = attention.notificationConnection;
    void mutate();
  }, [attention.notificationConnection, mutate]);

  const missing = !connection && isNotFoundQueryError(loadError);
  const clientCredentials =
    connection?.grant === ConnectionGrant.client_credentials;

  async function run(
    action: () => Promise<{ error?: { message?: string } }>,
    failed: string
  ) {
    setBusy(true);
    setActionError(null);
    try {
      const { error } = await action();
      if (error) throw new Error(error.message || failed);
      await mutate();
    } catch (err) {
      setActionError(
        err instanceof Error && err.message ? err.message : failed
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <section
      aria-label={ts('Notification connection')}
      className="space-y-3 rounded-lg border border-border bg-card p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <h2 className="text-sm font-semibold">
            {ts('Notification connection')}
          </h2>
          {connection && <ConnectionStatusBadge status={connection.status} />}
        </div>
        {connection && (
          <div className="flex flex-wrap items-center gap-2">
            {connection.status !== ConnectionStatus.broken && (
              <Button
                size="sm"
                variant="primary"
                disabled={busy}
                onClick={() =>
                  clientCredentials
                    ? void run(
                        () =>
                          client.POST(
                            '/notification-settings/connection/token',
                            QUERY
                          ),
                        ts('Could not fetch a token.')
                      )
                    : setConnecting(true)
                }
              >
                {busy ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <PlugZap className="h-4 w-4" />
                )}
                {connection.status === ConnectionStatus.pending
                  ? ts('Connect')
                  : ts('Reconnect')}
              </Button>
            )}
            <Button size="sm" disabled={busy} onClick={() => setRemoving(true)}>
              <Trash2 className="h-4 w-4" />
              {ts('Remove')}
            </Button>
          </div>
        )}
      </div>
      <p className="text-sm text-muted-foreground">
        {ts(
          'Email notifications sign in through this connection. It belongs to no workspace, and no DAG can name it.'
        )}
      </p>
      {actionError && (
        <p role="alert" className="text-sm text-destructive">
          {actionError}
        </p>
      )}
      {connection?.statusReason && (
        <p
          role="status"
          className="whitespace-normal break-words rounded-md bg-warning/10 p-2 text-sm"
        >
          {connection.statusReason}
        </p>
      )}
      {connection && (
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
          {connection.account && (
            <>
              <dt className="text-muted-foreground">{ts('Account')}</dt>
              <dd className="break-words">{connection.account}</dd>
            </>
          )}
          <dt className="text-muted-foreground">{ts('Bound hosts')}</dt>
          <dd className="break-words">{connection.boundHosts.join(', ')}</dd>
        </dl>
      )}
      {isLoading && <Loader2 className="h-4 w-4 animate-spin" />}
      {missing && (
        <CreateNotificationConnection
          smtpHost={smtpHost}
          onCreated={() => void mutate()}
        />
      )}

      {connection && !clientCredentials && connecting && (
        <ConnectDialog
          connection={connection}
          open
          onClose={() => setConnecting(false)}
          onConnected={() => void mutate()}
          onReplaced={() => void mutate()}
          onRemoved={() => void mutate()}
        />
      )}
      <ConfirmModal
        title={ts('Remove notification connection')}
        buttonText={ts('Remove')}
        visible={removing}
        dismissModal={() => setRemoving(false)}
        onSubmit={() => {
          setRemoving(false);
          void run(
            () => client.DELETE('/notification-settings/connection', QUERY),
            ts('Could not remove the connection.')
          );
        }}
        initialFocus="cancel"
      >
        <p className="text-sm text-muted-foreground">
          {ts(
            'Remove the notification connection? Its tokens are deleted, and email notifications that sign in through it fail until one is connected again.'
          )}
        </p>
      </ConfirmModal>
    </section>
  );
}

/**
 * Creates the notification connection on an oauth2 app, with the scopes
 * and bound hosts given. Only an admin may choose client credentials.
 */
function CreateNotificationConnection({
  smtpHost,
  onCreated,
}: {
  smtpHost: string;
  onCreated: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const isAdmin = useIsAdmin();
  const { data: appsData } = useQuery('/oauth-apps', QUERY);
  const apps = (appsData?.apps ?? []).filter(
    (app) =>
      app.provider === ConnectionProviderName.oauth2 &&
      app.kind !== OAuthAppKind.dcr
  );
  const [app, setApp] = useState('');
  const [grant, setGrant] = useState(
    CreateNotificationConnectionRequestGrant.authorization_code
  );
  const [scopes, setScopes] = useState('');
  const [hosts, setHosts] = useState(smtpHost);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function create() {
    setBusy(true);
    setError(null);
    const failed = ts('Could not create the connection.');
    try {
      const { error: apiError } = await client.POST(
        '/notification-settings/connection',
        {
          ...QUERY,
          body: {
            app,
            grant,
            scopes: splitScopes(scopes),
            boundHosts: splitList(hosts),
          },
        }
      );
      if (apiError) throw new Error(apiError.message || failed);
      onCreated();
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      setBusy(false);
    }
  }

  if (appsData && apps.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        {ts('No oauth2 app yet. An admin adds one on the Connections page.')}
      </p>
    );
  }
  return (
    <form
      className="space-y-3"
      onSubmit={(event) => {
        event.preventDefault();
        void create();
      }}
    >
      <p className="text-sm">
        {ts(
          'No notification connection yet. Create one on an oauth2 app whose bound hosts include the SMTP host.'
        )}
      </p>
      {error && (
        <p role="alert" className="text-sm text-destructive">
          {error}
        </p>
      )}
      <div className="grid gap-3 md:grid-cols-2">
        <div className="space-y-2">
          <p className="text-sm font-medium">{ts('OAuth app')}</p>
          <Select value={app} onValueChange={setApp}>
            <SelectTrigger className="w-full" aria-label={ts('OAuth app')}>
              <SelectValue placeholder={ts('Choose an app')} />
            </SelectTrigger>
            <SelectContent>
              {apps.map((item) => (
                <SelectItem key={item.id} value={item.id}>
                  {item.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        {isAdmin && (
          <div className="space-y-2">
            <p className="text-sm font-medium">{ts('Grant')}</p>
            <Select
              value={grant}
              onValueChange={(value) =>
                setGrant(value as CreateNotificationConnectionRequestGrant)
              }
            >
              <SelectTrigger className="w-full" aria-label={ts('Grant')}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem
                  value={
                    CreateNotificationConnectionRequestGrant.authorization_code
                  }
                >
                  {ts('Sign in an account')}
                </SelectItem>
                <SelectItem
                  value={
                    CreateNotificationConnectionRequestGrant.client_credentials
                  }
                >
                  {ts('Client credentials')}
                </SelectItem>
              </SelectContent>
            </Select>
          </div>
        )}
      </div>
      <label className="block space-y-2">
        <span className="text-sm font-medium">{ts('Scopes')}</span>
        <Input
          value={scopes}
          onChange={(event) => setScopes(event.target.value)}
        />
      </label>
      <label className="block space-y-2">
        <span className="text-sm font-medium">{ts('Bound hosts')}</span>
        <Input
          value={hosts}
          onChange={(event) => setHosts(event.target.value)}
        />
        <span className="block text-xs text-muted-foreground">
          {ts(
            'The hosts that may receive the token, separated by spaces or commas. Dagu sends it to no other host.'
          )}
        </span>
      </label>
      <Button
        type="submit"
        variant="primary"
        disabled={
          busy ||
          !app ||
          splitScopes(scopes).length === 0 ||
          splitList(hosts).length === 0
        }
      >
        {busy && <Loader2 className="h-4 w-4 animate-spin" />}
        {ts('Create')}
      </Button>
    </form>
  );
}
