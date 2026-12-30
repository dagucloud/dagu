// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  components,
  SyncConfigResponseSource,
  SyncStatus,
  SyncSummary,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useErrorModal } from '@/components/ui/error-modal';
import { IconButton } from '@/components/ui/icon-button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { RelativeTime } from '@/components/ui/relative-time';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { Spinner } from '@/components/ui/spinner';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useCanWriteGitSync, useIsAdmin } from '@/contexts/AuthContext';
import { useNamespaceLabel, useNamespaces } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { useMediaQuery } from '@/hooks/useMediaQuery';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { LAPTOP_QUERY } from '@/lib/breakpoints';
import { shouldIgnoreKeyboardShortcuts } from '@/lib/keyboard-shortcuts';
import { DEFAULT_NAMESPACE_NAME } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import ConfirmModal from '@/components/ui/confirm-dialog';
import {
  ArrowDownToLine,
  ArrowUpFromLine,
  CircleAlert,
  CircleCheck,
  EyeOff,
  FolderGit2,
  GitBranch,
  Info,
  RefreshCw,
  Search,
  Settings,
  Trash2,
} from 'lucide-react';
import React, {
  useCallback,
  useContext,
  useDeferredValue,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { useSearchParams } from 'react-router-dom';
import { BatchDeleteDialog } from './BatchDeleteDialog';
import { CleanupDialog } from './CleanupDialog';
import { DeleteDialog } from './DeleteDialog';
import { DeleteMissingDialog } from './DeleteMissingDialog';
import { ForgetDialog } from './ForgetDialog';
import { MoveDialog } from './MoveDialog';
import { NewFilesNotice } from './NewFilesNotice';
import { PublishComposer } from './PublishComposer';
import { repositoryLabel } from './repository';
import { SyncItemList, type SyncRow } from './SyncItemList';
import {
  CommitHash,
  SyncItemPanel,
  type SyncItemActions,
} from './SyncItemPanel';
import { SyncSettingsDialog } from './SyncSettingsDialog';
import {
  createSyncKindCounts,
  normalizeSyncItemKind,
  parseSyncKind,
  syncKindFilters,
  syncKindLabels,
  type SyncKind,
} from './sync-kind';
import {
  isPublishable,
  isTickedByDefault,
  rowStatus,
  STATUS_ORDER,
  STATUS_POLL_MS,
} from './sync-status';
import { useIgnore } from './useIgnore';
import { useSyncReconcile } from './useSyncReconcile';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';

type SyncStatusResponse = components['schemas']['SyncStatusResponse'];
type SyncConfigResponse = components['schemas']['SyncConfigResponse'];

const ALL_KINDS = 'all';
// The names a default commit message lists before it counts the rest.
const NAMED_IN_MESSAGE = 3;

// Long enough to read what is left to do.
const ACTION_TOAST_MS = 15000;

const INTERVAL_UNITS: [seconds: number, unit: string][] = [
  [86400, 'd'],
  [3600, 'h'],
  [60, 'm'],
];

/** A pull interval in the largest unit that divides it, as in 30s, 5m or 2h. */
function formatInterval(seconds: number): string {
  for (const [size, unit] of INTERVAL_UNITS) {
    if (seconds % size === 0) return `${seconds / size}${unit}`;
  }
  return `${seconds}s`;
}

function isChange({ status }: SyncRow): boolean {
  return status !== SyncStatus.synced;
}

/** A commit message that names the items, or the first of them. */
function defaultCommitMessage(
  itemIds: string[],
  ts: (text: string, values?: Record<string, string | number>) => string
): string {
  if (itemIds.length === 1) {
    return ts('Update {item}', { item: itemIds[0] ?? '' });
  }
  if (itemIds.length <= NAMED_IN_MESSAGE) {
    return ts('Update {items}', { items: itemIds.join(', ') });
  }
  return ts('Update {items} and {count} more', {
    items: itemIds.slice(0, NAMED_IN_MESSAGE - 1).join(', '),
    count: itemIds.length - (NAMED_IN_MESSAGE - 1),
  });
}

export default function GitSyncPage() {
  const { ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const { setTitle } = appBarContext;
  const client = useClient();
  const canWrite = useCanWriteGitSync();
  const isAdmin = useIsAdmin();
  const { showToast } = useSimpleToast();
  const { showError } = useErrorModal();
  const wide = useMediaQuery(LAPTOP_QUERY);

  // State
  const [isPulling, setIsPulling] = useState(false);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isPublishing, setIsPublishing] = useState(false);
  const [editingSettings, setEditingSettings] = useState(false);
  // Replacing the repository's version is agreed to when the dialog opens,
  // so a conflict that a refresh reveals later is never forced.
  const [publishTarget, setPublishTarget] = useState<{
    itemId: string;
    force: boolean;
  } | null>(null);
  const [itemMessage, setItemMessage] = useState('');
  const [commitMessage, setCommitMessage] = useState('');
  const [refreshKey, setRefreshKey] = useState(0);
  const [revertItem, setRevertItem] = useState<string | null>(null);
  const [forgetItem, setForgetItem] = useState<string | null>(null);
  const [deleteItem, setDeleteItem] = useState<string | null>(null);
  const [moveItem, setMoveItem] = useState<string | null>(null);
  const [cleanupModal, setCleanupModal] = useState(false);
  const [deleteMissingModal, setDeleteMissingModal] = useState(false);
  const [batchDeleteModal, setBatchDeleteModal] = useState(false);
  const [selectedItems, setSelectedItems] = useState<Set<string>>(new Set());
  const [searchQuery, setSearchQuery] = useState('');
  const [sectionOverrides, setSectionOverrides] = useState<
    Partial<Record<SyncStatus, boolean>>
  >({});
  const userTouchedSelectionRef = useRef(false);
  const prevTickedByDefaultRef = useRef<string>('[]');
  const prevMissingRef = useRef<string>('[]');
  const searchRef = useRef<HTMLInputElement>(null);
  const [searchParams, setSearchParams] = useSearchParams();

  useEffect(() => {
    setTitle('Git Sync');
  }, [setTitle]);

  const remoteNode = appBarContext.selectedRemoteNode || 'local';

  // Fetch sync status
  const {
    data: statusData,
    error: statusError,
    mutate: mutateStatus,
  } = useQuery(
    '/sync/status',
    {
      params: {
        query: { remoteNode },
      },
    },
    { refreshInterval: STATUS_POLL_MS }
  );

  // Fetch sync config
  const {
    data: configData,
    error: configError,
    mutate: mutateConfig,
  } = useQuery('/sync/config', {
    params: {
      query: { remoteNode },
    },
  });

  // Admins change the git sync settings here, unless git_sync in
  // config.yaml sets the default namespace's.
  const { namespace } = useNamespaces();
  const namespaceLabel = useNamespaceLabel();

  const status = statusData as SyncStatusResponse | undefined;
  const config = useMemo(() => {
    const response = configData as SyncConfigResponse | undefined;
    // A remote node older than source keeps a change of the default
    // namespace's settings only until it restarts, so they stay read-only.
    const defaultNamespace = !namespace || namespace === DEFAULT_NAMESPACE_NAME;
    if (!response || response.source || !defaultNamespace) {
      return response;
    }
    return { ...response, source: SyncConfigResponseSource.config };
  }, [configData, namespace]);
  const settingsFromConfig = config?.source === SyncConfigResponseSource.config;
  const pushEnabled = !!config?.pushEnabled;
  const canPublish = canWrite && pushEnabled;

  const reconcile = useSyncReconcile({
    remoteNode,
    onSuccess: () => mutateStatus(),
  });
  const ignore = useIgnore({ remoteNode, onSuccess: () => mutateStatus() });

  const typeFilter = parseSyncKind(searchParams.get('type'));
  const activeParam = searchParams.get('item');

  const updateParams = useCallback(
    (change: (params: URLSearchParams) => void) => {
      setSearchParams(
        (prev) => {
          const params = new URLSearchParams(prev);
          change(params);
          return params;
        },
        { replace: true }
      );
    },
    [setSearchParams]
  );

  const setTypeFilter = (kind: SyncKind | null) =>
    updateParams((params) => {
      if (kind) params.set('type', kind);
      else params.delete('type');
    });

  const setActiveItem = useCallback(
    (itemId: string | null) =>
      updateParams((params) => {
        if (itemId) params.set('item', itemId);
        else params.delete('item');
      }),
    [updateParams]
  );

  const syncRows = useMemo<SyncRow[]>(
    () =>
      status?.items
        ? status.items.map((item) => ({
            itemId: item.itemId,
            item,
            kind: normalizeSyncItemKind(item.kind),
            status: rowStatus(item),
          }))
        : [],
    [status?.items]
  );
  const deferredSearchQuery = useDeferredValue(searchQuery);

  const tickedByDefaultIds = useMemo(
    () =>
      syncRows
        .filter((row) => isTickedByDefault(row.status))
        .map(({ itemId }) => itemId)
        .sort(),
    [syncRows]
  );
  const tickedByDefaultKey = JSON.stringify(tickedByDefaultIds);
  const missingKey = useMemo(
    () =>
      JSON.stringify(
        syncRows
          .filter((row) => row.status === SyncStatus.missing)
          .map(({ itemId }) => itemId)
          .sort()
      ),
    [syncRows]
  );
  const hasPublishable = syncRows.some((row) => isPublishable(row.status));

  useEffect(() => {
    userTouchedSelectionRef.current = false;
    prevTickedByDefaultRef.current = '[]';
    prevMissingRef.current = '[]';
    setSelectedItems(new Set());
  }, [remoteNode]);

  const allKnownItemIds = useMemo(
    () => new Set(syncRows.map(({ itemId }) => itemId)),
    [syncRows]
  );

  // Auto-select the items ticked by default without overriding manual
  // choices on polling.
  useEffect(() => {
    const next = JSON.parse(tickedByDefaultKey) as string[];
    const prev = JSON.parse(prevTickedByDefaultRef.current) as string[];
    const prevSet = new Set(prev);
    const prevMissing = new Set(JSON.parse(prevMissingRef.current) as string[]);
    const newlyMissing = new Set(
      (JSON.parse(missingKey) as string[]).filter((id) => !prevMissing.has(id))
    );

    setSelectedItems((current) => {
      if (!userTouchedSelectionRef.current) {
        return new Set(next);
      }

      // Keep any currently selected item that still exists, unless it went
      // missing since: its deletion needs a tick of its own.
      const updated = new Set<string>();
      for (const id of current) {
        if (allKnownItemIds.has(id) && !newlyMissing.has(id)) {
          updated.add(id);
        }
      }
      // Auto-add what is newly ticked by default.
      for (const id of next) {
        if (!prevSet.has(id)) {
          updated.add(id);
        }
      }
      return updated;
    });

    prevTickedByDefaultRef.current = tickedByDefaultKey;
    prevMissingRef.current = missingKey;
  }, [tickedByDefaultKey, missingKey, allKnownItemIds]);

  const rowByID = useMemo(
    () => new Map(syncRows.map((row) => [row.itemId, row] as const)),
    [syncRows]
  );

  const typeCounts = useMemo(() => {
    const counts = createSyncKindCounts();
    for (const { kind } of syncRows) {
      counts[kind] += 1;
    }
    return counts;
  }, [syncRows]);

  const query = deferredSearchQuery.trim().toLowerCase();
  const filteredRows = useMemo(
    () =>
      syncRows.filter(
        ({ itemId, item, kind }) =>
          (typeFilter === null || kind === typeFilter) &&
          (query === '' ||
            itemId.toLowerCase().includes(query) ||
            item.displayName.toLowerCase().includes(query))
      ),
    [syncRows, typeFilter, query]
  );

  const shownChangeCount = filteredRows.filter(isChange).length;
  // Synced files fold while changes are shown; a search opens every section.
  const isExpanded = useCallback(
    (section: SyncStatus) =>
      query !== '' ||
      (sectionOverrides[section] ??
        (section !== SyncStatus.synced || shownChangeCount === 0)),
    [query, sectionOverrides, shownChangeCount]
  );
  const toggleSection = (section: SyncStatus) =>
    setSectionOverrides((prev) => ({
      ...prev,
      [section]: !isExpanded(section),
    }));

  // A wide window always shows a file: the one asked for, else the first
  // change, else the first file. The base config is not shown unasked to
  // someone who may be unable to read it.
  const firstShown = useMemo(
    () =>
      filteredRows
        .filter((row) => canWrite || row.kind !== 'base-config')
        .sort(
          (a, b) =>
            STATUS_ORDER.indexOf(a.status) - STATUS_ORDER.indexOf(b.status) ||
            a.item.displayName.localeCompare(b.item.displayName)
        )[0]?.itemId,
    [filteredRows, canWrite]
  );
  const activeId =
    activeParam && rowByID.has(activeParam)
      ? activeParam
      : wide
        ? (firstShown ?? null)
        : null;
  const activeRow = activeId ? rowByID.get(activeId) : undefined;
  // A narrow window shows the active file in a dialog, so moving through the
  // rows there only moves the focus.
  const dialogRow = wide ? undefined : activeRow;

  const activate = (itemId: string, open: boolean) => {
    if (open || wide) setActiveItem(itemId);
  };

  // "/" moves to the filter, as in most code hosts.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== '/' || shouldIgnoreKeyboardShortcuts(event)) return;
      event.preventDefault();
      searchRef.current?.focus();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  const toggleItem = useCallback((itemId: string) => {
    userTouchedSelectionRef.current = true;
    setSelectedItems((prev) => {
      const next = new Set(prev);
      if (next.has(itemId)) next.delete(itemId);
      else next.add(itemId);
      return next;
    });
  }, []);

  const toggleItems = useCallback((itemIds: string[], select: boolean) => {
    userTouchedSelectionRef.current = true;
    setSelectedItems((prev) => {
      const next = new Set(prev);
      for (const id of itemIds) {
        if (select) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  }, []);

  const clearSelection = () => {
    userTouchedSelectionRef.current = true;
    setSelectedItems(new Set());
  };

  // Publishable items from the current selection.
  const publishableSelectedIds = useMemo(
    () =>
      Array.from(selectedItems)
        .filter((id) => {
          const row = rowByID.get(id);
          return row && isPublishable(row.status);
        })
        .sort(),
    [selectedItems, rowByID]
  );

  // The selected items whose files publishing deletes from the repository,
  // and the rest.
  const isDeletion = (id: string) =>
    rowByID.get(id)?.status === SyncStatus.missing;
  const selectedDeletionIds = publishableSelectedIds.filter(isDeletion);
  const selectedEditIds = publishableSelectedIds.filter(
    (id) => !isDeletion(id)
  );

  // Deletable items from the current selection exclude untracked entries.
  const deletableSelectedIds = useMemo(
    () =>
      Array.from(selectedItems).filter((id) => {
        const row = rowByID.get(id);
        return row && row.status !== SyncStatus.untracked;
      }),
    [selectedItems, rowByID]
  );

  const hasModifiedOrConflictInSelection = useMemo(
    () =>
      deletableSelectedIds.some((id) => {
        const row = rowByID.get(id);
        return (
          row &&
          (row.status === SyncStatus.modified ||
            row.status === SyncStatus.conflict)
        );
      }),
    [deletableSelectedIds, rowByID]
  );

  const selectedInRows = useMemo(
    () => Array.from(selectedItems).filter((id) => rowByID.has(id)).length,
    [selectedItems, rowByID]
  );

  const batchMessage = defaultCommitMessage(publishableSelectedIds, ts);
  const publishItem = publishTarget?.itemId ?? null;
  const publishConflict = !!publishTarget?.force;
  const missingCount = status?.counts?.missing || 0;

  // Handlers
  const handlePull = async () => {
    setIsPulling(true);
    try {
      const response = await client.POST('/sync/pull', {
        params: { query: { remoteNode } },
      });
      if (response.error) {
        showError(response.error.message || 'Pull failed');
      } else {
        showToast(
          ts('Pulled {synced}, removed {deleted}', {
            synced: response.data?.synced?.length || 0,
            deleted: response.data?.deleted?.length || 0,
          })
        );
        const suspended = response.data?.suspended ?? [];
        if (suspended.length > 0) {
          showToast(
            ts('Suspended, as renames of a suspended DAG: {names}', {
              names: suspended.join(', '),
            }),
            { variant: 'info' }
          );
        }
        const notSuspended = response.data?.notSuspended ?? [];
        if (notSuspended.length > 0) {
          showToast(
            ts(
              'Not suspended, since another DAG has the new name of a suspended DAG: {names}',
              { names: notSuspended.join(', ') }
            ),
            { variant: 'info', duration: ACTION_TOAST_MS }
          );
        }
        const webhooks = response.data?.leftWebhooks ?? [];
        if (webhooks.length > 0) {
          showToast(
            ts(
              'Webhooks still point to the old names of renamed DAGs: {names}. Create new ones and give senders their URLs.',
              {
                names: webhooks
                  .map(({ from, to }) => `${from} → ${to}`)
                  .join(', '),
              }
            ),
            { variant: 'info', duration: ACTION_TOAST_MS }
          );
        }
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Pull failed');
    } finally {
      setIsPulling(false);
      // A failed pull records its error in the status.
      void mutateStatus();
    }
  };

  const handleRefresh = async () => {
    setIsRefreshing(true);
    setRefreshKey((key) => key + 1);
    try {
      await mutateStatus();
    } finally {
      setIsRefreshing(false);
    }
  };

  // Files left out of a publish stay out of the next one.
  const publishSucceeded = (published: string[]) => {
    setSelectedItems((prev) => {
      const next = new Set(prev);
      for (const id of published) next.delete(id);
      return next;
    });
    void mutateStatus();
  };

  const handlePublishItem = async (itemId: string, force: boolean) => {
    setIsPublishing(true);
    try {
      const response = await client.POST('/sync/items/{itemId}/publish', {
        params: { path: { itemId }, query: { remoteNode } },
        body: {
          message: itemMessage.trim() || ts('Update {item}', { item: itemId }),
          force,
        },
      });
      if (response.error) {
        showError(response.error.message || 'Publish failed');
        return;
      }
      showToast(ts('Published {item}', { item: itemId }));
      setPublishTarget(null);
      setItemMessage('');
      publishSucceeded([itemId]);
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Publish failed');
    } finally {
      setIsPublishing(false);
    }
  };

  const handlePublishSelected = async () => {
    if (publishableSelectedIds.length === 0 || isPublishing) return;
    setIsPublishing(true);
    const draft = commitMessage;
    try {
      const response = await client.POST('/sync/publish-all', {
        params: { query: { remoteNode } },
        body: {
          message: draft.trim() || batchMessage,
          itemIds: selectedEditIds,
          ...(selectedDeletionIds.length > 0 && {
            deleteItemIds: selectedDeletionIds,
          }),
        },
      });
      if (response.error) {
        showError(response.error.message || 'Publish failed');
        return;
      }
      // A batch publishes what it can; the files that failed stay selected.
      const published = [
        ...(response.data?.synced ?? []),
        ...(response.data?.deleted ?? []),
      ];
      const failures = response.data?.errors ?? [];
      if (published.length > 0) {
        showToast(
          ts(
            published.length === 1
              ? 'Published {count} item'
              : 'Published {count} items',
            { count: published.length }
          )
        );
        // A message typed while the publish ran is for the next one.
        setCommitMessage((current) => (current === draft ? '' : current));
      }
      if (failures.length > 0) {
        showError(
          ts('Some files were not published'),
          undefined,
          undefined,
          failures.map(({ itemId, message }) =>
            itemId ? `${itemId}: ${message}` : message
          )
        );
      }
      publishSucceeded(published);
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Publish failed');
    } finally {
      setIsPublishing(false);
    }
  };

  const handleDiscard = async (itemId: string) => {
    try {
      const response = await client.POST('/sync/items/{itemId}/discard', {
        params: { path: { itemId }, query: { remoteNode } },
      });
      if (response.error) {
        showError(response.error.message || 'Discard failed');
      } else {
        showToast(ts('Discarded changes to {item}', { item: itemId }));
        mutateStatus();
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Discard failed');
    }
  };

  const handleSettingsSaved = (saved: SyncConfigResponse) => {
    // The saved settings, so that a dialog opened at once starts from them.
    void mutateConfig(saved);
    setEditingSettings(false);
    void mutateStatus();
    if (saved.warnings?.length) {
      showError(
        saved.warnings.join('\n'),
        undefined,
        ts('The settings are saved, with a warning')
      );
    } else {
      showToast(ts('Git sync settings saved'));
    }
  };

  const itemActions: SyncItemActions = {
    canWrite,
    pushEnabled,
    onPublish: (itemId) => {
      setItemMessage('');
      setPublishTarget({
        itemId,
        force: rowByID.get(itemId)?.status === SyncStatus.conflict,
      });
    },
    onDiscard: setRevertItem,
    onForget: setForgetItem,
    onDelete: setDeleteItem,
    onMove: setMoveItem,
    onIgnore: (path, line) => void ignore.handleIgnore(path, line),
    ignoring: ignore.isIgnoring,
  };

  const settingsDialog = isAdmin && (
    <SyncSettingsDialog
      open={editingSettings}
      config={config}
      configError={configError}
      onRetry={() => void mutateConfig()}
      remoteNode={remoteNode}
      namespaceName={namespaceLabel}
      onClose={() => setEditingSettings(false)}
      onSaved={handleSettingsSaved}
    />
  );

  if (!status) {
    return statusError ? (
      <LoadErrorState
        title={ts("Couldn't load Git sync status")}
        error={statusError}
        onRetry={() => void mutateStatus()}
      />
    ) : (
      <PageLoading />
    );
  }

  // Not configured state
  if (!status.enabled) {
    return (
      <>
        <EmptyState
          headingLevel={1}
          icon={<GitBranch />}
          title={ts('Git sync is off for {namespace}', {
            namespace: namespaceLabel,
          })}
          description={
            settingsFromConfig ? (
              <I18nTemplate
                text="{setting} in the server’s {file} or the {variables} environment variables turn Git sync off. Turn it on there, or remove them to set it up here."
                values={{
                  setting: <code className="text-xs">git_sync</code>,
                  file: <code className="text-xs">config.yaml</code>,
                  variables: <code className="text-xs">DAGU_GITSYNC_*</code>,
                }}
              />
            ) : isAdmin ? (
              ts(
                'Sync DAGs and Wiki pages with a Git repository, to pull changes from it and publish edits made here.'
              )
            ) : (
              ts(
                'An admin can sync DAGs and Wiki pages with a Git repository in the Git sync settings.'
              )
            )
          }
          action={
            isAdmin &&
            !settingsFromConfig && (
              <Button onClick={() => setEditingSettings(true)}>
                <Settings className="h-4 w-4" />
                {ts('Set up Git sync')}
              </Button>
            )
          }
        />
        {settingsDialog}
      </>
    );
  }

  const repository = repositoryLabel(status.repository ?? '');
  const lastSyncFailed =
    status.lastSyncStatus === 'error' || status.summary === SyncSummary.error;
  const kindsShown = syncKindFilters.filter(
    (kind) => typeCounts[kind] > 0 || kind === typeFilter
  );

  const sectionActions = (section: SyncStatus) =>
    section === SyncStatus.missing && canWrite ? (
      <div className="flex shrink-0 items-center">
        <IconButton
          size="sm"
          icon={EyeOff}
          label={ts('Stop tracking all missing files')}
          onClick={() => setCleanupModal(true)}
        />
        {pushEnabled && (
          <IconButton
            size="sm"
            tone="destructive"
            icon={Trash2}
            label={ts('Delete all missing files from the repository')}
            onClick={() => setDeleteMissingModal(true)}
          />
        )}
      </div>
    ) : null;

  const listEmpty = (
    <div className="flex h-full flex-col items-center justify-center gap-1 p-6 text-center text-xs text-muted-foreground">
      {syncRows.length === 0 ? (
        <>
          <p className="font-medium text-foreground">
            {ts('No files to sync yet')}
          </p>
          <p>
            {ts(
              'DAGs and Wiki pages made here, and files pulled from the repository, show here.'
            )}
          </p>
        </>
      ) : query ? (
        <p>{ts('No files match “{query}”', { query: searchQuery.trim() })}</p>
      ) : (
        <p>{ts('No files of this type')}</p>
      )}
    </div>
  );

  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <header className="flex flex-wrap items-start justify-between gap-x-6 gap-y-2">
        <div className="min-w-0 space-y-1">
          <h1 className="text-2xl font-semibold tracking-[-0.01em]">
            {ts('Git Sync')}
          </h1>
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
            <span className="inline-flex min-w-0 items-center gap-1.5">
              <FolderGit2 className="size-3.5 shrink-0" aria-hidden />
              {repository.href ? (
                <a
                  href={repository.href}
                  target="_blank"
                  rel="noreferrer"
                  className="truncate font-mono text-foreground underline-offset-2 hover:underline"
                  title={status.repository}
                >
                  {repository.name}
                </a>
              ) : (
                <span
                  className="truncate font-mono text-foreground"
                  title={status.repository}
                >
                  {repository.name}
                </span>
              )}
              {config?.path && (
                <span className="font-mono">
                  /{config.path.replace(/^\/+/, '')}
                </span>
              )}
            </span>
            <span
              className="inline-flex items-center gap-1 font-mono text-foreground"
              title={ts('Branch')}
            >
              <GitBranch
                className="size-3.5 text-muted-foreground"
                aria-hidden
              />
              {status.branch}
            </span>
            {status.lastSyncAt && (
              <span className="inline-flex items-center gap-1">
                <I18nTemplate
                  text="Synced {time}"
                  values={{
                    time: <RelativeTime timestamp={status.lastSyncAt} />,
                  }}
                />
                {status.lastSyncCommit && (
                  <CommitHash hash={status.lastSyncCommit} />
                )}
              </span>
            )}
            {config?.autoSync?.enabled && !!config.autoSync.interval && (
              <span>
                {ts('Pulls every {interval}', {
                  interval: formatInterval(config.autoSync.interval),
                })}
              </span>
            )}
            {!pushEnabled && <span>{ts('Read-only')}</span>}
          </div>
        </div>
        <div className="flex items-center gap-1">
          <IconButton
            icon={RefreshCw}
            label={ts('Refresh status')}
            busy={isRefreshing}
            onClick={() => void handleRefresh()}
          />
          {isAdmin && (
            <IconButton
              icon={Settings}
              label={ts('Git sync settings')}
              onClick={() => setEditingSettings(true)}
            />
          )}
          <Button
            variant="outline"
            size="sm"
            className="ml-1"
            onClick={() => void handlePull()}
            disabled={isPulling || !canWrite}
            title={
              canWrite
                ? ts('Pull from {branch}', { branch: status.branch ?? '' })
                : ts('Write permission required')
            }
          >
            {isPulling ? <Spinner /> : <ArrowDownToLine />}
            {ts('Pull')}
          </Button>
        </div>
      </header>

      {lastSyncFailed && (
        <Banner tone="error" icon={CircleAlert}>
          <p className="font-medium">{ts('The last sync failed')}</p>
          {status.lastError && (
            <p className="mt-0.5 whitespace-pre-wrap break-words font-mono text-[11px] opacity-90">
              {status.lastError}
            </p>
          )}
        </Banner>
      )}
      {status.pendingPath && (
        <Banner tone="info" icon={Info}>
          <I18nTemplate
            text="Switching to the folder {path}. Publishing, deleting and moving wait until a pull of it finishes."
            values={{
              path: <code className="font-mono">{status.pendingPath}</code>,
            }}
          />
        </Banner>
      )}
      {status.newFiles && (
        <Banner tone="info" icon={Info}>
          <NewFilesNotice newFiles={status.newFiles} />
        </Banner>
      )}

      <div className="flex min-h-0 flex-1 overflow-hidden rounded-lg border bg-card">
        <section
          aria-label={ts('Files')}
          className="flex min-h-0 w-full flex-col lg:w-[22rem] lg:shrink-0 lg:border-r xl:w-[26rem]"
        >
          <div className="flex shrink-0 items-center gap-1.5 border-b p-2">
            <div className="relative min-w-0 flex-1">
              <Search
                className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground"
                aria-hidden
              />
              <Input
                ref={searchRef}
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Escape' && searchQuery) {
                    e.preventDefault();
                    setSearchQuery('');
                  }
                }}
                placeholder={ts('Filter files')}
                className="h-7 pl-7 text-xs"
                aria-label={ts('Filter files')}
              />
            </div>
            <Select
              value={typeFilter ?? ALL_KINDS}
              onValueChange={(value) =>
                setTypeFilter(value === ALL_KINDS ? null : (value as SyncKind))
              }
            >
              <SelectTrigger
                size="sm"
                className="h-7 w-auto max-w-[45%] text-xs"
                aria-label={ts('File type')}
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent align="end">
                <SelectItem value={ALL_KINDS}>
                  {ts('All types')}{' '}
                  <span className="tabular-nums text-muted-foreground">
                    {syncRows.length}
                  </span>
                </SelectItem>
                {kindsShown.map((kind) => (
                  <SelectItem key={kind} value={kind}>
                    {ts(syncKindLabels[kind].plural)}{' '}
                    <span className="tabular-nums text-muted-foreground">
                      {typeCounts[kind]}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {status.summary === SyncSummary.synced &&
            syncRows.length > 0 &&
            !query && (
              <p className="flex shrink-0 items-center gap-1.5 border-b px-3 py-2 text-xs text-muted-foreground">
                <CircleCheck className="size-3.5 text-success" aria-hidden />
                {ts('Everything is in sync with {branch}', {
                  branch: status.branch ?? '',
                })}
              </p>
            )}

          <div className="min-h-0 flex-1 overflow-y-auto">
            <SyncItemList
              rows={filteredRows}
              activeId={activeId}
              onActivate={activate}
              selection={
                canPublish
                  ? {
                      selected: selectedItems,
                      onToggle: toggleItem,
                      onToggleMany: toggleItems,
                    }
                  : null
              }
              isExpanded={isExpanded}
              onToggleSection={query ? undefined : toggleSection}
              sectionActions={sectionActions}
              empty={listEmpty}
            />
          </div>

          {canPublish && (hasPublishable || selectedInRows > 0) && (
            <PublishComposer
              publishable={hasPublishable}
              count={publishableSelectedIds.length}
              deletions={selectedDeletionIds.map(
                (id) => rowByID.get(id)?.item.displayName ?? id
              )}
              branch={status.branch ?? ''}
              defaultMessage={batchMessage}
              message={commitMessage}
              onMessageChange={setCommitMessage}
              publishing={isPublishing}
              onPublish={() => void handlePublishSelected()}
              selectedCount={selectedInRows}
              deletableCount={deletableSelectedIds.length}
              onDeleteSelected={() => setBatchDeleteModal(true)}
              onClearSelection={clearSelection}
            />
          )}
          {canWrite && !pushEnabled && (
            <div className="shrink-0 border-t bg-surface-variant/50 px-3 py-2.5 text-xs text-muted-foreground">
              {ts(
                'Publishing is off: this server pulls from the repository and changes nothing in it.'
              )}
              {isAdmin && !settingsFromConfig && (
                <Button
                  variant="link"
                  size="xs"
                  className="h-auto px-1 py-0 text-xs"
                  onClick={() => setEditingSettings(true)}
                >
                  {ts('Turn on publishing')}
                </Button>
              )}
            </div>
          )}
        </section>

        {wide && (
          <section
            aria-label={ts('File')}
            className="hidden min-w-0 flex-1 lg:flex lg:flex-col"
          >
            {activeRow ? (
              <SyncItemPanel
                key={activeRow.itemId}
                row={activeRow}
                remoteNode={remoteNode}
                actions={itemActions}
                refreshKey={refreshKey}
              />
            ) : (
              <div className="flex h-full items-center justify-center p-6 text-center text-xs text-muted-foreground">
                {ts('Select a file to see how it differs from the repository.')}
              </div>
            )}
          </section>
        )}
      </div>

      {settingsDialog}

      {/* A narrow window shows a file in a dialog. */}
      <Dialog
        open={!!dialogRow}
        onOpenChange={(open) => !open && setActiveItem(null)}
      >
        <DialogContent
          hideCloseButton
          className="flex h-[85vh] max-w-5xl flex-col gap-0 overflow-hidden p-0"
        >
          <DialogTitle className="sr-only">{dialogRow?.itemId}</DialogTitle>
          <DialogDescription className="sr-only">
            {ts('How the file differs from the repository')}
          </DialogDescription>
          {dialogRow && (
            <SyncItemPanel
              row={dialogRow}
              remoteNode={remoteNode}
              actions={itemActions}
              refreshKey={refreshKey}
              onClose={() => setActiveItem(null)}
            />
          )}
        </DialogContent>
      </Dialog>

      {/* Publish one item */}
      <Dialog
        open={!!publishTarget}
        onOpenChange={(open) =>
          !open && !isPublishing && setPublishTarget(null)
        }
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="text-base">
              {ts('Publish {item}', { item: publishItem ?? '' })}
            </DialogTitle>
            <DialogDescription className="text-xs">
              {publishConflict
                ? ts(
                    'The repository changed this file too. Publishing replaces its version with the one here.'
                  )
                : ts('Commits the file to {branch} and pushes it.', {
                    branch: status.branch ?? '',
                  })}
            </DialogDescription>
          </DialogHeader>
          <form
            className="space-y-1.5"
            onSubmit={(event) => {
              event.preventDefault();
              if (publishItem && !isPublishing) {
                void handlePublishItem(publishItem, publishConflict);
              }
            }}
          >
            <Label htmlFor="commit-message" className="text-xs">
              {ts('Commit message')}
            </Label>
            <Input
              id="commit-message"
              className="h-8 text-sm"
              placeholder={ts('Update {item}', { item: publishItem ?? '' })}
              value={itemMessage}
              onChange={(e) => setItemMessage(e.target.value)}
              autoFocus
            />
            <DialogFooter className="pt-3">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                disabled={isPublishing}
                onClick={() => setPublishTarget(null)}
              >
                {ts('Cancel')}
              </Button>
              <Button
                type="submit"
                variant={publishConflict ? 'destructive' : 'primary'}
                size="sm"
                disabled={isPublishing}
              >
                {isPublishing ? <Spinner /> : <ArrowUpFromLine />}
                {publishConflict ? ts('Replace and publish') : ts('Publish')}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* Revert Confirmation Modal */}
      <ConfirmModal
        title={ts('Discard changes')}
        buttonText={ts('Discard')}
        initialFocus="cancel"
        visible={!!revertItem}
        dismissModal={() => setRevertItem(null)}
        onSubmit={() => {
          if (revertItem) {
            void handleDiscard(revertItem);
          }
          setRevertItem(null);
        }}
      >
        <p className="text-sm text-muted-foreground">
          <I18nTemplate
            text="Discard local changes to {item}? This cannot be undone."
            values={{
              item: (
                <span className="font-mono font-medium text-foreground">
                  {revertItem}
                </span>
              ),
            }}
          />
        </p>
      </ConfirmModal>

      {/* Forget Dialog */}
      <ForgetDialog
        open={!!forgetItem}
        itemId={forgetItem || ''}
        isForgetting={reconcile.isForgetting}
        onConfirm={async () => {
          if (forgetItem && (await reconcile.handleForget(forgetItem))) {
            setForgetItem(null);
            setActiveItem(null);
          }
        }}
        onCancel={() => setForgetItem(null)}
      />

      {/* Delete Dialog */}
      <DeleteDialog
        open={!!deleteItem}
        itemId={deleteItem || ''}
        itemStatus={
          (deleteItem && rowByID.get(deleteItem)?.status) || SyncStatus.synced
        }
        isDeleting={reconcile.isDeleting}
        onConfirm={async (force) => {
          if (deleteItem && (await reconcile.handleDelete(deleteItem, force))) {
            setDeleteItem(null);
            setActiveItem(null);
          }
        }}
        onCancel={() => setDeleteItem(null)}
      />

      {/* Move Dialog */}
      <MoveDialog
        open={!!moveItem}
        itemId={moveItem || ''}
        itemStatus={
          (moveItem && rowByID.get(moveItem)?.status) || SyncStatus.synced
        }
        isMoving={reconcile.isMoving}
        onConfirm={async (newItemId, message, force) => {
          if (
            moveItem &&
            (await reconcile.handleMove(moveItem, newItemId, message, force))
          ) {
            setMoveItem(null);
            setActiveItem(newItemId);
          }
        }}
        onCancel={() => setMoveItem(null)}
      />

      {/* Cleanup Dialog */}
      <CleanupDialog
        open={cleanupModal}
        missingCount={missingCount}
        isCleaningUp={reconcile.isCleaningUp}
        onConfirm={async () => {
          if (await reconcile.handleCleanup()) {
            setCleanupModal(false);
          }
        }}
        onCancel={() => setCleanupModal(false)}
      />

      {/* Delete Missing Dialog */}
      <DeleteMissingDialog
        open={deleteMissingModal}
        missingCount={missingCount}
        isDeletingMissing={reconcile.isDeletingMissing}
        onConfirm={async (message) => {
          if (await reconcile.handleDeleteMissing(message)) {
            setDeleteMissingModal(false);
          }
        }}
        onCancel={() => setDeleteMissingModal(false)}
      />

      {/* Batch Delete Dialog */}
      <BatchDeleteDialog
        open={batchDeleteModal}
        itemIds={deletableSelectedIds}
        hasModifiedOrConflict={hasModifiedOrConflictInSelection}
        isDeletingBatch={reconcile.isDeletingBatch}
        onConfirm={async (message, force) => {
          if (
            await reconcile.handleDeleteBatch(
              deletableSelectedIds,
              message,
              force
            )
          ) {
            setBatchDeleteModal(false);
            setSelectedItems(new Set());
            userTouchedSelectionRef.current = false;
          }
        }}
        onCancel={() => setBatchDeleteModal(false)}
      />
    </div>
  );
}

/** A notice above the files, in the tone of what it reports. */
function Banner({
  tone,
  icon: Icon,
  children,
}: {
  tone: 'error' | 'info';
  icon: React.ComponentType<{ className?: string }>;
  children: React.ReactNode;
}) {
  return (
    <div
      role={tone === 'error' ? 'alert' : 'status'}
      className={cn(
        'flex shrink-0 items-start gap-2 rounded-md border px-3 py-2 text-xs',
        tone === 'error'
          ? 'border-destructive/30 bg-destructive/10 text-destructive'
          : 'border-info/30 bg-info/10 text-info'
      )}
    >
      <Icon className="mt-px size-3.5 shrink-0" />
      <div className="min-w-0 flex-1">{children}</div>
    </div>
  );
}
