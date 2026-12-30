// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Link } from 'react-router-dom';
import { components, UserRole } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useCanManageAPIKeys, useIsAdmin } from '@/contexts/AuthContext';
import { RoleBadge } from '@/components/namespace/RoleBadge';
import { getSessionHeaders } from '@/lib/authHeaders';
import { useConfig } from '@/contexts/ConfigContext';
import dayjs from '@/lib/dayjs';
import ConfirmModal from '@/components/ui/confirm-dialog';
import {
  AlertTriangle,
  Bot,
  KeyRound,
  MoreHorizontal,
  Pencil,
  Plus,
  RotateCw,
  Trash2,
} from 'lucide-react';
import { useCallback, useContext, useEffect, useState } from 'react';
import { ConnectAgentDialog } from '@/features/mcp-clients/ConnectAgentDialog';
import { APIKeyFormModal } from './APIKeyFormModal';
import { surfaceLabel } from './keyForm';
import {
  KeyExpiry,
  ManagedBadge,
  serviceAccountPath,
} from '../service-accounts/shared';
import { KeyDialog, RotateKeyDialog } from '../service-accounts/dialogs';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nTemplate } from '@/i18n/I18nTemplate';

type APIKey = components['schemas']['APIKey'];
type APIKeyAccess = components['schemas']['APIKeyAccess'];

/** Roles from lowest to highest. */
const ROLE_RANK: string[] = [
  UserRole.viewer,
  UserRole.operator,
  UserRole.developer,
  UserRole.manager,
  UserRole.admin,
];

/** The role access has in every scope, if any. */
function serverRole(access: APIKeyAccess): UserRole | undefined {
  return access.workspaceAccess.all ? access.role : undefined;
}

/** The role access has in a workspace, if any. */
function workspaceRole(
  access: APIKeyAccess,
  workspace: string
): UserRole | undefined {
  return (
    serverRole(access) ??
    access.workspaceAccess.grants.find((grant) => grant.workspace === workspace)
      ?.role
  );
}

/** The role access has in a namespace: the higher of the server-wide role and the grant. */
function namespaceRole(
  access: APIKeyAccess,
  namespace: string
): UserRole | undefined {
  const server = serverRole(access);
  const granted = access.namespaceGrants?.find(
    (grant) => grant.namespace === namespace
  )?.role;
  if (!server || !granted) {
    return server ?? granted;
  }
  return ROLE_RANK.indexOf(granted) > ROLE_RANK.indexOf(server)
    ? granted
    : server;
}

/** Reports whether role ranks below other. */
function ranksBelow(role: UserRole, other: UserRole): boolean {
  return ROLE_RANK.indexOf(role) < ROLE_RANK.indexOf(other);
}

/**
 * Describes access, each scope keyed by its type and name, so that equal
 * access in any order compares equal.
 */
function accessSignature(access: APIKeyAccess): string {
  const scopes = [
    ...access.workspaceAccess.grants.map(
      (grant) => `workspace:${grant.workspace}=${grant.role}`
    ),
    ...(access.namespaceGrants ?? []).map(
      (grant) => `namespace:${grant.namespace}=${grant.role}`
    ),
  ].sort();
  return [access.role, String(access.workspaceAccess.all), ...scopes].join('|');
}

/** A scope a key reaches, with the role it runs with and its own role there. */
type ScopeAccess = {
  key: string;
  label: string;
  role: UserRole;
  own?: UserRole;
};

/**
 * Lists the scopes that effective reaches: the server, then each workspace
 * and namespace, each with the key's own role there.
 */
function scopesOf(own: APIKeyAccess, effective: APIKeyAccess): ScopeAccess[] {
  const scopes: ScopeAccess[] = [];
  const server = serverRole(effective);
  if (server) {
    scopes.push({
      key: 'server',
      label: '',
      role: server,
      own: serverRole(own),
    });
  }
  for (const grant of effective.workspaceAccess.grants) {
    scopes.push({
      key: `workspace:${grant.workspace}`,
      label: grant.workspace,
      role: grant.role,
      own: workspaceRole(own, grant.workspace),
    });
  }
  for (const grant of effective.namespaceGrants ?? []) {
    scopes.push({
      key: `namespace:${grant.namespace}`,
      label: grant.namespace,
      role: namespaceRole(effective, grant.namespace) ?? grant.role,
      own: namespaceRole(own, grant.namespace),
    });
  }
  return scopes;
}

/**
 * Shows, when a user's key's effective access differs from its own, the
 * whole effective access: the server-wide role and every workspace and
 * namespace the key reaches, with its own role beside each one the owner
 * lowers. Shows nothing when the two are equal.
 */
function OwnerLimit({ apiKey }: { apiKey: APIKey }): React.ReactElement | null {
  const { t } = useI18n();
  const { enabled: namespacesOn } = useNamespaces();
  const effective = apiKey.effectiveAccess;
  if (!effective || accessSignature(effective) === accessSignature(apiKey)) {
    return null;
  }
  const scopes = scopesOf(apiKey, effective);
  const typeOf = (scope: ScopeAccess) =>
    scope.key === 'server' ? (
      t('common.serverWideRole')
    ) : (
      <>
        <I18nText
          text={scope.key.startsWith('namespace:') ? 'Namespace' : 'Workspace'}
        />{' '}
        {scope.label}
      </>
    );
  return (
    <div className="mt-1 flex max-w-[200px] flex-col items-start gap-0.5 whitespace-normal break-words text-xs text-muted-foreground">
      <span className="flex items-center gap-1">
        <AlertTriangle className="h-3 w-3 shrink-0 text-warning" />
        <I18nText text="Limited by the owner's access" />
      </span>
      {scopes.length === 0 && (
        <span>
          <I18nText
            text={namespacesOn ? 'No namespace roles' : 'No workspace roles'}
          />
        </span>
      )}
      {scopes.map((scope) => (
        <span key={scope.key}>
          {typeOf(scope)}:{' '}
          {scope.own && ranksBelow(scope.role, scope.own)
            ? `${scope.own} → ${scope.role}`
            : scope.role}
        </span>
      ))}
    </div>
  );
}

function isServiceAccountKey(key: APIKey): boolean {
  return key.attributionClass !== 'user_owned';
}

function attributionLabel(key: APIKey): string {
  if (!isServiceAccountKey(key)) {
    return key.ownerUsername || key.ownerUserId || 'User owned';
  }
  return key.serviceAccountName || 'Service account';
}

/** The page of a service-account key's account, where its keys are managed. */
function accountPath(key: APIKey): string | undefined {
  return isServiceAccountKey(key) && key.serviceAccountId
    ? serviceAccountPath(key.serviceAccountId)
    : undefined;
}

/**
 * Lists the API keys of the selected node. Another node starts a fresh
 * list, so no row of the previous node stays to act on while the next one
 * loads.
 */
export default function APIKeysPage() {
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  return <APIKeysList key={remoteNode} />;
}

function APIKeysList() {
  const config = useConfig();
  const isAdmin = useIsAdmin();
  const canManage = useCanManageAPIKeys();
  const { ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const [apiKeys, setApiKeys] = useState<APIKey[]>([]);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Modal states
  const [showCreateModal, setShowCreateModal] = useState(false);
  const [connectingAgent, setConnectingAgent] = useState(false);
  const [editingKey, setEditingKey] = useState<APIKey | null>(null);
  const [deletingKey, setDeletingKey] = useState<APIKey | null>(null);
  const [rotatingKey, setRotatingKey] = useState<APIKey | null>(null);

  // Set page title
  useEffect(() => {
    appBarContext.setTitle('API Keys');
  }, [appBarContext]);

  const fetchAPIKeys = useCallback(async () => {
    try {
      const remoteNode = encodeURIComponent(
        appBarContext.selectedRemoteNode || 'local'
      );
      const response = await fetch(
        `${config.apiURL}/api-keys?remoteNode=${remoteNode}`,
        {
          headers: getSessionHeaders(),
        }
      );

      if (!response.ok) {
        throw new Error('Failed to fetch API keys');
      }

      const data = await response.json();
      setApiKeys(data.apiKeys || []);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load API keys');
    } finally {
      setIsLoading(false);
    }
  }, [config.apiURL, appBarContext.selectedRemoteNode]);

  useEffect(() => {
    fetchAPIKeys();
  }, [fetchAPIKeys]);

  const handleDeleteKey = async () => {
    if (!deletingKey) return;

    try {
      const remoteNode = encodeURIComponent(
        appBarContext.selectedRemoteNode || 'local'
      );
      const response = await fetch(
        `${config.apiURL}/api-keys/${deletingKey.id}?remoteNode=${remoteNode}`,
        {
          method: 'DELETE',
          headers: getSessionHeaders(),
        }
      );

      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        throw new Error(data.message || 'Failed to delete API key');
      }

      setError(null);
      setDeletingKey(null);
      fetchAPIKeys();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to delete API key');
    }
  };

  if (!canManage) {
    return (
      <div className="flex items-center justify-center h-64">
        <p className="text-muted-foreground">
          <I18nText text={'You do not have permission to access this page.'} />
        </p>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-semibold tracking-[-0.01em]">
            <I18nText text={'API Keys'} />
          </h1>
          <p className="text-sm text-muted-foreground">
            <I18nText text={'Manage API keys for programmatic access'} />
          </p>
        </div>
        <div className="flex items-center gap-2">
          {/* The dialog connects agents to this server's own endpoint, with
              keys for every workspace, which only an admin may create, and
              only built-in authentication keeps keys. */}
          {isAdmin &&
            config.authMode === 'builtin' &&
            (appBarContext.selectedRemoteNode || 'local') === 'local' && (
              <Button
                onClick={() => setConnectingAgent(true)}
                size="sm"
                variant="outline"
                className="h-8"
              >
                <Bot className="h-4 w-4 mr-1.5" />
                <I18nText text={'Connect an AI agent'} />
              </Button>
            )}
          <Button
            onClick={() => setShowCreateModal(true)}
            size="sm"
            variant="primary"
            className="h-8"
          >
            <Plus className="h-4 w-4 mr-1.5" />
            <I18nText text={'Create API Key'} />
          </Button>
        </div>
      </div>

      {error && (
        <div className="p-3 text-sm text-destructive bg-destructive/10 rounded-md">
          {error}
        </div>
      )}

      <div className="card-obsidian overflow-auto">
        <Table className="text-xs">
          <TableHeader>
            <TableRow>
              <TableHead className="w-[200px]">
                <I18nText text={'Name'} />
              </TableHead>
              <TableHead className="w-[120px]">
                <I18nText text={'Role'} />
              </TableHead>
              <TableHead className="w-[140px]">
                <I18nText text={'Surfaces'} />
              </TableHead>
              <TableHead className="w-[160px]">
                <I18nText text={'Identity'} />
              </TableHead>
              <TableHead className="w-[100px]">
                <I18nText text={'Key Prefix'} />
              </TableHead>
              <TableHead className="w-[180px]">
                <I18nText text={'Created'} />
              </TableHead>
              <TableHead className="w-[180px]">
                <I18nText text={'Last Used'} />
              </TableHead>
              <TableHead className="w-[180px]">
                <I18nText text={'Expires'} />
              </TableHead>
              <TableHead className="w-[80px]">
                <span className="sr-only">
                  <I18nText text={'Actions'} />
                </span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isLoading ? (
              <TableRow>
                <TableCell
                  colSpan={9}
                  className="text-center text-muted-foreground py-8"
                >
                  <I18nText text={'Loading API keys...'} />
                </TableCell>
              </TableRow>
            ) : apiKeys.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={9}
                  className="text-center text-muted-foreground py-8"
                >
                  <I18nText
                    text={'No API keys found. Create one to get started.'}
                  />
                </TableCell>
              </TableRow>
            ) : (
              apiKeys.map((key) => (
                <TableRow key={key.id}>
                  <TableCell className="font-medium">
                    <div className="flex flex-col">
                      <div className="flex items-center gap-2">
                        <KeyRound className="h-3.5 w-3.5 text-muted-foreground" />
                        {key.name}
                      </div>
                      {key.description && (
                        <span className="text-xs text-muted-foreground ml-5">
                          {key.description}
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <RoleBadge
                      role={key.role}
                      workspaceAccess={key.workspaceAccess}
                    />
                    <OwnerLimit apiKey={key} />
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {(key.allowedSurfaces ?? []).map((surface) => (
                        <Badge key={surface} variant="outline">
                          {surfaceLabel(surface)}
                        </Badge>
                      ))}
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <Badge
                        variant={
                          key.attributionClass === 'user_owned'
                            ? 'primary'
                            : 'secondary'
                        }
                      >
                        {key.attributionClass === 'user_owned' ? (
                          <I18nText text={'User'} />
                        ) : (
                          <I18nText text={'Service'} />
                        )}
                      </Badge>
                      {accountPath(key) ? (
                        <Link
                          to={accountPath(key)!}
                          className="max-w-[140px] truncate text-xs text-muted-foreground underline"
                        >
                          {attributionLabel(key)}
                        </Link>
                      ) : (
                        <span className="max-w-[140px] truncate text-xs text-muted-foreground">
                          {attributionLabel(key)}
                        </span>
                      )}
                      <ManagedBadge managedBy={key.serviceAccountManagedBy} />
                    </div>
                  </TableCell>
                  <TableCell>
                    <code className="text-xs bg-muted px-1.5 py-0.5 rounded">
                      {key.keyPrefix}...
                    </code>
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {dayjs(key.createdAt).format('MMM D, YYYY HH:mm')}
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {key.lastUsedAt ? (
                      dayjs(key.lastUsedAt).format('MMM D, YYYY HH:mm')
                    ) : (
                      <I18nText text={'Never'} />
                    )}
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    <KeyExpiry apiKey={key} />
                  </TableCell>
                  <TableCell>
                    {/* The server configuration decides a managed key. */}
                    {!key.serviceAccountManagedBy && (
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button variant="ghost" size="icon">
                            <MoreHorizontal className="h-4 w-4" />
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          {/* A service-account key from a node older than
                            service accounts names no account; that node
                            edits it. */}
                          {(!isServiceAccountKey(key) ||
                            key.serviceAccountId) && (
                            <DropdownMenuItem
                              onClick={() => setEditingKey(key)}
                            >
                              <Pencil className="h-4 w-4 mr-2" />
                              <I18nText text={'Edit'} />
                            </DropdownMenuItem>
                          )}
                          {/* Rotate keeps the subject, which only a service
                            account's keys share. */}
                          {isServiceAccountKey(key) &&
                            key.serviceAccountId &&
                            !key.expired && (
                              <DropdownMenuItem
                                onClick={() => setRotatingKey(key)}
                              >
                                <RotateCw className="h-4 w-4 mr-2" />
                                <I18nText text={'Rotate'} />
                              </DropdownMenuItem>
                            )}
                          <DropdownMenuItem
                            onClick={() => setDeletingKey(key)}
                            className="text-destructive"
                          >
                            <Trash2 className="h-4 w-4 mr-2" />
                            <I18nText text={'Revoke'} />
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>

      {connectingAgent && (
        <ConnectAgentDialog
          onClose={() => {
            setConnectingAgent(false);
            fetchAPIKeys();
          }}
        />
      )}

      {/* Create API Key Modal */}
      <APIKeyFormModal
        open={showCreateModal}
        onClose={() => setShowCreateModal(false)}
        onSuccess={() => {
          setShowCreateModal(false);
          fetchAPIKeys();
        }}
      />

      {/* Edit API Key Modal: a user's key here; a service account's key
          changes only its name, description, and surfaces, since its access
          is the account's. */}
      <APIKeyFormModal
        open={!!editingKey && !isServiceAccountKey(editingKey)}
        apiKey={editingKey || undefined}
        onClose={() => setEditingKey(null)}
        onSuccess={() => {
          setEditingKey(null);
          fetchAPIKeys();
        }}
      />
      {editingKey?.serviceAccountId && isServiceAccountKey(editingKey) && (
        <KeyDialog
          accountId={editingKey.serviceAccountId}
          apiKey={editingKey}
          onClose={() => setEditingKey(null)}
          onSaved={() => {
            setEditingKey(null);
            fetchAPIKeys();
          }}
          onGone={(message) => {
            setEditingKey(null);
            setError(ts(message));
            fetchAPIKeys();
          }}
        />
      )}

      {rotatingKey?.serviceAccountId && (
        <RotateKeyDialog
          accountId={rotatingKey.serviceAccountId}
          apiKey={rotatingKey}
          onClose={() => setRotatingKey(null)}
          onDone={() => {
            setRotatingKey(null);
            fetchAPIKeys();
          }}
          onGone={(message) => {
            setRotatingKey(null);
            setError(ts(message));
            fetchAPIKeys();
          }}
        />
      )}

      {/* Delete Confirmation */}
      <I18nProps>
        <ConfirmModal
          title="Revoke API Key"
          buttonText="Revoke"
          visible={!!deletingKey}
          dismissModal={() => setDeletingKey(null)}
          onSubmit={handleDeleteKey}
        >
          <p>
            <I18nTemplate
              text={
                'Are you sure you want to revoke the API key "{name}"? Any applications using this key will immediately lose access.'
              }
              values={{ name: deletingKey?.name }}
            />
          </p>
        </ConfirmModal>
      </I18nProps>
    </div>
  );
}
