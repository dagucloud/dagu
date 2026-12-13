// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionAuthorizationPhase,
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionRedirectMode,
  ConnectionStatus,
  CreateConnectionRequestClient,
  OAuthAppKind,
  type components,
} from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { CopyButton } from '@/components/ui/copy-button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { CheckCircle2, ExternalLink, Loader2, XCircle } from 'lucide-react';
import React, { useState } from 'react';
import {
  type Connection,
  CopyableValue,
  LOCAL_NODE,
  signInRedirect,
} from './shared';
import { StarterDAGs } from './StarterDAGs';
import { cimdRefused } from './mcp';
import {
  type ConnectStart,
  type ConnectState,
  EXPIRED_REASON,
  useConnectSession,
} from './useConnectSession';

type ConnectionProbe = components['schemas']['ConnectionProbe'];

const QUERY = { params: { query: { remoteNode: LOCAL_NODE } } };

/**
 * The redirect the server picks when the browser names no mode: the first
 * offer for the app's client type, skipping loopback, which needs the CLI's
 * listener.
 */
function usePredictedRedirect(connection: Connection, open: boolean) {
  const { data: providers } = useQuery(
    '/connection-providers',
    whenEnabled(open, QUERY)
  );
  const { data: app } = useQuery(
    '/oauth-apps/{appId}',
    whenEnabled(open, {
      params: {
        path: { appId: connection.app },
        query: { remoteNode: LOCAL_NODE },
      },
    })
  );
  if (!providers || !app) return { app, redirect: undefined, known: false };
  const redirect = app.clientType
    ? signInRedirect(app.clientType, providers.redirects)
    : undefined;
  // The server redirects a web app to the localhost callback it recorded
  // (Spec 107, Localhost Callbacks), not to the one at this page's origin.
  if (
    redirect?.mode === ConnectionRedirectMode.server_callback &&
    providers.appCallbacks &&
    app.callbackUri
  ) {
    return {
      app,
      redirect: { ...redirect, redirectUri: app.callbackUri },
      known: true,
    };
  }
  return { app, redirect, known: true };
}

/**
 * Connects or reconnects a connection: the consent popup, the paste field
 * for a desktop client, and the account to confirm. The redirect URI to
 * register and the client ID an admin must trust show before consent, since
 * Google reports their errors on its own page.
 */
export function ConnectDialog({
  connection,
  open,
  starters = true,
  onClose,
  onConnected,
  onReplaced,
  onRemoved,
}: {
  connection: Connection;
  open: boolean;
  /**
   * Whether Done offers the starter DAGs that name the connection. A DAG's
   * editor offers none, since creating one opens another DAG.
   */
  starters?: boolean;
  onClose: () => void;
  onConnected: () => void;
  /** Called once the connection is added again with another client. */
  onReplaced: () => void;
  /** Called on close when the connection was removed but not added again. */
  onRemoved: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  // A device_code connection signs in only in device code mode, which the
  // server never picks on its own.
  const deviceCode = connection.grant === ConnectionGrant.device_code;
  const startMode = deviceCode ? ConnectionRedirectMode.device_code : undefined;
  const flow = useConnectSession(
    connection.name,
    connection.workspace,
    startMode
  );
  const predicted = usePredictedRedirect(connection, open);
  const [pasted, setPasted] = useState('');
  const phase = flow.state?.phase;
  const mode = flow.session?.mode ?? startMode ?? predicted.redirect?.mode;
  // A client that discovery obtained has its redirect URI already, so
  // nobody registers it.
  const discovered =
    predicted.app?.kind === OAuthAppKind.cimd ||
    predicted.app?.kind === OAuthAppKind.dcr;
  const redirectUri = discovered
    ? undefined
    : (flow.session?.redirectUri ?? predicted.redirect?.redirectUri);
  // Only a connection that never signed in is added again, so no live
  // token is lost.
  const cimdFailed =
    connection.status === ConnectionStatus.pending &&
    phase === ConnectionAuthorizationPhase.failed &&
    cimdRefused(predicted.app, flow.state?.reason);
  const dcr = useAddAgainWithDCR(connection, () => {
    flow.reset();
    onReplaced();
  });
  // A manager's create cannot carry allowTokenExport, which needs admin, so
  // a connection with it set is not offered. Once removed, the create-only
  // retry stays until it succeeds.
  const offerDCR = (cimdFailed && !connection.allowTokenExport) || dcr.removed;
  // The notification connection, which belongs to no workspace, has no
  // starter DAGs: no DAG can name it.
  const notification = connection.workspace === '';
  const clientId = flow.session?.clientId ?? predicted.app?.clientId;
  const isPaste = mode === ConnectionRedirectMode.paste;
  const unavailable =
    !deviceCode && !flow.session && predicted.known && !predicted.redirect;
  const title =
    connection.status === ConnectionStatus.pending
      ? ts('Connect {name}', { name: connection.name })
      : ts('Reconnect {name}', { name: connection.name });

  // A confirm in flight may already have made the new tokens live, so the
  // dialog stays open until it answers.
  const confirming =
    flow.busy && phase === ConnectionAuthorizationPhase.confirm;

  function close() {
    // A replace in flight owns the dialog until it answers.
    if (confirming || dcr.busy) return;
    flow.reset();
    setPasted('');
    if (dcr.removed) onRemoved();
    else onClose();
  }

  async function confirm() {
    if (await flow.confirm()) onConnected();
  }

  return (
    <Dialog open={open} onOpenChange={(isOpen) => !isOpen && close()}>
      <DialogContent className="max-h-[90dvh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            {ts(
              'The live tokens stay in use until you confirm the account that signed in.'
            )}
          </DialogDescription>
        </DialogHeader>

        <div className="min-h-0 space-y-3 overflow-y-auto text-sm">
          {flow.error && (
            <div
              role="alert"
              className="rounded-md bg-destructive/10 p-2 text-destructive"
            >
              {flow.error}
            </div>
          )}

          {phase === ConnectionAuthorizationPhase.confirm && flow.state ? (
            <ConfirmAccount state={flow.state} connection={connection} />
          ) : phase === ConnectionAuthorizationPhase.connected ? (
            <>
              <p className="flex items-center gap-2 text-success">
                <CheckCircle2 className="h-4 w-4" />
                {ts('{name} is connected.', { name: connection.name })}
              </p>
              {starters && !notification && (
                <StarterDAGs connection={connection} />
              )}
            </>
          ) : (
            <>
              {phase === ConnectionAuthorizationPhase.failed && (
                <div
                  role="alert"
                  className="rounded-md bg-destructive/10 p-2 text-destructive"
                >
                  {ts('Signing in failed: {reason}', {
                    reason: flow.state?.reason ?? '',
                  })}
                  {deviceCode && (
                    <DeviceCodeFailure reason={flow.state?.reason ?? ''} />
                  )}
                </div>
              )}
              {offerDCR && <AddAgainWithDCR name={connection.name} dcr={dcr} />}
              {unavailable && (
                <p className="rounded-md bg-warning/10 p-2">
                  {ts(
                    "This server has no public URL, so a web client can't receive the sign-in. Set public_url, or use an app with a desktop client."
                  )}
                </p>
              )}
              {isPaste && phase !== ConnectionAuthorizationPhase.waiting && (
                <p className="text-muted-foreground">
                  {ts(
                    'After you consent, the popup ends on a page that fails to load. Copy that page’s address from the popup and paste it here.'
                  )}
                </p>
              )}
              <div className="space-y-2">
                {redirectUri && (
                  <CopyableValue
                    label={ts('Redirect URI to register in the client')}
                    value={redirectUri}
                  />
                )}
                {/* Only Google asks a Workspace admin to trust the client. */}
                {clientId &&
                  connection.provider === ConnectionProviderName.google && (
                    <CopyableValue
                      label={ts(
                        'Client ID, which a Workspace admin may have to trust'
                      )}
                      value={clientId}
                    />
                  )}
              </div>
              {phase === ConnectionAuthorizationPhase.waiting &&
                flow.session &&
                (mode === ConnectionRedirectMode.device_code ? (
                  <WaitingForCode session={flow.session} />
                ) : (
                  <WaitingForConsent
                    authorizationUrl={flow.session.authorizationUrl}
                    expiresAt={flow.session.expiresAt}
                    popupBlocked={flow.popupBlocked}
                    shareable={mode === ConnectionRedirectMode.server_callback}
                  />
                ))}
              {isPaste && phase === ConnectionAuthorizationPhase.waiting && (
                <div className="space-y-1.5">
                  <Label htmlFor="connection-pasted-url">
                    {ts('Address the popup ended on')}
                  </Label>
                  <Input
                    id="connection-pasted-url"
                    value={pasted}
                    onChange={(event) => setPasted(event.target.value)}
                    placeholder="http://127.0.0.1:1/oauth/callback?code=…"
                    autoComplete="off"
                    className="h-8"
                  />
                </div>
              )}
            </>
          )}
        </div>

        <DialogFooter>
          <Button
            type="button"
            variant="ghost"
            disabled={confirming || dcr.busy}
            onClick={close}
          >
            {phase === ConnectionAuthorizationPhase.connected
              ? ts('Close')
              : ts('Cancel')}
          </Button>
          {phase === ConnectionAuthorizationPhase.confirm ? (
            <Button
              variant="primary"
              disabled={flow.busy}
              onClick={() => void confirm()}
            >
              {flow.busy && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Confirm account')}
            </Button>
          ) : isPaste && phase === ConnectionAuthorizationPhase.waiting ? (
            <Button
              variant="primary"
              disabled={flow.busy || pasted.trim() === ''}
              onClick={() => void flow.complete(pasted.trim())}
            >
              {flow.busy && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Continue')}
            </Button>
          ) : phase !== ConnectionAuthorizationPhase.connected &&
            phase !== ConnectionAuthorizationPhase.waiting &&
            !dcr.removed ? (
            <Button
              variant="primary"
              disabled={flow.busy || unavailable || dcr.busy}
              onClick={() => {
                setPasted('');
                void flow.start();
              }}
            >
              {flow.busy && <Loader2 className="h-4 w-4 animate-spin" />}
              {phase === ConnectionAuthorizationPhase.failed
                ? ts('Try again')
                : deviceCode
                  ? ts('Get a sign-in code')
                  : ts('Open sign-in')}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/**
 * Removes connection and adds it again with a DCR client, as the server's
 * reason advises after the authorization server refused this server's
 * Client ID Metadata Document. A connection's client never changes, so
 * this is the way through. onChanged runs once it is added again, or at
 * once when it is no longer the pending one on the refused client, such as
 * after another manager added it again and signed in.
 */
function useAddAgainWithDCR(connection: Connection, onChanged: () => void) {
  const { ts } = useI18n();
  const client = useClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Set once the delete went through and until the create does, so
  // another try only creates.
  const [removed, setRemoved] = useState(false);

  async function replace() {
    setBusy(true);
    setError(null);
    const failed = ts('Could not add the connection again.');
    const query = { workspace: connection.workspace, remoteNode: LOCAL_NODE };
    const params = { path: { name: connection.name }, query };
    try {
      if (!removed) {
        // The page's copy can be stale. The API has no precondition on the
        // delete, so this narrows the race to one round trip.
        const { data: latest } = await client.GET('/connections/{name}', {
          params,
        });
        if (
          latest?.status !== ConnectionStatus.pending ||
          latest.app !== connection.app
        ) {
          onChanged();
          return;
        }
        const { error: apiError } = await client.DELETE('/connections/{name}', {
          params,
        });
        if (apiError) throw new Error(apiError.message || failed);
        setRemoved(true);
      }
      const { error: apiError } = await client.POST('/connections', {
        params: { query },
        body: {
          name: connection.name,
          resource: connection.resource,
          client: CreateConnectionRequestClient.dcr,
          services: [],
          scopes: connection.scopes.length > 0 ? connection.scopes : undefined,
        },
      });
      if (apiError) throw new Error(apiError.message || failed);
      setRemoved(false);
      onChanged();
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      setBusy(false);
    }
  }

  return { busy, error, removed, replace };
}

/** The offer of useAddAgainWithDCR, with why its last try failed. */
function AddAgainWithDCR({
  name,
  dcr,
}: {
  name: string;
  dcr: ReturnType<typeof useAddAgainWithDCR>;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-2 rounded-md border border-border p-2">
      <p>
        {ts(
          'The authorization server refused this server’s Client ID Metadata Document. Add {name} again with a client that Dagu registers for it alone (DCR).',
          { name }
        )}
      </p>
      {dcr.error && (
        <p
          role="alert"
          className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
        >
          {dcr.removed
            ? ts('{name} was removed, but adding it again failed: {reason}', {
                name,
                reason: dcr.error,
              })
            : dcr.error}
        </p>
      )}
      <Button size="sm" disabled={dcr.busy} onClick={() => void dcr.replace()}>
        {dcr.busy && <Loader2 className="h-4 w-4 animate-spin" />}
        {ts('Add again with DCR')}
      </Button>
    </div>
  );
}

function WaitingForConsent({
  authorizationUrl,
  expiresAt,
  popupBlocked,
  shareable,
}: {
  authorizationUrl: string;
  expiresAt: string;
  popupBlocked: boolean;
  shareable: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-2 rounded-md border border-border p-2">
      <p className="flex items-center gap-2">
        <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
        {popupBlocked
          ? ts('The browser blocked the popup. Open the sign-in page instead.')
          : ts('Waiting for consent in the popup…')}
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <Button asChild size="sm" variant="outline">
          <a href={authorizationUrl} target="_blank" rel="noopener noreferrer">
            <ExternalLink className="h-3.5 w-3.5" />
            {ts('Open sign-in page')}
          </a>
        </Button>
        {shareable && (
          <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
            <CopyButton
              text={authorizationUrl}
              size="sm"
              label={ts('Copy sign-in link')}
            />
            {ts('Copy sign-in link')}
          </span>
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        {shareable
          ? ts(
              'The account’s owner may sign in from their own browser with the copied link. The session ends at {time}.',
              { time: dayjs(expiresAt).format('HH:mm') }
            )
          : ts('The session ends at {time}.', {
              time: dayjs(expiresAt).format('HH:mm'),
            })}
      </p>
    </div>
  );
}

/**
 * The user code of a device code session and where to enter it. The
 * server polls the provider, and the dialog reads the session until it
 * moves on.
 */
function WaitingForCode({
  session,
}: {
  session: ConnectStart;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-2 rounded-md border border-border p-2">
      <p className="flex items-center gap-2">
        <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
        {ts('Waiting for the code to be entered on any device…')}
      </p>
      <CopyableValue
        label={ts('Code to enter')}
        value={session.userCode ?? ''}
      />
      <CopyableValue
        label={ts('Where to enter the code')}
        value={session.verificationUri ?? session.authorizationUrl}
      />
      <Button asChild size="sm" variant="outline">
        <a
          href={session.authorizationUrl}
          target="_blank"
          rel="noopener noreferrer"
        >
          <ExternalLink className="h-3.5 w-3.5" />
          {ts('Open sign-in page')}
        </a>
      </Button>
      <p className="text-xs text-muted-foreground">
        {ts('The session ends at {time}.', {
          time: dayjs(session.expiresAt).format('HH:mm'),
        })}
      </p>
    </div>
  );
}

// The provider's error when the account's owner refuses (RFC 8628,
// section 3.5).
const ACCESS_DENIED = 'access_denied';

// The reasons of a device code session whose code ran out: the session's
// own expiry, and the provider's error.
const EXPIRED_REASONS = new Set([EXPIRED_REASON, 'expired_token']);

/** What the reason of a failed device code session means, when known. */
function DeviceCodeFailure({
  reason,
}: {
  reason: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  // A provider's reason reads "<error code>: <description>".
  const code = reason.split(':', 1)[0]?.trim() ?? '';
  if (code === ACCESS_DENIED) {
    return <p className="mt-1">{ts('The sign-in was denied.')}</p>;
  }
  if (EXPIRED_REASONS.has(code)) {
    return (
      <p className="mt-1">
        {ts(
          'The code expired before anyone entered it. Try again for a new code.'
        )}
      </p>
    );
  }
  return null;
}

function ConfirmAccount({
  state,
  connection,
}: {
  state: ConnectState;
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  const otherAccount =
    !!connection.account &&
    !!state.account &&
    connection.account.toLowerCase() !== state.account.toLowerCase();
  return (
    <div className="space-y-3">
      <div>
        <div className="text-xs font-medium text-muted-foreground">
          {ts('Signed in as')}
        </div>
        {/* An oauth2 server names the account only for the openid scope. */}
        <div className="font-medium">{state.account || ts('None')}</div>
      </div>
      {otherAccount && (
        <p className="rounded-md bg-warning/10 p-2">
          {ts(
            'This is not {account}, the account the connection holds now. Confirming replaces it.',
            { account: connection.account ?? '' }
          )}
        </p>
      )}
      {!!state.duplicates?.length && (
        <p className="rounded-md bg-warning/10 p-2">
          {ts(
            'Other connections in this workspace already hold this account through the same client: {names}.',
            { names: state.duplicates.join(', ') }
          )}
        </p>
      )}
      {state.refreshTokenExpiresAt && (
        <p className="rounded-md bg-warning/10 p-2">
          {ts('The sign-in ends {date}.', {
            date: dayjs(state.refreshTokenExpiresAt).format('MMM D, YYYY'),
          })}{' '}
          {state.refreshTokenFix}
        </p>
      )}
      {!!state.probes?.length && <ProbeResults probes={state.probes} />}
      {!!state.grantedScopes?.length && (
        <div className="space-y-1">
          <div className="text-xs font-medium text-muted-foreground">
            {ts('Granted scopes')}
          </div>
          <ScopeList scopes={state.grantedScopes} />
        </div>
      )}
    </div>
  );
}

/** Each service's check result. */
export function ProbeResults({
  probes,
}: {
  probes: ConnectionProbe[];
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <ul aria-label={ts('Service checks')} className="space-y-1">
      {probes.map((probe) => (
        <li key={probe.service} className="flex items-start gap-2">
          {probe.ok ? (
            <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-success" />
          ) : (
            <XCircle className="mt-0.5 h-4 w-4 shrink-0 text-destructive" />
          )}
          <span className="min-w-0">
            <span className="font-medium">{probe.service}</span>
            {probe.ok ? (
              <span className="text-muted-foreground"> · {ts('OK')}</span>
            ) : (
              <span className="block whitespace-normal break-words text-muted-foreground">
                {probe.error}
              </span>
            )}
          </span>
        </li>
      ))}
    </ul>
  );
}

export function ScopeList({ scopes }: { scopes: string[] }) {
  return (
    <div className="flex flex-wrap gap-1">
      {scopes.map((scope) => (
        <Badge
          key={scope}
          variant="outline"
          className="h-auto min-h-5 max-w-full whitespace-normal break-all font-mono"
        >
          {scope}
        </Badge>
      ))}
    </div>
  );
}
