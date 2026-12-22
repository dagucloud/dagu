// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionAccess,
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
  type components,
} from '@/api/v1/schema';
import {
  LoadErrorState,
  NotFoundState,
  PageLoading,
} from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useNamespaceLabel, useNamespaces } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { isIdentityProvider } from '@/features/identities/settings';
import { useRefreshIdentitySetups } from '@/features/identities/useIdentitySetup';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import {
  KeyRound,
  ListRestart,
  Loader2,
  PlugZap,
  RefreshCw,
  Trash2,
} from 'lucide-react';
import React, { useContext, useEffect, useState } from 'react';
import {
  useLocation,
  useNavigate,
  useParams,
  useSearchParams,
} from 'react-router-dom';
import { ConnectDialog, ProbeResults, ScopeList } from './ConnectDialog';
import { ConnectionTools } from './ConnectionTools';
import { IdentitySettings } from './IdentitySettings';
import { IdentityTestResult } from './IdentityTestResult';
import { MCPSettings } from './MCPSettings';
import {
  ModelSettings,
  RotateKeyDialog,
  modelReadFetch,
  useModelCatalog,
} from './ModelSettings';
import { identityTestFetch } from './identity';
import { hasModelsUrl } from './model';
import { OAuth2Settings } from './OAuth2Settings';
import { RotateCredentialsDialog, StaticSettings } from './StaticMCP';
import {
  type Connection,
  type ConnectionPageState,
  ConnectionStatusBadge,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
  RemoteNodeNotice,
  SignInEnds,
  connectRoute,
  connectionsPath,
  useConnectionAccess,
  useConnectionWorkspace,
  useFetchToken,
} from './shared';

type ConnectionProbe = components['schemas']['ConnectionProbe'];
type IdentityTest = components['schemas']['ConnectionIdentityTest'];

/**
 * Shows one connection: its status and why, its account, services, and
 * granted scopes, and the tools of its MCP services. Managers reconnect and
 * remove it; developers test it.
 */
export default function ConnectionPage(): React.ReactElement {
  const appBarContext = useContext(AppBarContext);
  const { t } = useI18n();
  const remote =
    !!appBarContext.selectedRemoteNode &&
    appBarContext.selectedRemoteNode !== LOCAL_NODE;

  useEffect(() => {
    appBarContext.setTitle(t('navigation.connections'));
  }, [appBarContext, t]);

  if (remote) return <RemoteNodeNotice />;
  return <ConnectionDetails />;
}

function ConnectionDetails(): React.ReactElement {
  const { name = '' } = useParams();
  const [searchParams] = useSearchParams();
  const { enabled: namespacesEnabled } = useNamespaces();
  const workspace = useConnectionWorkspace(searchParams.get('workspace'));
  const { ts } = useI18n();
  const { data, error, isLoading, mutate } = useQuery('/connections/{name}', {
    params: {
      path: { name },
      query: { workspace, remoteNode: LOCAL_NODE },
    },
  });

  if (isLoading) return <PageLoading />;
  if (error && !data) {
    if (isNotFoundQueryError(error)) {
      return (
        <NotFoundState
          title={ts('Connection not found')}
          description={
            namespacesEnabled
              ? ts('No connection {name} in this namespace.', { name })
              : ts('No connection {name} in workspace {workspace}.', {
                  name,
                  workspace,
                })
          }
          action={{
            to: connectionsPath(workspace),
            label: ts('Back to connections'),
          }}
        />
      );
    }
    return (
      <LoadErrorState
        title={ts("Couldn't load the connection.")}
        error={error}
        onRetry={() => void mutate()}
      />
    );
  }
  if (!data) return <PageLoading />;
  return (
    <ConnectionView
      // Another connection's page starts afresh, so no dialog, field, or
      // result of the last one carries over.
      key={`${data.workspace}/${data.name}`}
      connection={data}
      onChanged={() => void mutate()}
      // A failed read keeps the last data, so a removed connection is
      // dropped from the cache rather than read again.
      onGone={() => void mutate(undefined, { revalidate: false })}
    />
  );
}

function ConnectionView({
  connection,
  onChanged,
  onGone,
}: {
  connection: Connection;
  onChanged: () => void;
  onGone: () => void;
}): React.ReactElement {
  const client = useClient();
  const navigate = useNavigate();
  const { ts } = useI18n();
  const { canTest, canManage } = useConnectionAccess(connection.workspace);
  const { enabled: namespacesEnabled } = useNamespaces();
  const namespaceLabel = useNamespaceLabel();
  const location = useLocation();
  // The wizard opens a new connection's page to sign in at once.
  const [connecting, setConnecting] = useState(
    () => (location.state as ConnectionPageState | null)?.connect === true
  );
  useEffect(() => {
    if ((location.state as ConnectionPageState | null)?.connect) {
      // A reload of the page does not start signing in again.
      navigate(`${location.pathname}${location.search}`, {
        replace: true,
        state: null,
      });
    }
  }, [location, navigate]);
  const [removing, setRemoving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [fetching, setFetching] = useState(false);
  const [probes, setProbes] = useState<ConnectionProbe[] | null>(null);
  const [identityTest, setIdentityTest] = useState<IdentityTest | null>(null);
  const refreshSetups = useRefreshIdentitySetups();
  const [actionError, setActionError] = useState<string | null>(null);
  // Advances on each confirmed reconnect, which may sign in another account,
  // so the tools panel lists that account's tools.
  const [reconnects, setReconnects] = useState(0);
  const params = {
    path: { name: connection.name },
    query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
  };
  const connected = connection.status === ConnectionStatus.connected;
  const route = connectRoute(connection);
  const fetchToken = useFetchToken();
  const isModel = connection.provider === ConnectionProviderName.model;
  const isStatic = connection.grant === ConnectionGrant.static;
  const isIdentity = isIdentityProvider(connection.provider);
  // The presets tell whether a model connection has a models URL, which
  // Reload and Test read.
  const { data: providers } = useQuery(
    '/connection-providers',
    whenEnabled(isModel, { params: { query: { remoteNode: LOCAL_NODE } } })
  );
  const hasModels = isModel
    ? hasModelsUrl(
        connection,
        providers?.providers.find(
          (provider) => provider.name === ConnectionProviderName.model
        )?.modelPresets
      )
    : false;
  const models = useModelCatalog(connection, canTest && hasModels === true);
  const [rotating, setRotating] = useState(false);
  const [rotatingCredentials, setRotatingCredentials] = useState(false);
  // A model connection's test reads its models, which tells why a rejected
  // key fails, so it needs a models URL, not connected. A static
  // connection's test lists its tools, which connects a pending one, while
  // one whose credential was rejected needs a rotation.
  const testable = isModel
    ? hasModels
    : isStatic
      ? connected || connection.status === ConnectionStatus.pending
      : connected;

  async function reload() {
    setActionError(null);
    const failed = await models.reload();
    if (failed) setActionError(failed);
  }

  async function reconnectWithToken() {
    setFetching(true);
    setActionError(null);
    const failed = await fetchToken(connection);
    setFetching(false);
    if (failed) setActionError(failed);
    else onChanged();
  }

  async function test() {
    setTesting(true);
    setActionError(null);
    setProbes(null);
    try {
      const { data, error } = await client.POST('/connections/{name}/test', {
        params,
        // A model connection's test reads its models, and an identity
        // connection's trades a token, which can outlast the default timeout.
        ...(isModel
          ? { fetch: modelReadFetch }
          : isIdentity
            ? { fetch: identityTestFetch }
            : {}),
      });
      if (error || !data) {
        throw new Error(error?.message || ts('The test failed.'));
      }
      // A model connection's one result is its read of the models, which
      // also saved the catalog; a static connection's is its listing of
      // the tools, which may change its status; an identity connection's is
      // its trade with the provider.
      const unnamed = isModel
        ? ts('Models')
        : isIdentity
          ? PROVIDER_LABELS[connection.provider]
          : ts('MCP server');
      setProbes(
        data.services.map((probe) => ({
          ...probe,
          service: probe.service || unnamed,
        }))
      );
      setIdentityTest(data.identity ?? null);
      if (isModel) models.refresh();
    } catch (err) {
      setActionError(
        err instanceof Error ? err.message : ts('The test failed.')
      );
    } finally {
      setTesting(false);
      // A static connection's test may change its status, also when it
      // fails, as after a rejected credential.
      if (isStatic) {
        setReconnects((count) => count + 1);
        onChanged();
      }
      // The first token of a server pins its issuer.
      if (isIdentity) {
        onChanged();
        refreshSetups();
      }
    }
  }

  async function remove() {
    setActionError(null);
    const failed = ts('Could not remove the connection.');
    try {
      const { error } = await client.DELETE('/connections/{name}', { params });
      if (error) throw new Error(error.message || failed);
    } catch (err) {
      setRemoving(false);
      setActionError(
        err instanceof Error && err.message ? err.message : failed
      );
      return;
    }
    navigate(connectionsPath(connection.workspace));
  }

  return (
    <div className="flex h-full min-h-0 flex-col gap-4 overflow-auto [&>*]:shrink-0">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2">
          <Title className="truncate">{connection.name}</Title>
          <ConnectionStatusBadge
            status={connection.status}
            provider={connection.provider}
            grant={connection.grant}
          />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {canManage && route && (
            <Button
              size="sm"
              variant="primary"
              disabled={fetching}
              onClick={() =>
                route === 'token'
                  ? void reconnectWithToken()
                  : setConnecting(true)
              }
            >
              {fetching ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <PlugZap className="h-4 w-4" />
              )}
              {connection.status === ConnectionStatus.pending
                ? ts('Connect')
                : ts('Reconnect')}
            </Button>
          )}
          {/* A shared key's admin rotates it, not its connections. */}
          {canManage &&
            isModel &&
            connection.grant === ConnectionGrant.api_key &&
            !connection.sharedKey && (
              <Button
                size="sm"
                variant={connected ? 'default' : 'primary'}
                onClick={() => setRotating(true)}
              >
                <KeyRound className="h-4 w-4" />
                {ts('Rotate key')}
              </Button>
            )}
          {canManage && isStatic && (
            <Button
              size="sm"
              variant={connected ? 'default' : 'primary'}
              onClick={() => setRotatingCredentials(true)}
            >
              <KeyRound className="h-4 w-4" />
              {ts('Rotate credentials')}
            </Button>
          )}
          {canTest && hasModels && (
            <Button
              size="sm"
              disabled={models.reloading}
              onClick={() => void reload()}
            >
              {models.reloading ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <ListRestart className="h-4 w-4" />
              )}
              {ts('Reload')}
            </Button>
          )}
          {canTest && testable && (
            <Button size="sm" disabled={testing} onClick={() => void test()}>
              {testing ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <RefreshCw className="h-4 w-4" />
              )}
              {ts('Test')}
            </Button>
          )}
          {canManage && (
            <Button size="sm" onClick={() => setRemoving(true)}>
              <Trash2 className="h-4 w-4" />
              {ts('Remove')}
            </Button>
          )}
        </div>
      </div>

      {connection.statusReason && (
        <p
          role="status"
          className="whitespace-normal break-words rounded-md bg-warning/10 p-3 text-sm"
        >
          {connection.statusReason}
        </p>
      )}
      {actionError && (
        <p
          role="alert"
          className="rounded-md bg-destructive/10 p-3 text-sm text-destructive"
        >
          {actionError}
        </p>
      )}
      {probes && (
        <section className="card-obsidian p-3 text-sm">
          <h2 className="mb-2 text-sm font-semibold">{ts('Test results')}</h2>
          {identityTest && probes[0] ? (
            <IdentityTestResult
              provider={connection.provider}
              probe={probes[0]}
              test={identityTest}
            />
          ) : (
            <ProbeResults probes={probes} />
          )}
        </section>
      )}

      <section className="card-obsidian p-3">
        <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
          <Detail label={ts('Provider')}>
            {PROVIDER_LABELS[connection.provider]}
          </Detail>
          {!isIdentity && (
            <Detail label={ts('Account')}>
              {connection.account || (
                <span className="text-muted-foreground">{ts('None')}</span>
              )}
            </Detail>
          )}
          {namespacesEnabled ? (
            <Detail label={ts('Namespace')}>{namespaceLabel}</Detail>
          ) : (
            <Detail label={ts('Workspace')}>
              {connection.workspace === GLOBAL_WORKSPACE
                ? ts('Global')
                : connection.workspace}
            </Detail>
          )}
          {connection.refreshedAt && (
            <Detail label={ts('Last refreshed')}>
              {dayjs(connection.refreshedAt).format('MMM D, YYYY HH:mm')}
            </Detail>
          )}
          {connection.refreshTokenExpiresAt && (
            <Detail label={ts('Sign-in ends')}>
              {dayjs(connection.refreshTokenExpiresAt).format(
                'MMM D, YYYY HH:mm'
              )}{' '}
              {/* As on the list, only a connected sign-in counts down. */}
              {connected && (
                <SignInEnds expiresAt={connection.refreshTokenExpiresAt} bare />
              )}
            </Detail>
          )}
        </dl>
      </section>

      {connection.provider === ConnectionProviderName.oauth2 ? (
        // Remounted on each confirmed reconnect, which asks for the stored
        // scopes, so no earlier reconnect notice stays.
        <OAuth2Settings
          key={reconnects}
          connection={connection}
          onChanged={onChanged}
        />
      ) : isIdentity ? (
        <IdentitySettings connection={connection} />
      ) : isStatic ? (
        <StaticSettings connection={connection} />
      ) : connection.provider === ConnectionProviderName.mcp ? (
        <MCPSettings connection={connection} />
      ) : isModel ? (
        <ModelSettings
          connection={connection}
          models={
            canTest
              ? {
                  hasModels,
                  catalog: models.catalog,
                  loadError: models.loadError,
                }
              : undefined
          }
        />
      ) : (
        <section className="card-obsidian p-3 text-sm">
          <h2 className="mb-2 text-sm font-semibold">{ts('Services')}</h2>
          <ul className="space-y-1.5">
            {connection.services.map((service) => (
              <li key={service.name}>
                <span className="font-medium">{service.name}</span>
                <span className="text-muted-foreground">
                  {' · '}
                  {service.access === ConnectionAccess.write
                    ? ts('Read and write')
                    : ts('Read')}
                </span>
                {service.missingScopes.length > 0 && (
                  <div className="mt-1 space-y-1 rounded-md bg-warning/10 p-2">
                    <p>
                      {ts(
                        'Not granted. Reconnect to ask for the missing scopes:'
                      )}
                    </p>
                    <ScopeList scopes={service.missingScopes} />
                  </div>
                )}
              </li>
            ))}
          </ul>
          {connection.grantedScopes.length > 0 && (
            <div className="mt-3 space-y-1">
              <h3 className="text-xs font-medium text-muted-foreground">
                {ts('Granted scopes')}
              </h3>
              <ScopeList scopes={connection.grantedScopes} />
            </div>
          )}
        </section>
      )}

      {canTest && connected && !isModel && !isIdentity && (
        <section className="card-obsidian p-3">
          <h2 className="mb-2 text-sm font-semibold">{ts('Tools')}</h2>
          <ConnectionTools
            key={reconnects}
            name={connection.name}
            workspace={connection.workspace}
          />
        </section>
      )}

      {canManage && route === 'sign-in' && (
        <ConnectDialog
          connection={connection}
          open={connecting}
          onClose={() => setConnecting(false)}
          onConnected={() => {
            setReconnects((count) => count + 1);
            onChanged();
          }}
          onReplaced={onChanged}
          onRemoved={() => {
            onGone();
            navigate(connectionsPath(connection.workspace));
          }}
        />
      )}

      {canManage && isModel && (
        <RotateKeyDialog
          owner={connection}
          open={rotating}
          onClose={() => setRotating(false)}
          onRotated={() => {
            onChanged();
            if (hasModels) models.refresh();
          }}
        />
      )}

      {canManage && isStatic && rotatingCredentials && (
        <RotateCredentialsDialog
          connection={connection}
          onClose={() => setRotatingCredentials(false)}
          onSettled={() => {
            // A rotation that wrote the values changed the status, also
            // when its answer is an error.
            setReconnects((count) => count + 1);
            onChanged();
          }}
        />
      )}

      <ConfirmModal
        title={ts('Remove connection')}
        buttonText={ts('Remove')}
        visible={removing}
        dismissModal={() => setRemoving(false)}
        onSubmit={() => void remove()}
        initialFocus="cancel"
      >
        <div className="space-y-2 text-sm text-muted-foreground">
          {connection.sharedKey ? (
            <p>
              {ts(
                'Remove {name}? DAGs that name it fail when they start. The shared key {key} and its other connections stay.',
                { name: connection.name, key: connection.sharedKey }
              )}
            </p>
          ) : isModel ? (
            <p>
              {ts(
                'Remove {name}? Its key and model list are deleted, and DAGs that name it fail when they start.',
                { name: connection.name }
              )}
            </p>
          ) : isIdentity ? (
            <p>
              {ts(
                'Remove {name}? DAGs that name it fail when they start. The provider keeps trusting this server until you remove the trust there.',
                { name: connection.name }
              )}
            </p>
          ) : isStatic ? (
            <p>
              {ts(
                'Remove {name}? Its credential and tool list are deleted, and DAGs that name it fail when they start.',
                { name: connection.name }
              )}
            </p>
          ) : (
            <>
              <p>
                {ts(
                  'Remove {name}? Its tokens and tool lists are deleted, and DAGs that name it fail when they start.',
                  { name: connection.name }
                )}
              </p>
              <p>
                {connection.provider === ConnectionProviderName.google
                  ? ts(
                      'Dagu also revokes its sign-in at Google, so connections on other servers that use a client of the same Google Cloud project may lose access.'
                    )
                  : ts(
                      'Dagu also revokes its sign-in at the provider, so connections on other servers that use the same client may lose access.'
                    )}
              </p>
            </>
          )}
        </div>
      </ConfirmModal>
    </div>
  );
}

function Detail({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0 whitespace-normal break-words">{children}</dd>
    </>
  );
}
