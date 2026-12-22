// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { OAuthAppStatus, type components } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import ConfirmModal from '@/components/ui/confirm-dialog';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Label } from '@/components/ui/label';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import { KeyRound, Loader2, Share2, Trash2 } from 'lucide-react';
import React, { useContext, useState } from 'react';
import { KeySetAt, RotateKeyDialog } from './ModelSettings';
import { CUSTOM_PRESET, type ShareTarget, shareRequest } from './model';
import { GLOBAL_WORKSPACE, LOCAL_NODE } from './shared';

type OAuthApp = components['schemas']['OAuthApp'];

/**
 * Shares the shared key appId as target asks. Resolves to the namespaces
 * that got a connection, or rejects with why the server refused, such as
 * the namespaces that already hold a connection of the key's name.
 */
export function useShareKey(): (
  appId: string,
  target: ShareTarget
) => Promise<string[]> {
  const client = useClient();
  const { ts } = useI18n();
  return React.useCallback(
    async (appId, target) => {
      const body = shareRequest(target);
      if (!body) return [];
      const { data, error } = await client.POST('/oauth-apps/{appId}/shares', {
        params: { path: { appId }, query: { remoteNode: LOCAL_NODE } },
        body,
      });
      if (error || !data) {
        throw new Error(error?.message || ts('Could not share the key.'));
      }
      return data.namespaces;
    },
    [client, ts]
  );
}

/**
 * Whether Share can name owner. While namespaces are off, the connections
 * API takes no workspace with uppercase letters, since DAG workspace
 * labels are lowercased; a namespace name has no such rule.
 */
export function shareable(owner: string, namespacesEnabled: boolean): boolean {
  return namespacesEnabled || owner === owner.toLowerCase();
}

/**
 * target without what the owners in shared make invalid: those owners,
 * which hold a connection already, and all namespaces, which they refuse.
 */
function validTarget(target: ShareTarget, shared: string[]): ShareTarget {
  return {
    all: target.all && shared.length === 0,
    namespaces: target.namespaces.filter((owner) => !shared.includes(owner)),
  };
}

/**
 * Names an owner of connections as the picker and the share list show it:
 * a namespace by its display name and its unique name, a workspace by its
 * name.
 */
function useOwnerLabel(): (name: string) => string {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled, namespaces } = useNamespaces();
  return (name) => {
    if (!namespacesEnabled)
      return name === GLOBAL_WORKSPACE ? ts('Global') : name;
    const display = namespaces.find(
      (namespace) => namespace.name === name
    )?.displayName;
    // Two namespaces may share a display name, never a name.
    return display && display !== name ? `${display} (${name})` : name;
  };
}

/**
 * Picks where Share attaches a shared key: namespaces, or all of them, or
 * workspaces while namespaces are off. The owners in shared already have a
 * connection on the key, so they show picked and cannot change, and all
 * namespaces, which would conflict with them, cannot be picked.
 */
export function SharePicker({
  target,
  onTarget,
  shared = [],
  disabled = false,
}: {
  target: ShareTarget;
  onTarget: (target: ShareTarget) => void;
  shared?: string[];
  /** Set while a request sends the target, which must not change. */
  disabled?: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const { enabled: namespacesEnabled, namespaces } = useNamespaces();
  const appBarContext = useContext(AppBarContext);
  const label = useOwnerLabel();
  const owners = namespacesEnabled
    ? namespaces.map((namespace) => namespace.name)
    : [
        GLOBAL_WORKSPACE,
        ...(appBarContext.workspaces ?? []).map((workspace) => workspace.name),
      ];
  const unshareable = owners.some(
    (owner) => !shareable(owner, namespacesEnabled)
  );

  function toggle(owner: string, picked: boolean) {
    const rest = target.namespaces.filter((name) => name !== owner);
    onTarget({ ...target, namespaces: picked ? [...rest, owner] : rest });
  }

  return (
    <fieldset className="space-y-1.5" disabled={disabled}>
      <legend className="mb-1 font-medium">{ts('Share with')}</legend>
      {/* All namespaces includes those created later, which workspaces lack. */}
      {namespacesEnabled && (
        <div className="space-y-0.5">
          <div className="flex items-center gap-2">
            <Checkbox
              id="share-all"
              checked={target.all}
              disabled={disabled || shared.length > 0}
              onCheckedChange={(checked) =>
                onTarget({ ...target, all: checked === true })
              }
            />
            <Label htmlFor="share-all">
              {ts('All namespaces, and each namespace created later')}
            </Label>
          </div>
          {shared.length > 0 && (
            <p className="text-xs text-muted-foreground">
              {ts(
                'A namespace already has a connection on this key, so Share picks namespaces one by one.'
              )}
            </p>
          )}
        </div>
      )}
      <div className="grid gap-1 sm:grid-cols-2">
        {owners.map((owner) => {
          const already = shared.includes(owner);
          // Apart from share-all, since a namespace may be named all.
          const id = `share-owner-${owner}`;
          return (
            <div key={owner} className="flex items-center gap-2">
              <Checkbox
                id={id}
                checked={
                  already || target.all || target.namespaces.includes(owner)
                }
                disabled={
                  disabled ||
                  already ||
                  target.all ||
                  !shareable(owner, namespacesEnabled)
                }
                onCheckedChange={(checked) => toggle(owner, checked === true)}
              />
              <Label htmlFor={id} className="break-all">
                {label(owner)}
              </Label>
            </div>
          );
        })}
      </div>
      {unshareable && (
        <p className="text-xs text-muted-foreground">
          {ts(
            'A workspace with uppercase letters cannot hold connections, since DAG workspace labels are lowercased.'
          )}
        </p>
      )}
      <p className="text-xs text-muted-foreground">
        {namespacesEnabled
          ? ts(
              'Each namespace gets a connection of the key’s name. A namespace that has a connection of that name refuses the share.'
            )
          : ts(
              'Each workspace gets a connection of the key’s name. A workspace that has a connection of that name refuses the share.'
            )}
      </p>
    </fieldset>
  );
}

/** The status of a shared key: Key rejected after a 401 to it. */
function SharedKeyStatus({ app }: { app: OAuthApp }): React.ReactElement {
  const { ts } = useI18n();
  return app.status === OAuthAppStatus.invalid ? (
    <Badge variant="warning">{ts('Key rejected')}</Badge>
  ) : (
    <Badge variant="success">{ts('OK')}</Badge>
  );
}

/** The origins of a shared key's base URLs, in one line. */
function origins(app: OAuthApp): string {
  return [
    ...new Set(Object.values(app.protocols ?? {}).map((entry) => entry.origin)),
  ].join(', ');
}

/**
 * Lists the shared keys of the server for an admin, each of which opens
 * its dialog, or why the list could not be read. Nothing shows while
 * there are none.
 */
export function SharedKeyList({
  apps,
  loadError,
  onRetry,
  onChanged,
}: {
  apps: OAuthApp[];
  loadError?: unknown;
  onRetry: () => void;
  onChanged: () => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const [openId, setOpenId] = useState<string | null>(null);
  const open = apps.find((app) => app.id === openId);
  if (apps.length === 0 && !loadError) return null;

  return (
    <section className="card-obsidian max-h-[40%] shrink-0 space-y-2 overflow-auto p-3">
      <div>
        <h2 className="text-sm font-semibold">{ts('Shared keys')}</h2>
        <p className="text-xs text-muted-foreground">
          {ts(
            'Model API keys of this server that an admin shares. Only admins see them.'
          )}
        </p>
      </div>
      {loadError ? (
        <InlineLoadError error={loadError} onRetry={onRetry} />
      ) : (
        <Table className="text-xs">
          <TableHeader>
            <TableRow>
              <TableHead className="w-[260px]">{ts('Name')}</TableHead>
              <TableHead className="w-[180px]">{ts('Preset')}</TableHead>
              <TableHead>{ts('Key')}</TableHead>
              <TableHead className="w-[140px]">{ts('Status')}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {apps.map((app) => (
              <TableRow key={app.id}>
                <TableCell>
                  <button
                    type="button"
                    className="font-medium text-primary hover:underline"
                    onClick={() => setOpenId(app.id)}
                  >
                    {app.name}
                  </button>
                </TableCell>
                <TableCell className="whitespace-normal break-words">
                  {app.preset}
                  <span className="text-muted-foreground">
                    {' · '}
                    {origins(app)}
                  </span>
                </TableCell>
                <TableCell>
                  <KeySetAt
                    keySet={app.keySet}
                    keyUpdatedAt={app.keyUpdatedAt}
                  />
                </TableCell>
                <TableCell>
                  <SharedKeyStatus app={app} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {open && (
        <SharedKeyDialog
          app={open}
          onClose={() => setOpenId(null)}
          onChanged={onChanged}
        />
      )}
    </section>
  );
}

/**
 * A shared key: its preset, origins, when its key was set, and where it is
 * shared, with Share, Rotate key, and Delete, which a key in use refuses.
 */
function SharedKeyDialog({
  app,
  onClose,
  onChanged,
}: {
  app: OAuthApp;
  onClose: () => void;
  onChanged: () => void;
}): React.ReactElement {
  const client = useClient();
  const { ts } = useI18n();
  const shareKey = useShareKey();
  const label = useOwnerLabel();
  const { enabled: namespacesEnabled } = useNamespaces();
  const params = { path: { appId: app.id }, query: { remoteNode: LOCAL_NODE } };
  const {
    data: shares,
    error: sharesError,
    mutate: reloadShares,
  } = useQuery('/oauth-apps/{appId}/shares', { params });
  const [picked, setTarget] = useState<ShareTarget | null>(null);
  // A refresh of the shares may make part of the pick invalid.
  const target =
    picked && shares ? validTarget(picked, shares.namespaces) : null;
  const [busy, setBusy] = useState(false);
  const [rotating, setRotating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function share() {
    if (!target) return;
    setBusy(true);
    setError(null);
    try {
      const created = await shareKey(app.id, target);
      // The answer names the new recipients before the refresh does, so
      // Share never offers a pick that they make invalid.
      const known = shares?.namespaces ?? [];
      const namespaces = [
        ...known,
        ...created.filter((owner) => !known.includes(owner)),
      ].sort();
      void reloadShares({
        all: (shares?.all ?? false) || target.all,
        namespaces,
        projects: namespaces,
      });
      setTarget(null);
      onChanged();
    } catch (err) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : ts('Could not share the key.')
      );
    } finally {
      setBusy(false);
    }
  }

  async function remove() {
    setDeleting(false);
    setBusy(true);
    setError(null);
    const failed = ts('Could not delete the shared key.');
    try {
      const { error: apiError } = await client.DELETE('/oauth-apps/{appId}', {
        params,
      });
      if (apiError) throw new Error(apiError.message || failed);
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : failed);
      setBusy(false);
      return;
    }
    setBusy(false);
    onClose();
    onChanged();
  }

  return (
    <Dialog open onOpenChange={(isOpen) => !isOpen && !busy && onClose()}>
      <DialogContent className="max-h-[90dvh] grid-rows-[auto_minmax(0,1fr)_auto] sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{app.name}</DialogTitle>
          <DialogDescription>
            {ts(
              'Every connection of this name that Share created uses this key.'
            )}
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 space-y-3 overflow-y-auto text-sm">
          {error && (
            <p
              role="alert"
              className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
            >
              {error}
            </p>
          )}
          <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
            <dt className="text-muted-foreground">{ts('Preset')}</dt>
            <dd className="min-w-0 break-words">{app.preset}</dd>
            <dt className="text-muted-foreground">{ts('Key')}</dt>
            <dd className="min-w-0 break-words">
              <KeySetAt keySet={app.keySet} keyUpdatedAt={app.keyUpdatedAt} />
            </dd>
            <dt className="text-muted-foreground">{ts('Status')}</dt>
            <dd>
              <SharedKeyStatus app={app} />
            </dd>
            <dt className="text-muted-foreground">{ts('Protocols')}</dt>
            <dd className="min-w-0">
              <ul className="space-y-0.5">
                {Object.entries(app.protocols ?? {}).map(
                  ([protocol, entry]) => (
                    <li key={protocol} className="break-all">
                      <code>{protocol}</code>
                      <span className="text-muted-foreground">
                        {' · '}
                        {entry.origin}
                        {' · '}
                        {entry.auth}
                      </span>
                    </li>
                  )
                )}
              </ul>
            </dd>
            {app.preset === CUSTOM_PRESET && (
              <>
                <dt className="text-muted-foreground">{ts('Models URL')}</dt>
                <dd className="min-w-0 break-all">
                  {app.modelsUrl ? (
                    <>
                      {app.modelsUrl.origin}
                      <span className="text-muted-foreground">
                        {' · '}
                        {app.modelsUrl.protocol}
                      </span>
                    </>
                  ) : (
                    <span className="text-muted-foreground">{ts('None')}</span>
                  )}
                </dd>
              </>
            )}
            <dt className="text-muted-foreground">{ts('Shared with')}</dt>
            <dd className="min-w-0 break-words">
              {!shares ? (
                <span className="text-muted-foreground">
                  {sharesError
                    ? ts('Could not read where the key is shared.')
                    : ts('Loading...')}
                </span>
              ) : (
                <>
                  {shares.namespaces.length > 0 ? (
                    // One item each, since a display name may hold a comma.
                    <ul className="space-y-0.5">
                      {shares.namespaces.map((owner) => (
                        <li key={owner}>{label(owner)}</li>
                      ))}
                    </ul>
                  ) : (
                    <p className="text-muted-foreground">
                      {ts('Not shared yet.')}
                    </p>
                  )}
                  {/* The removed connection of a namespace stays removed, so
                      the list above, not this flag, names the recipients. */}
                  {shares.all && <p>{ts('Each namespace created later')}</p>}
                </>
              )}
            </dd>
          </dl>
          {target && shares && (
            <SharePicker
              target={target}
              onTarget={setTarget}
              shared={shares.namespaces}
              disabled={busy}
            />
          )}
        </div>
        <DialogFooter className="flex-wrap gap-2">
          <Button
            type="button"
            variant="ghost"
            disabled={busy}
            onClick={() => setDeleting(true)}
          >
            <Trash2 className="h-4 w-4" />
            {ts('Delete')}
          </Button>
          <Button
            type="button"
            disabled={busy}
            onClick={() => setRotating(true)}
          >
            <KeyRound className="h-4 w-4" />
            {ts('Rotate key')}
          </Button>
          {target ? (
            <Button
              type="button"
              variant="primary"
              disabled={busy || !shareRequest(target)}
              onClick={() => void share()}
            >
              {busy && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Share')}
            </Button>
          ) : (
            // A key shared with all namespaces still shares again with a
            // namespace whose connection was removed.
            <Button
              type="button"
              variant="primary"
              disabled={busy || !shares}
              onClick={() => setTarget({ all: false, namespaces: [] })}
            >
              <Share2 className="h-4 w-4" />
              {ts('Share')}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
      <RotateKeyDialog
        owner={app}
        open={rotating}
        onClose={() => setRotating(false)}
        onRotated={onChanged}
      />
      <ConfirmModal
        title={ts('Delete shared key')}
        buttonText={ts('Delete')}
        visible={deleting}
        dismissModal={() => setDeleting(false)}
        onSubmit={() => void remove()}
        initialFocus="cancel"
      >
        <p className="text-sm text-muted-foreground">
          {namespacesEnabled
            ? ts(
                'Delete {name}? Dagu refuses while a namespace has a connection on it; remove those connections first.',
                { name: app.name }
              )
            : ts(
                'Delete {name}? Dagu refuses while a workspace has a connection on it; remove those connections first.',
                { name: app.name }
              )}
        </p>
      </ConfirmModal>
    </Dialog>
  );
}
