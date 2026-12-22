// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionRedirectMode,
  ConnectionStatus,
  OAuthClientType,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { EmptyState } from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { CopyButton } from '@/components/ui/copy-button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useAuth } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import {
  useNamespaceRole,
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { namespaceLink } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import { WorkspaceKind, sanitizeWorkspaceSelection } from '@/lib/workspace';
import type { WorkspaceSelection } from '@/lib/workspace';
import {
  effectiveWorkspaceRole,
  normalizeAccess,
  roleAtLeast,
} from '@/lib/workspaceAccess';
import { Plug } from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';

export type Connection = components['schemas']['Connection'];
type ConnectionRedirect = components['schemas']['ConnectionRedirect'];

/** The router state that asks the connection page to start signing in. */
export type ConnectionPageState = { connect?: boolean };

/** The workspace value that names the connections of DAGs without one. */
export const GLOBAL_WORKSPACE = 'global';

/** The connections API serves only the server the browser talks to. */
export const LOCAL_NODE = 'local';

/**
 * How long before a refresh token's reported expiry the sign-in shows a
 * warning, the boundary included. The server's refreshTokenExpiryWarning
 * (internal/service/frontend/api/v1/connection_attention.go) counts the
 * same span for the navigation badge.
 */
const SIGN_IN_WARNING_MS = 2 * 24 * 60 * 60_000;

export const PROVIDER_LABELS: Record<ConnectionProviderName, string> = {
  [ConnectionProviderName.google]: 'Google Workspace',
  [ConnectionProviderName.oauth2]: 'OAuth2',
  [ConnectionProviderName.mcp]: 'MCP server',
  [ConnectionProviderName.model]: 'Model API',
  [ConnectionProviderName.github]: 'GitHub',
  [ConnectionProviderName.aws]: 'AWS',
  [ConnectionProviderName.gcp]: 'Google Cloud',
  [ConnectionProviderName.azure]: 'Microsoft Entra ID',
  [ConnectionProviderName.vault]: 'HashiCorp Vault',
  [ConnectionProviderName.oidc]: 'OpenID Connect',
};

const STATUS_BADGES: Record<
  ConnectionStatus,
  { label: string; variant: 'success' | 'warning' | 'error' | 'default' }
> = {
  [ConnectionStatus.connected]: { label: 'Connected', variant: 'success' },
  [ConnectionStatus.pending]: { label: 'Not connected', variant: 'default' },
  [ConnectionStatus.needs_reconnect]: {
    label: 'Needs reconnect',
    variant: 'warning',
  },
  [ConnectionStatus.broken]: { label: 'Broken', variant: 'error' },
};

export function workspaceForSelection(selection?: WorkspaceSelection): string {
  const sanitized = sanitizeWorkspaceSelection(selection);
  if (sanitized.kind === WorkspaceKind.workspace && sanitized.workspace) {
    return sanitized.workspace;
  }
  return GLOBAL_WORKSPACE;
}

/**
 * The workspace whose connections a page addresses: the one its address
 * names, else fallback. While namespaces are on, the page's namespace owns its
 * connections, which the API lists under the global workspace, so a
 * workspace that an older link names is ignored.
 */
export function useConnectionWorkspace(
  named: string | null,
  fallback: string = GLOBAL_WORKSPACE
): string {
  const { enabled } = useNamespaces();
  if (enabled) return GLOBAL_WORKSPACE;
  return named || fallback;
}

export function connectionsPath(workspace: string): string {
  return `/connections?workspace=${encodeURIComponent(workspace)}`;
}

/**
 * The redirect a browser's session of a client type gets: the first offer
 * for it, as the server picks when the browser names no mode, skipping
 * loopback, which needs the CLI's listener. None means the browser cannot
 * sign in through such a client on this server.
 */
export function signInRedirect(
  clientType: OAuthClientType,
  redirects: ConnectionRedirect[]
): ConnectionRedirect | undefined {
  return redirects.find(
    (offer) =>
      offer.clientType === clientType &&
      offer.mode !== ConnectionRedirectMode.loopback
  );
}

/**
 * The client an admin registers for this server: a web client when the
 * server receives the callback itself, else a desktop client for paste.
 */
export function clientToRegister(providers: {
  redirects: ConnectionRedirect[];
}): { clientType: OAuthClientType; redirectUri?: string } {
  const callback = providers.redirects.find(
    (offer) => offer.mode === ConnectionRedirectMode.server_callback
  );
  return callback
    ? { clientType: OAuthClientType.web, redirectUri: callback.redirectUri }
    : { clientType: OAuthClientType.desktop, redirectUri: undefined };
}

/** The page of one connection, as connection events link to it. */
export function connectionPath(name: string, workspace: string): string {
  return `/connections/${encodeURIComponent(name)}?workspace=${encodeURIComponent(workspace)}`;
}

/**
 * How a manager connects a connection that is not connected: `sign-in` in
 * the connect dialog, or `token`, which fetches the token of a client
 * credentials connection again. Null for a broken connection, which is
 * removed and added again, and for one whose settings hold its credential,
 * such as a model key or a static mcp token.
 */
export function connectRoute(
  connection: Connection
): 'sign-in' | 'token' | null {
  if (connection.status === ConnectionStatus.broken) return null;
  switch (connection.grant) {
    case ConnectionGrant.authorization_code:
    case ConnectionGrant.device_code:
      return 'sign-in';
    case ConnectionGrant.client_credentials:
      return 'token';
    default:
      return null;
  }
}

/**
 * Fetches the token of a client credentials connection again, as its
 * `token` route does. The returned function resolves to why the server
 * could not, or to null once the connection holds a new token.
 */
export function useFetchToken(): (
  connection: Connection
) => Promise<string | null> {
  const client = useClient();
  const { ts } = useI18n();
  return React.useCallback(
    async (connection) => {
      const failed = ts('Could not fetch a token.');
      try {
        const { error } = await client.POST('/connections/{name}/token', {
          params: {
            path: { name: connection.name },
            query: { workspace: connection.workspace, remoteNode: LOCAL_NODE },
          },
        });
        return error ? error.message || failed : null;
      } catch (err) {
        return err instanceof Error && err.message ? err.message : failed;
      }
    },
    [client, ts]
  );
}

/**
 * What the current user may do with the connections of a workspace, or,
 * while namespaces are on, of the page's namespace: test them and list their
 * tools as developer, and change, connect, and remove them as manager.
 */
export function useConnectionAccess(workspace: string): {
  canTest: boolean;
  canManage: boolean;
} {
  const { user } = useAuth();
  const config = useConfig();
  const namespaceRole = useNamespaceRole();
  if (config.authMode !== 'builtin') {
    return { canTest: true, canManage: true };
  }
  const role =
    namespaceRole !== undefined
      ? namespaceRole
      : effectiveWorkspaceRole(
          user,
          workspace === GLOBAL_WORKSPACE ? '' : workspace
        );
  return {
    canTest: roleAtLeast(role, UserRole.developer),
    canManage: roleAtLeast(role, UserRole.manager),
  };
}

/**
 * Whether the current user may read OAuth apps: developer or above, or
 * manager in some workspace, or, while namespaces are on, in some namespace
 * (Spec 107, Permissions).
 */
export function useCanReadOAuthApps(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const { enabled, namespaces } = useNamespaces();
  if (config.authMode !== 'builtin') return true;
  if (roleAtLeast(user?.role ?? null, UserRole.developer)) return true;
  if (enabled) {
    return namespaces.some((namespace) =>
      roleAtLeast(namespace.role, UserRole.manager)
    );
  }
  return normalizeAccess(user?.workspaceAccess).grants.some((grant) =>
    roleAtLeast(grant.role, UserRole.manager)
  );
}

/**
 * The status of a connection. A model connection's key that its provider
 * refused shows as Key rejected, and a static mcp credential that its
 * server refused as Credential rejected, since a rotation, not a
 * reconnect, fixes them.
 */
export function ConnectionStatusBadge({
  status,
  provider,
  grant,
}: {
  status: ConnectionStatus;
  provider?: ConnectionProviderName;
  grant?: ConnectionGrant;
}): React.ReactElement {
  const { ts } = useI18n();
  const badge: (typeof STATUS_BADGES)[ConnectionStatus] | undefined =
    STATUS_BADGES[status];
  // A status that a newer server adds shows as it is named.
  if (!badge) return <Badge>{status}</Badge>;
  const rejected = status === ConnectionStatus.needs_reconnect;
  const label =
    rejected && provider === ConnectionProviderName.model
      ? 'Key rejected'
      : rejected && grant === ConnectionGrant.static
        ? 'Credential rejected'
        : badge.label;
  return <Badge variant={badge.variant}>{ts(label)}</Badge>;
}

/** A value to register or hand to an admin, with a copy button. */
export function CopyableValue({
  label,
  value,
}: {
  label: string;
  value: string;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-1">
      <div className="text-xs font-medium text-muted-foreground">{label}</div>
      <div className="flex min-w-0 items-center gap-1 rounded-md bg-muted px-2 py-1">
        <code className="min-w-0 flex-1 whitespace-normal break-all text-xs">
          {value}
        </code>
        <CopyButton
          text={value}
          size="sm"
          label={ts('Copy {name}', { name: label })}
        />
      </div>
    </div>
  );
}

/** Shown in place of the pages while a remote node is selected. */
export function RemoteNodeNotice(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <EmptyState
      headingLevel={1}
      icon={<Plug />}
      title={ts('Connections are kept on each server')}
      description={ts(
        'Remote nodes do not serve their connections. Select the local server to see its connections.'
      )}
    />
  );
}

/**
 * The time left until a refresh token's reported expiry, as of this render,
 * marked as a warning within two days of it. Bare shows the time alone, for
 * a place that already names the sign-in's end.
 */
export function SignInEnds({
  expiresAt,
  bare = false,
  className,
}: {
  expiresAt: string;
  bare?: boolean;
  className?: string;
}): React.ReactElement | null {
  const { ts, locale } = useI18n();
  const at = dayjs(expiresAt);
  if (!at.isValid()) return null;
  const left = at.valueOf() - Date.now();
  // dayjs zh-cn writes "5 天后"; Chinese puts no space between number and
  // unit.
  const when = at
    .locale(locale === 'zh-CN' ? 'zh-cn' : locale)
    .fromNow()
    .replace(/(\d)\s+(?=[\u4e00-\u9fff])/g, '$1');
  const text = bare
    ? ts('({when})', { when })
    : left > 0
      ? ts('Sign-in ends {when}', { when })
      : ts('Sign-in ended {when}', { when });
  return (
    <span
      className={cn(
        left <= SIGN_IN_WARNING_MS ? 'text-warning' : 'text-muted-foreground',
        className
      )}
    >
      {text}
    </span>
  );
}

/**
 * The name of a new connection, with why the workspace cannot take it. The
 * link to a connection that has the name opens in a new tab, so that the
 * wizard and the page that hosts it, such as a DAG's editor, stay.
 */
export function NameField({
  workspace,
  name,
  nameValid,
  taken,
  onName,
  placeholder,
}: {
  workspace: string;
  name: string;
  nameValid: boolean;
  taken: boolean;
  onName: (name: string) => void;
  placeholder: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const namespace = useRequestNamespace();
  const invalid = name !== '' && !nameValid;
  return (
    <div className="space-y-1.5">
      <Label htmlFor="connection-name">{ts('Name')}</Label>
      <Input
        id="connection-name"
        value={name}
        onChange={(event) => onName(event.target.value)}
        placeholder={placeholder}
        autoComplete="off"
        className="h-8"
        aria-invalid={invalid || taken}
        aria-describedby={
          invalid || taken
            ? 'connection-name-error connection-name-hint'
            : 'connection-name-hint'
        }
      />
      {invalid && (
        <p id="connection-name-error" className="text-xs text-destructive">
          {ts(
            'Use only lowercase letters, digits, and hyphens, and start with a letter or digit.'
          )}
        </p>
      )}
      {taken && (
        <p id="connection-name-error" className="text-xs text-destructive">
          {ts('This workspace already has a connection named {name}.', {
            name,
          })}{' '}
          <Link
            to={namespaceLink(connectionPath(name, workspace), namespace)}
            target="_blank"
            rel="noreferrer"
            className="font-medium underline"
          >
            {ts('Open it')}
          </Link>
        </p>
      )}
      <p id="connection-name-hint" className="text-xs text-muted-foreground">
        {ts(
          'DAGs name the connection with this. Up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit.'
        )}
      </p>
    </div>
  );
}

/** Says, as a connection is created, who can read its tokens. */
export function TokenReadWarning(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <p className="rounded-md bg-warning/10 p-2 text-xs">
      {ts(
        'DAGs that run on this server, rather than on a worker, run as Dagu’s user, so their authors can read this connection’s tokens.'
      )}
    </p>
  );
}
