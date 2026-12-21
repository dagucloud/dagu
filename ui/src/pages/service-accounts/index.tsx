// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useContext, useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { Plus } from 'lucide-react';
import { Button } from '@/components/ui/button';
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
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { AccountDialog } from './dialogs';
import {
  AccessSummary,
  AccountState,
  ManagedBadge,
  NoPermission,
  orFailure,
  serviceAccountPath,
  type ServiceAccount,
} from './shared';

/**
 * Lists the service accounts the user manages. Another node starts a fresh
 * list, so no row of the previous node stays.
 */
export default function ServiceAccountsPage() {
  const remoteNode = useContext(AppBarContext).selectedRemoteNode || 'local';
  return <AccountList key={remoteNode} remoteNode={remoteNode} />;
}

function AccountList({ remoteNode }: { remoteNode: string }) {
  const client = useClient();
  const navigate = useNavigate();
  const { ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const [accounts, setAccounts] = useState<ServiceAccount[]>([]);
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [forbidden, setForbidden] = useState(false);

  useEffect(() => {
    appBarContext.setTitle('Service Accounts');
  }, [appBarContext]);

  const fetchAccounts = useCallback(async () => {
    const { data, error, response } = await orFailure(
      client.GET('/service-accounts', { params: { query: { remoteNode } } })
    );
    // The selected node decides whether the user manages accounts there.
    setForbidden(response.status === 403);
    if (data) {
      setAccounts(data.serviceAccounts);
      setError(null);
    } else {
      setError(error?.message || 'Failed to load service accounts');
    }
    setIsLoading(false);
  }, [client, remoteNode]);

  useEffect(() => {
    void fetchAccounts();
  }, [fetchAccounts]);

  if (forbidden) return <NoPermission />;

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-semibold tracking-[-0.01em]">
            <I18nText text={'Service Accounts'} />
          </h1>
          <p className="text-sm text-muted-foreground">
            <I18nText
              text={
                'Identities for automation. An account holds the access; its keys prove the caller is the account.'
              }
            />
          </p>
        </div>
        <Button
          onClick={() => setCreating(true)}
          size="sm"
          variant="primary"
          className="h-8"
          // The node's answer decides whether the user may create here.
          disabled={isLoading}
        >
          <Plus className="h-4 w-4 mr-1.5" />
          <I18nText text={'Create account'} />
        </Button>
      </div>

      {error && (
        <div className="p-3 text-sm text-destructive bg-destructive/10 rounded-md">
          {ts(error)}
        </div>
      )}

      <div className="card-obsidian overflow-auto">
        <Table className="text-xs">
          <TableHeader>
            <TableRow>
              <TableHead className="w-[220px]">
                <I18nText text={'Name'} />
              </TableHead>
              <TableHead className="w-[160px]">
                <I18nText text={'Access'} />
              </TableHead>
              <TableHead className="w-[80px]">
                <I18nText text={'API Keys'} />
              </TableHead>
              <TableHead className="w-[180px]">
                <I18nText text={'Last Used'} />
              </TableHead>
              <TableHead className="w-[80px]">
                <I18nText text={'Status'} />
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isLoading ? (
              <TableRow>
                <TableCell
                  colSpan={5}
                  className="text-center text-muted-foreground py-8"
                >
                  <I18nText text={'Loading service accounts...'} />
                </TableCell>
              </TableRow>
            ) : accounts.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={5}
                  className="text-center text-muted-foreground py-8"
                >
                  <I18nText
                    text={
                      'No service accounts found. Create one to get started.'
                    }
                  />
                </TableCell>
              </TableRow>
            ) : (
              accounts.map((account) => (
                <TableRow
                  key={account.id}
                  className={account.disabled ? 'opacity-60' : ''}
                >
                  <TableCell className="font-medium">
                    <div className="flex flex-col">
                      <div className="flex items-center gap-2">
                        <Link
                          to={serviceAccountPath(account.id)}
                          className="hover:underline"
                        >
                          {account.name}
                        </Link>
                        <ManagedBadge managedBy={account.managedBy} />
                      </div>
                      {account.description && (
                        <span className="whitespace-normal break-words text-xs text-muted-foreground">
                          {account.description}
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <AccessSummary account={account} />
                  </TableCell>
                  <TableCell>{account.keyCount}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {account.lastUsedAt ? (
                      dayjs(account.lastUsedAt).format('MMM D, YYYY HH:mm')
                    ) : (
                      <I18nText text={'Never'} />
                    )}
                  </TableCell>
                  <TableCell className="text-sm">
                    <AccountState disabled={account.disabled} />
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>

      {creating && (
        <AccountDialog
          onClose={() => setCreating(false)}
          onSaved={(account) => navigate(serviceAccountPath(account.id))}
        />
      )}
    </div>
  );
}
