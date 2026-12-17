// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionGrant, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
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
import { useCliProviders } from '@/hooks/useCliProviders';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { fetchWithTimeout } from '@/lib/requestTimeout';
import { Loader2 } from 'lucide-react';
import React, { useRef, useState } from 'react';
import { KeyField, PlainHttpWarning } from './ModelSteps';
import {
  CUSTOM_PRESET,
  MODEL_READ_TIMEOUT_MS,
  isPlainHttp,
  worksWith,
} from './model';
import { type Connection, LOCAL_NODE } from './shared';

type ModelCatalog = components['schemas']['ModelCatalog'];
type OAuthApp = components['schemas']['OAuthApp'];

const DATE_FORMAT = 'MMM D, YYYY HH:mm';

/** The fetch of a request that reads a model connection's models. */
export function modelReadFetch(request: Request): Promise<Response> {
  return fetchWithTimeout(request, undefined, MODEL_READ_TIMEOUT_MS);
}

/**
 * When a model connection's key was set, the name of the shared key it
 * uses, or that it holds none.
 */
export function KeyState({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  if (connection.grant === ConnectionGrant.none) {
    return <>{ts('No key')}</>;
  }
  if (connection.sharedKey) {
    return <>{ts('Shared key {name}', { name: connection.sharedKey })}</>;
  }
  return (
    <KeySetAt
      keySet={connection.keySet}
      keyUpdatedAt={connection.keyUpdatedAt}
    />
  );
}

/** When a key was set, or that none is. */
export function KeySetAt({
  keySet,
  keyUpdatedAt,
}: {
  keySet?: boolean;
  keyUpdatedAt?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  if (!keySet) return <>{ts('No key set')}</>;
  return keyUpdatedAt ? (
    <>
      {ts('Key set {time}', {
        time: dayjs(keyUpdatedAt).format(DATE_FORMAT),
      })}
    </>
  ) : (
    <>{ts('Key set')}</>
  );
}

/**
 * The catalog of a model connection that has a models URL, read when
 * enabled, and Reload, which reads the models now and answers with the
 * catalog it saved.
 */
export function useModelCatalog(
  connection: Connection,
  enabled: boolean
): {
  catalog: ModelCatalog | undefined;
  loadError: unknown;
  reloading: boolean;
  reload: () => Promise<string | null>;
  refresh: () => void;
} {
  const client = useClient();
  const { ts } = useI18n();
  const params = {
    path: { name: connection.name },
    query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
  };
  const { data, error, mutate } = useQuery(
    '/connections/{name}/models',
    whenEnabled(enabled, { params })
  );
  const [reloading, setReloading] = useState(false);

  /** Resolves to why the server could not read, or to null. */
  async function reload(): Promise<string | null> {
    const failed = ts('Could not read the models.');
    setReloading(true);
    try {
      const { data: catalog, error: apiError } = await client.POST(
        '/connections/{name}/models/reload',
        { params, fetch: modelReadFetch }
      );
      if (apiError || !catalog) return apiError?.message || failed;
      void mutate(catalog, { revalidate: false });
      return null;
    } catch (err) {
      return err instanceof Error && err.message ? err.message : failed;
    } finally {
      setReloading(false);
    }
  }

  return {
    catalog: data,
    loadError: error,
    reloading,
    reload,
    refresh: () => void mutate(),
  };
}

type CatalogStateProps = {
  /** Whether the connection has a models URL; undefined while unknown. */
  hasModels: boolean | undefined;
  catalog: ModelCatalog | undefined;
  loadError: unknown;
};

/**
 * The preset, key, protocols, and model list of a model connection, and
 * the consumers that can use it. No response holds the key or a base URL
 * past its origin, so neither shows. models is absent for a user who may
 * not read the model list.
 */
export function ModelSettings({
  connection,
  models,
}: {
  connection: Connection;
  models?: CatalogStateProps;
}): React.ReactElement {
  const { ts } = useI18n();
  const protocols = Object.entries(connection.protocols ?? {});
  const clis = useCliProviders();
  const consumers = worksWith(connection, clis ?? []);

  return (
    <section className="card-obsidian space-y-3 p-3 text-sm">
      <h2 className="text-sm font-semibold">{ts('Model API')}</h2>
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
        <dt className="text-muted-foreground">{ts('Preset')}</dt>
        <dd className="min-w-0 break-words">{connection.preset}</dd>
        <dt className="text-muted-foreground">{ts('Key')}</dt>
        <dd className="min-w-0 break-words">
          <KeyState connection={connection} />
        </dd>
        <dt className="text-muted-foreground">{ts('Protocols')}</dt>
        <dd className="min-w-0">
          <ul className="space-y-0.5">
            {protocols.map(([protocol, entry]) => (
              <li key={protocol} className="break-all">
                <code>{protocol}</code>
                <span className="text-muted-foreground">
                  {' · '}
                  {entry.origin}
                  {' · '}
                  {entry.auth}
                </span>
              </li>
            ))}
          </ul>
        </dd>
        {connection.preset === CUSTOM_PRESET && (
          <>
            <dt className="text-muted-foreground">{ts('Models URL')}</dt>
            <dd className="min-w-0 break-all">
              {connection.modelsUrl ? (
                <>
                  {connection.modelsUrl.origin}
                  <span className="text-muted-foreground">
                    {' · '}
                    {connection.modelsUrl.protocol}
                  </span>
                </>
              ) : (
                <span className="text-muted-foreground">{ts('None')}</span>
              )}
            </dd>
          </>
        )}
        <dt className="text-muted-foreground">{ts('Allowed models')}</dt>
        <dd className="min-w-0">
          {connection.allowedModels && connection.allowedModels.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {connection.allowedModels.map((model) => (
                <Badge
                  key={model}
                  variant="outline"
                  className="h-auto min-h-5 max-w-full whitespace-normal break-all font-mono"
                >
                  {model}
                </Badge>
              ))}
            </div>
          ) : (
            ts('Every model')
          )}
        </dd>
        <dt className="text-muted-foreground">{ts('Works with')}</dt>
        <dd className="min-w-0 break-words">
          {consumers.length > 0 ? (
            consumers.join(', ')
          ) : (
            <span className="text-muted-foreground">{ts('None')}</span>
          )}
        </dd>
        {models && (
          <>
            <dt className="text-muted-foreground">{ts('Models')}</dt>
            <dd className="min-w-0 break-words">
              <CatalogState {...models} />
            </dd>
          </>
        )}
      </dl>
    </section>
  );
}

/** The catalog's count, last good read, and last error. */
function CatalogState({
  hasModels,
  catalog,
  loadError,
}: CatalogStateProps): React.ReactElement | null {
  const { ts } = useI18n();
  if (hasModels === undefined) return null;
  if (!hasModels) {
    return (
      <span className="text-muted-foreground">
        {ts('No models URL, so Dagu reads no model list.')}
      </span>
    );
  }
  if (!catalog) {
    return (
      <span className="text-muted-foreground">
        {loadError ? ts('Could not read the model list.') : ts('Loading...')}
      </span>
    );
  }
  return (
    <div className="space-y-1">
      <p>
        {catalog.refreshedAt
          ? ts(
              catalog.models.length === 1
                ? '{count} model, read {time}'
                : '{count} models, read {time}',
              {
                count: catalog.models.length,
                time: dayjs(catalog.refreshedAt).format(DATE_FORMAT),
              }
            )
          : ts('Not read yet.')}
        {catalog.truncated && (
          <span className="text-muted-foreground">
            {' '}
            {ts('The provider lists more than Dagu keeps.')}
          </span>
        )}
      </p>
      {catalog.error && (
        <p role="status" className="rounded-md bg-warning/10 p-2 text-xs">
          {catalog.errorAt
            ? ts('The last read failed {time}. {error}', {
                time: dayjs(catalog.errorAt).format(DATE_FORMAT),
                error: catalog.error,
              })
            : catalog.error}
        </p>
      )}
    </div>
  );
}

/**
 * Asks for a new key and rotates the one that owner stores: a model
 * connection or a shared key. The key stays in its field, which each
 * request clears, and in no state.
 */
export function RotateKeyDialog({
  owner,
  open,
  onClose,
  onRotated,
}: {
  owner: Connection | OAuthApp;
  open: boolean;
  onClose: () => void;
  onRotated: () => void;
}): React.ReactElement {
  const client = useClient();
  const { ts } = useI18n();
  const keyRef = useRef<HTMLInputElement>(null);
  const [keyEntered, setKeyEntered] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The catalog read after a rotation sends the key to the models URL too.
  const plainHttp = [
    ...Object.values(owner.protocols ?? {}).map((entry) => entry.origin),
    owner.modelsUrl?.origin ?? '',
  ].some(isPlainHttp);

  function close() {
    if (saving) return;
    setError(null);
    setKeyEntered(false);
    onClose();
  }

  async function rotate() {
    const key = keyRef.current?.value ?? '';
    if (key.trim() === '') return;
    const failed = ts('Could not rotate the key.');
    setSaving(true);
    setError(null);
    let failure: string | null = null;
    try {
      // Only a shared key, an app, has an ID.
      const { error: apiError } =
        'id' in owner
          ? await client.PATCH('/oauth-apps/{appId}', {
              params: {
                path: { appId: owner.id },
                query: { remoteNode: LOCAL_NODE },
              },
              body: { key },
            })
          : await client.PATCH('/connections/{name}', {
              params: {
                path: { name: owner.name },
                query: { workspace: owner.workspace, remoteNode: LOCAL_NODE },
              },
              body: { key },
            });
      if (apiError) failure = apiError.message || failed;
    } catch (err) {
      failure = err instanceof Error && err.message ? err.message : failed;
    } finally {
      // A failed rotation asks for the key again rather than keep it.
      if (keyRef.current) keyRef.current.value = '';
      setKeyEntered(false);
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
    <Dialog open={open} onOpenChange={(isOpen) => !isOpen && close()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {ts('Rotate the key of {name}', { name: owner.name })}
          </DialogTitle>
          <DialogDescription>
            {ts(
              'The new key replaces the stored one, and the next request of each step sends it.'
            )}
          </DialogDescription>
        </DialogHeader>
        <form
          className="space-y-3 text-sm"
          onSubmit={(event) => {
            event.preventDefault();
            if (keyEntered && !saving) void rotate();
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
          <KeyField
            id="rotate-key"
            keyRef={keyRef}
            onKeyEntered={setKeyEntered}
          />
          {plainHttp && <PlainHttpWarning />}
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={close}>
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={!keyEntered || saving}
            >
              {saving && <Loader2 className="h-4 w-4 animate-spin" />}
              {ts('Rotate key')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
