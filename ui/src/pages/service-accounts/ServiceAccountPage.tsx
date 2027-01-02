// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useContext, useEffect, useRef, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import {
  Ban,
  CheckCircle,
  MoreHorizontal,
  Pencil,
  Plus,
  RotateCw,
  Trash2,
} from 'lucide-react';
import { components } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import Title from '@/components/ui/title';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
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
import { useClient } from '@/hooks/api';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { surfaceLabel } from '../api-keys/keyForm';
import { AccountDialog, KeyDialog, RotateKeyDialog } from './dialogs';
import {
  AccessSummary,
  AccountState,
  KeyExpiry,
  ManagedBadge,
  NoPermission,
  orFailure,
  refusalMessage,
  SERVICE_ACCOUNTS_PATH,
  type APIResult,
  type Request,
  type ServiceAccount,
} from './shared';

type APIKey = components['schemas']['APIKey'];

/**
 * Shows a service account's access and keys, with their actions. Another
 * account or node starts a fresh view, so no action reaches an account
 * other than the one shown.
 */
export default function ServiceAccountPage() {
  const { serviceAccountId = '' } = useParams();
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  return (
    <AccountView
      key={`${remoteNode}/${serviceAccountId}`}
      serviceAccountId={serviceAccountId}
      remoteNode={remoteNode}
    />
  );
}

function AccountView({
  serviceAccountId,
  remoteNode,
}: {
  serviceAccountId: string;
  remoteNode: string;
}) {
  const client = useClient();
  const navigate = useNavigate();
  const { ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const [account, setAccount] = useState<ServiceAccount | null>(null);
  const [keys, setKeys] = useState<APIKey[]>([]);
  const [notFound, setNotFound] = useState(false);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [editing, setEditing] = useState(false);
  const [disabling, setDisabling] = useState(false);
  const [deleting, setDeleting] = useState(false);
  // undefined: no key dialog; null: a new key.
  const [keyDialog, setKeyDialog] = useState<APIKey | null | undefined>();
  const [deletingKey, setDeletingKey] = useState<APIKey | null>(null);
  const [rotatingKey, setRotatingKey] = useState<APIKey | null>(null);
  const path = { serviceAccountId };
  // The newest read wins, and nothing lands once the view is gone.
  const latestRead = useRef(0);
  const live = useRef(true);
  useEffect(
    () => () => {
      live.current = false;
    },
    []
  );

  useEffect(() => {
    appBarContext.setTitle('Service Accounts');
  }, [appBarContext]);

  const fetchAccount = useCallback(async () => {
    const read = ++latestRead.current;
    const { data, error, response } = await orFailure(
      client.GET('/service-accounts/{serviceAccountId}', {
        params: { path: { serviceAccountId }, query: { remoteNode } },
      })
    );
    if (read !== latestRead.current) return;
    // The selected node decides whether the user manages accounts there.
    setForbidden(response.status === 403);
    if (data) {
      const kept = (key: APIKey | null | undefined) =>
        !key || data.apiKeys.some((k) => k.id === key.id);
      setAccount(data.serviceAccount);
      setKeys(data.apiKeys);
      setNotFound(false);
      // A dialog for a key the account no longer holds closes; the error
      // that found it gone stays on the page.
      setKeyDialog((open) => (kept(open) ? open : undefined));
      setDeletingKey((open) => (kept(open) ? open : null));
      // Rotate stays open: it may hold a new key's only secret, and it reads
      // the stored key before any write, so a gone key is refused there.
      return;
    }
    setNotFound(response.status === 404);
    setError(error?.message || 'Failed to load the service account');
  }, [client, serviceAccountId, remoteNode]);

  useEffect(() => {
    void fetchAccount();
  }, [fetchAccount]);

  /** Shows a refusal, or refetches after a change the page made. */
  const settle = (result: APIResult, request: Request) => {
    if (!result.response.ok) {
      setError(refusalMessage(result, request));
      // A key or account gone, or out of reach, leaves the page stale.
      if (result.response.status === 404) void fetchAccount();
      return;
    }
    setError(null);
    void fetchAccount();
  };

  const setDisabled = async (disabled: boolean) => {
    setDisabling(false);
    settle(
      await orFailure(
        client.PATCH('/service-accounts/{serviceAccountId}', {
          params: { path, query: { remoteNode } },
          body: { disabled },
        })
      ),
      'account'
    );
  };

  const deleteAccount = async () => {
    setDeleting(false);
    const result = await orFailure(
      client.DELETE('/service-accounts/{serviceAccountId}', {
        params: { path, query: { remoteNode } },
      })
    );
    if (result.response.ok) {
      if (live.current) navigate(SERVICE_ACCOUNTS_PATH);
      return;
    }
    settle(result, 'account');
  };

  const deleteKey = async () => {
    const key = deletingKey;
    setDeletingKey(null);
    if (!key) return;
    settle(
      await orFailure(
        client.DELETE('/service-accounts/{serviceAccountId}/keys/{keyId}', {
          params: { path: { ...path, keyId: key.id }, query: { remoteNode } },
        })
      ),
      'key'
    );
  };

  // The server configuration decides everything of a managed account but
  // whether it is disabled, and refuses every other change.
  const managed = Boolean(account?.managedBy);

  if (forbidden) return <NoPermission />;

  if (notFound) {
    return (
      <div className="flex flex-col items-start gap-2">
        <p className="text-sm text-muted-foreground">
          <I18nText
            text={
              'The service account or key no longer exists, or you no longer manage it.'
            }
          />
        </p>
        <Link to={SERVICE_ACCOUNTS_PATH} className="text-sm underline">
          <I18nText text={'Service Accounts'} />
        </Link>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      {error && (
        <div
          role="alert"
          className="p-3 text-sm text-destructive bg-destructive/10 rounded-md"
        >
          {ts(error)}
        </div>
      )}

      {account && (
        <>
          <div className="flex items-start justify-between gap-4">
            <div className="min-w-0">
              <div className="flex items-center gap-3">
                <Title
                  className="truncate"
                  badge={
                    <>
                      <span className="text-sm desktop:text-xs">
                        <AccountState disabled={account.disabled} />
                      </span>
                      <ManagedBadge managedBy={account.managedBy} />
                    </>
                  }
                >
                  {account.name}
                </Title>
              </div>
              {account.description && (
                <p className="whitespace-normal break-words text-sm text-muted-foreground">
                  {account.description}
                </p>
              )}
              {managed && (
                <p className="whitespace-normal break-words text-xs text-muted-foreground">
                  <I18nText
                    text={
                      'auth.builtin.service_accounts in the server configuration decides this account and its key. Here it can only be disabled and enabled.'
                    }
                  />
                </p>
              )}
            </div>
            <PageControls className="flex shrink-0 gap-2">
              {!managed && (
                <Button
                  size="sm"
                  variant="outline"
                  className="h-8"
                  onClick={() => setEditing(true)}
                >
                  <Pencil className="h-4 w-4 mr-1.5" />
                  <I18nText text={'Edit'} />
                </Button>
              )}
              {account.disabled ? (
                <Button
                  size="sm"
                  variant="outline"
                  className="h-8"
                  onClick={() => void setDisabled(false)}
                >
                  <CheckCircle className="h-4 w-4 mr-1.5" />
                  <I18nText text={'Enable'} />
                </Button>
              ) : (
                <Button
                  size="sm"
                  variant="outline"
                  className="h-8"
                  onClick={() => setDisabling(true)}
                >
                  <Ban className="h-4 w-4 mr-1.5" />
                  <I18nText text={'Disable'} />
                </Button>
              )}
              {!managed && (
                <Button
                  size="sm"
                  variant="outline"
                  className="h-8 text-destructive"
                  onClick={() => setDeleting(true)}
                >
                  <Trash2 className="h-4 w-4 mr-1.5" />
                  <I18nText text={'Delete'} />
                </Button>
              )}
            </PageControls>
          </div>

          <div className="flex flex-col gap-1">
            <h2 className="text-sm font-semibold">
              <I18nText text={'Access'} />
            </h2>
            <AccessSummary account={account} />
          </div>

          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">
              <I18nText text={'API Keys'} />
            </h2>
            {!managed && (
              <Button
                size="sm"
                variant="primary"
                className="h-8"
                onClick={() => setKeyDialog(null)}
              >
                <Plus className="h-4 w-4 mr-1.5" />
                <I18nText text={'Create key'} />
              </Button>
            )}
          </div>

          <div className="card-obsidian overflow-auto">
            <Table className="text-xs">
              <TableHeader>
                <TableRow>
                  <TableHead className="w-[200px]">
                    <I18nText text={'Name'} />
                  </TableHead>
                  <TableHead className="w-[140px]">
                    <I18nText text={'Surfaces'} />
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
                {keys.length === 0 ? (
                  <TableRow>
                    <TableCell
                      colSpan={7}
                      className="text-center text-muted-foreground py-8"
                    >
                      <I18nText text={'This account has no keys.'} />
                    </TableCell>
                  </TableRow>
                ) : (
                  keys.map((key) => (
                    <TableRow key={key.id}>
                      <TableCell className="font-medium">
                        <div className="flex flex-col">
                          {key.name}
                          {key.description && (
                            <span className="whitespace-normal break-words text-xs text-muted-foreground">
                              {key.description}
                            </span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {key.allowedSurfaces.map((surface) => (
                            <Badge key={surface} variant="outline">
                              {surfaceLabel(surface)}
                            </Badge>
                          ))}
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
                        {!managed && (
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button
                                variant="ghost"
                                size="icon"
                                aria-label={ts('Actions for {name}', {
                                  name: key.name,
                                })}
                              >
                                <MoreHorizontal className="h-4 w-4" />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem
                                onClick={() => setKeyDialog(key)}
                              >
                                <Pencil className="h-4 w-4 mr-2" />
                                <I18nText text={'Edit'} />
                              </DropdownMenuItem>
                              {/* An expired key has nothing left to hand
                                over; Create key replaces it. */}
                              {!key.expired && (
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
                                <I18nText text={'Delete'} />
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

          {editing && (
            <AccountDialog
              account={account}
              onClose={() => setEditing(false)}
              onGone={(message) => {
                setError(message);
                void fetchAccount();
              }}
              onSaved={() => {
                setEditing(false);
                setError(null);
                void fetchAccount();
              }}
            />
          )}

          {keyDialog !== undefined && (
            <KeyDialog
              accountId={account.id}
              apiKey={keyDialog ?? undefined}
              onClose={() => setKeyDialog(undefined)}
              onGone={(message) => {
                setError(message);
                void fetchAccount();
              }}
              onSaved={() => {
                setKeyDialog(undefined);
                setError(null);
                void fetchAccount();
              }}
            />
          )}

          {rotatingKey && (
            <RotateKeyDialog
              accountId={account.id}
              apiKey={rotatingKey}
              onClose={() => setRotatingKey(null)}
              onGone={(message) => {
                setError(message);
                void fetchAccount();
              }}
              onDone={() => {
                setRotatingKey(null);
                setError(null);
                void fetchAccount();
              }}
            />
          )}

          <I18nProps>
            <ConfirmModal
              title="Disable service account"
              buttonText="Disable"
              visible={disabling}
              dismissModal={() => setDisabling(false)}
              onSubmit={() => void setDisabled(true)}
              initialFocus="cancel"
            >
              <p>
                <I18nTemplate
                  text={
                    'Disable "{name}"? Its keys stop working until the account is enabled again.'
                  }
                  values={{ name: account.name }}
                />
              </p>
            </ConfirmModal>
          </I18nProps>

          <I18nProps>
            <ConfirmModal
              title="Delete service account"
              buttonText="Delete"
              visible={deleting}
              dismissModal={() => setDeleting(false)}
              onSubmit={() => void deleteAccount()}
              initialFocus="cancel"
            >
              <p>
                <I18nTemplate
                  text={
                    'Delete "{name}" and its keys? Anything using its keys loses access at once.'
                  }
                  values={{ name: account.name }}
                />
              </p>
            </ConfirmModal>
          </I18nProps>

          <I18nProps>
            <ConfirmModal
              title="Delete API key"
              buttonText="Delete"
              visible={!!deletingKey}
              dismissModal={() => setDeletingKey(null)}
              onSubmit={() => void deleteKey()}
              initialFocus="cancel"
            >
              <p>
                <I18nTemplate
                  text={
                    'Delete the key "{name}"? Anything using it loses access at once. The account and its other keys stay.'
                  }
                  values={{ name: deletingKey?.name ?? '' }}
                />
              </p>
            </ConfirmModal>
          </I18nProps>
        </>
      )}
    </div>
  );
}
