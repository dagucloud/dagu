// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useContext, useEffect } from 'react';
import {
  APIKeyAllowedSurfaces,
  SyncConfigResponseSource,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  useCanChangeNotificationChannels,
  useCanWrite,
  useIsAdmin,
} from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useQuery } from '@/hooks/api';
import { useLicenseState } from '@/hooks/useLicense';
import { useStoredValue } from '@/hooks/useStoredValue';
import { isLicenseManagedByEnv } from '@/lib/license';
import { WorkspaceKind } from '@/lib/workspace';
import {
  LOCAL_NODE,
  useConnectionAccess,
  workspaceForSelection,
} from '@/pages/connections/shared';
import {
  DAG_SAMPLE_SIZE,
  progressFromSample,
  RETRY_EXAMPLE_FILE,
} from '../lib/gettingStarted';

/** Where the browser keeps the checklist's state for a server. */
export function gettingStartedKey(remoteNode: string): string {
  return `dagu.gettingStarted:${remoteNode}`;
}

/** Stored per server; unset until the checklist is first evaluated. */
const STARTED = 'started';
const DISMISSED = 'dismissed';
const DONE = 'done';

export type GettingStartedStep =
  | { id: 'run'; done: boolean; exampleFile?: string }
  | { id: 'create'; done: boolean }
  | { id: 'schedule'; done: boolean }
  | { id: 'git'; done: boolean }
  | { id: 'alert'; done: boolean; canConnect: boolean; canAddChannel: boolean }
  | { id: 'account'; done: boolean; workspace: string }
  | { id: 'ai'; done: boolean; canUseCloud: boolean; canCreateKey: boolean };

export type GettingStarted =
  | { status: 'hidden' | 'pending' }
  | { status: 'visible'; steps: GettingStartedStep[]; dismiss: () => void };

const queryOptions = { revalidateOnFocus: false };

/** How often remote access is read again while no call has arrived. */
const FIRST_CALL_REFRESH_MS = 10_000;

/**
 * Tracks the first steps on a new server for users who can write workflows.
 * A server whose first three steps are done when first seen never shows the
 * checklist. Otherwise it shows until dismissed or until every step is done,
 * and either outcome is remembered per server. While its data loads it is
 * pending; when a request fails it is hidden and nothing is remembered.
 */
export function useGettingStarted(): GettingStarted {
  const { selectedRemoteNode, workspaceSelection } = useContext(AppBarContext);
  const remoteNode = selectedRemoteNode || 'local';
  const { authMode, connectionsEnabled } = useConfig();
  // Connections are kept on each server, so the step counts only the local
  // server's, in the app bar's workspace, where a manager creates them. It
  // shows only while the experimental connections are on.
  const connectionWorkspace = workspaceForSelection(workspaceSelection);
  const { canManage: canManageConnections } =
    useConnectionAccess(connectionWorkspace);
  const hasAccountStep =
    connectionsEnabled === true &&
    canManageConnections &&
    remoteNode === LOCAL_NODE;
  const canWrite = useCanWrite();
  const isAdmin = useIsAdmin();
  const canAddChannel = useCanChangeNotificationChannels();
  const { license, loading, error: licenseError } = useLicenseState();
  const [stored, setStored] = useStoredValue(gettingStartedKey(remoteNode));
  const active = canWrite && stored !== DISMISSED && stored !== DONE;
  const community = license.community;
  const canConnect = isAdmin && community && !isLicenseManagedByEnv(license);
  const hasAlertStep = canConnect || canAddChannel;
  // MCP clients reach the server through Dagu Cloud, once it connects, or
  // with an API key, which built-in auth issues. Only the local server's
  // auth mode is known here.
  const online = !loading && !licenseError && Boolean(license.serverId);
  const canUseCloud = canConnect || (isAdmin && online);
  const canCreateKey =
    isAdmin && authMode === 'builtin' && remoteNode === 'local';

  const { data: sample, error: sampleError } = useQuery(
    '/dags',
    active
      ? {
          params: {
            query: {
              perPage: DAG_SAMPLE_SIZE,
              remoteNode,
              workspace: WorkspaceKind.all,
            },
          },
        }
      : null,
    queryOptions
  );
  const progress = sample ? progressFromSample(sample) : undefined;
  const { data: scheduledList, error: scheduledError } = useQuery(
    '/dags',
    active && progress && progress.scheduled === undefined
      ? {
          params: {
            query: {
              active: true,
              perPage: 1,
              remoteNode,
              workspace: WorkspaceKind.all,
            },
          },
        }
      : null,
    queryOptions
  );
  // Admins set up git sync on its page, which reads the same settings.
  const { data: syncConfig, error: syncConfigError } = useQuery(
    '/sync/config',
    active && isAdmin ? { params: { query: { remoteNode } } } : null,
    queryOptions
  );
  const { data: channelList, error: channelsError } = useQuery(
    '/notification-channels',
    active && !loading && !licenseError && community && canAddChannel
      ? { params: { query: { remoteNode } } }
      : null,
    queryOptions
  );
  // Read again until a call from Dagu Cloud arrives, so the AI app step
  // completes while the list is open.
  const { data: remoteAccess, error: remoteAccessError } = useQuery(
    '/license/remote-access',
    active && isAdmin && online ? { params: { query: { remoteNode } } } : null,
    {
      ...queryOptions,
      refreshInterval: (latest?: { lastCall?: unknown }) =>
        latest?.lastCall ? 0 : FIRST_CALL_REFRESH_MS,
    }
  );
  const { data: keyList, error: keysError } = useQuery(
    '/api-keys',
    active && canCreateKey ? { params: { query: { remoteNode } } } : null,
    queryOptions
  );
  // The navigation badge's read, shared by key and kept current by its
  // stream, so this step reads the cache and fetches only when it is empty.
  // It names every workspace, so a workspace switch sends no request.
  const { data: attention, error: attentionError } = useQuery(
    '/connection-attention',
    active && hasAccountStep
      ? { params: { query: { remoteNode: LOCAL_NODE } } }
      : null,
    { ...queryOptions, revalidateIfStale: false, shouldRetryOnError: false }
  );

  const failed =
    !!sampleError || !!scheduledError || !!channelsError || !!licenseError;
  // The AI app step is left out when what it reads fails, as on a server too
  // old to report remote access, rather than hiding the whole checklist.
  const aiUnknown = !!remoteAccessError || !!keysError;
  const scheduled =
    progress?.scheduled ??
    (scheduledList ? scheduledList.pagination.totalRecords > 0 : undefined);
  const alerted = !community || !!channelList?.channels?.length;
  // An app counts once a call of its reached the server, or once there is a
  // key it may use.
  const connectedAI =
    !!remoteAccess?.lastCall ||
    !!keyList?.apiKeys.some(
      // A key without surfaces, from an older server, is accepted on all.
      (key) =>
        !key.allowedSurfaces?.length ||
        key.allowedSurfaces.includes(APIKeyAllowedSurfaces.mcp)
    );
  const ready =
    !!progress &&
    scheduled !== undefined &&
    !loading &&
    (!community || !canAddChannel || !!channelList) &&
    (!isAdmin || !!syncConfig || !!syncConfigError) &&
    (!isAdmin || !online || !!remoteAccess || !!remoteAccessError) &&
    (!canCreateKey || !!keyList || !!keysError) &&
    (!hasAccountStep || !!attention || !!attentionError);

  let steps: GettingStartedStep[] = [];
  let next: string | undefined;
  if (active && !failed && ready) {
    steps = [
      {
        id: 'run',
        done: progress.ran,
        exampleFile: progress.hasRetryExample ? RETRY_EXAMPLE_FILE : undefined,
      },
      { id: 'create', done: progress.created },
      { id: 'schedule', done: scheduled },
    ];
    // Left out, as the AI app step is, when the read fails, and while
    // config.yaml turns git sync off, which the UI does not change.
    if (
      syncConfig &&
      (syncConfig.enabled ||
        syncConfig.source !== SyncConfigResponseSource.config)
    ) {
      steps.push({ id: 'git', done: syncConfig.enabled });
    }
    if (hasAlertStep) {
      steps.push({ id: 'alert', done: alerted, canConnect, canAddChannel });
    }
    // Left out, as the AI app step is, when the read fails or comes from a
    // server too old to count signed-in connections.
    if (hasAccountStep && attention?.signedIn) {
      steps.push({
        id: 'account',
        done: attention.signedIn.some(
          (entry) => entry.workspace === connectionWorkspace
        ),
        workspace: connectionWorkspace,
      });
    }
    if ((canUseCloud || canCreateKey) && !aiUnknown) {
      steps.push({ id: 'ai', done: connectedAI, canUseCloud, canCreateKey });
    }
    if (stored !== STARTED) {
      // A server already in use when first seen never needs the checklist.
      next =
        progress.ran && progress.created && scheduled ? DISMISSED : STARTED;
    } else if (steps.every((step) => step.done)) {
      next = DONE;
    }
  }

  useEffect(() => {
    if (next) setStored(next);
  }, [next, setStored]);

  if (!active || failed) return { status: 'hidden' };
  if (!ready) return { status: 'pending' };
  if (next === DISMISSED || next === DONE) return { status: 'hidden' };
  return {
    status: 'visible',
    steps,
    dismiss: () => setStored(DISMISSED),
  };
}
