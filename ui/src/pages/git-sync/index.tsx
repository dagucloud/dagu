// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  components,
  SyncConfigResponseSource,
  SyncStatus,
  SyncSummary,
} from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useErrorModal } from '@/components/ui/error-modal';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useSimpleToast } from '@/components/ui/simple-toast';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useCanWriteGitSync, useIsAdmin } from '@/contexts/AuthContext';
import { useProjects } from '@/contexts/ProjectContext';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import dayjs from '@/lib/dayjs';
import { cn } from '@/lib/utils';
import ConfirmModal from '@/components/ui/confirm-dialog';
import {
  Download,
  EyeOff,
  FileCode,
  GitBranch,
  Pencil,
  RefreshCw,
  Settings,
  Trash2,
  Upload,
} from 'lucide-react';
import {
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
import { DiffModal } from './DiffModal';
import { ForgetDialog } from './ForgetDialog';
import { MoveDialog } from './MoveDialog';
import { RowActionMenu } from './RowActionMenu';
import { SyncSettingsDialog } from './SyncSettingsDialog';
import {
  createSyncKindCounts,
  normalizeSyncItemKind,
  parseSyncKind,
  syncKindBadgeClass,
  syncKindFilters,
  syncKindLabels,
  type SyncKind,
} from './sync-kind';
import { useSyncReconcile } from './useSyncReconcile';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';

type SyncStatusResponse = components['schemas']['SyncStatusResponse'];
type SyncConfigResponse = components['schemas']['SyncConfigResponse'];
type SyncItemDiffResponse = components['schemas']['SyncItemDiffResponse'];
type SyncItem = components['schemas']['SyncItem'];
type StatusFilter = 'all' | 'modified' | 'untracked' | 'conflict' | 'missing';
type SyncRow = { itemId: string; item: SyncItem; kind: SyncKind };

const statusFilters: StatusFilter[] = [
  'all',
  'modified',
  'untracked',
  'conflict',
  'missing',
];
function parseStatusFilter(value: string | null): StatusFilter {
  if (
    value === 'all' ||
    value === 'modified' ||
    value === 'untracked' ||
    value === 'conflict' ||
    value === 'missing'
  ) {
    return value;
  }
  return 'all';
}

// Subtle, readable status colors
const summaryConfig: Record<
  SyncSummary,
  { label: string; badgeClass: string }
> = {
  [SyncSummary.synced]: {
    label: 'Synced',
    badgeClass: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400',
  },
  [SyncSummary.pending]: {
    label: 'Unpublished',
    badgeClass: 'bg-amber-500/10 text-amber-700 dark:text-amber-400',
  },
  [SyncSummary.conflict]: {
    label: 'Conflict',
    badgeClass: 'bg-rose-500/10 text-rose-700 dark:text-rose-400',
  },
  [SyncSummary.error]: {
    label: 'Error',
    badgeClass: 'bg-rose-500/10 text-rose-700 dark:text-rose-400',
  },
  [SyncSummary.missing]: {
    label: 'Missing',
    badgeClass: 'bg-slate-500/10 text-slate-700 dark:text-slate-400',
  },
};

// Status configuration for dots
const statusConfig: Record<SyncStatus, { color: string; label: string }> = {
  [SyncStatus.synced]: { color: 'bg-emerald-500', label: 'synced' },
  [SyncStatus.modified]: { color: 'bg-amber-500', label: 'modified' },
  [SyncStatus.untracked]: { color: 'bg-violet-500', label: 'untracked' },
  [SyncStatus.conflict]: { color: 'bg-rose-500', label: 'conflict' },
  [SyncStatus.missing]: { color: 'bg-slate-400', label: 'missing' },
};

function StatusDot({ status }: { status: SyncStatus }) {
  const config = statusConfig[status];
  return (
    <div className="flex items-center gap-1.5">
      <span className={cn('h-2 w-2 rounded-full', config.color)} />
      <span className="text-xs text-muted-foreground">
        <I18nText text={config.label} />
      </span>
    </div>
  );
}

export default function GitSyncPage() {
  const { locale, ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const { setTitle } = appBarContext;
  const client = useClient();
  const canWrite = useCanWriteGitSync();
  const isAdmin = useIsAdmin();
  const { showToast } = useSimpleToast();
  const { showError } = useErrorModal();

  // State
  const [isPulling, setIsPulling] = useState(false);
  const [isPublishing, setIsPublishing] = useState(false);
  const [showConfig, setShowConfig] = useState(false);
  const [editingSettings, setEditingSettings] = useState(false);
  const [publishModal, setPublishModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [publishForce, setPublishForce] = useState(false);
  const [commitMessage, setCommitMessage] = useState('');
  const [diffModal, setDiffModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [diffData, setDiffData] = useState<SyncItemDiffResponse | null>(null);
  const [revertModal, setRevertModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [forgetModal, setForgetModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [deleteModal, setDeleteModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [moveModal, setMoveModal] = useState<{
    open: boolean;
    itemId?: string;
  }>({ open: false });
  const [cleanupModal, setCleanupModal] = useState(false);
  const [deleteMissingModal, setDeleteMissingModal] = useState(false);
  const [batchDeleteModal, setBatchDeleteModal] = useState(false);
  const [selectedDags, setSelectedDags] = useState<Set<string>>(new Set());
  const [searchQuery, setSearchQuery] = useState('');
  const userTouchedSelectionRef = useRef(false);
  const prevPublishableRef = useRef<string>('[]');
  const [searchParams, setSearchParams] = useSearchParams();

  useEffect(() => {
    setTitle('Git Sync');
  }, [setTitle]);

  useEffect(() => {
    if (publishModal.open) {
      setPublishForce(false);
    }
  }, [publishModal.open, publishModal.itemId]);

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
    { refreshInterval: 30000 }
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

  // While projects are on, every project keeps its own git sync settings,
  // which admins change here, unless git_sync in config.yaml sets the
  // default project's.
  const { enabled: projectsOn, project, projects } = useProjects();
  const ownsSyncSettings = projectsOn;
  const canEditSettings = isAdmin && ownsSyncSettings;
  const projectLabel =
    projects.find((p) => p.name === project)?.displayName || project;

  const status = statusData as SyncStatusResponse | undefined;
  const config = configData as SyncConfigResponse | undefined;
  const settingsFromConfig = config?.source === SyncConfigResponseSource.config;

  const reconcile = useSyncReconcile({
    remoteNode,
    onSuccess: () => mutateStatus(),
  });

  const statusFilter = parseStatusFilter(searchParams.get('status'));
  const typeFilter = parseSyncKind(searchParams.get('type'));

  const setFilters = useCallback(
    (next: Partial<{ status: StatusFilter; type: SyncKind }>) => {
      const nextStatus = next.status ?? statusFilter;
      const nextType = next.type ?? typeFilter;
      const params = new URLSearchParams(searchParams);

      if (nextStatus === 'all') {
        params.delete('status');
      } else {
        params.set('status', nextStatus);
      }

      if (nextType === 'dag') {
        params.delete('type');
      } else {
        params.set('type', nextType);
      }

      setSearchParams(params, { replace: true });
    },
    [searchParams, setSearchParams, statusFilter, typeFilter]
  );

  const syncRows = useMemo<SyncRow[]>(
    () =>
      status?.items
        ? status.items.map((item) => ({
            itemId: item.itemId,
            item,
            kind: normalizeSyncItemKind(item.kind),
          }))
        : [],
    [status?.items]
  );
  const deferredSearchQuery = useDeferredValue(searchQuery);

  const publishableKey = useMemo(() => {
    return JSON.stringify(
      syncRows
        .filter(
          ({ item }) =>
            item.status === SyncStatus.modified ||
            item.status === SyncStatus.untracked
        )
        .map(({ itemId }) => itemId)
        .sort()
    );
  }, [syncRows]);

  useEffect(() => {
    userTouchedSelectionRef.current = false;
    prevPublishableRef.current = '[]';
    setSelectedDags(new Set());
  }, [remoteNode]);

  const allKnownItemIds = useMemo(
    () => new Set(syncRows.map(({ itemId }) => itemId)),
    [syncRows]
  );

  // Auto-select publishable items without overriding manual choices on polling.
  useEffect(() => {
    const next = JSON.parse(publishableKey) as string[];
    const prev = JSON.parse(prevPublishableRef.current) as string[];
    const prevSet = new Set(prev);

    setSelectedDags((current) => {
      if (!userTouchedSelectionRef.current) {
        return new Set(next);
      }

      // Keep any currently selected item that still exists.
      const updated = new Set<string>();
      for (const id of current) {
        if (allKnownItemIds.has(id)) {
          updated.add(id);
        }
      }
      // Auto-add newly publishable items.
      for (const id of next) {
        if (!prevSet.has(id)) {
          updated.add(id);
        }
      }
      return updated;
    });

    prevPublishableRef.current = publishableKey;
  }, [publishableKey, allKnownItemIds]);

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
        mutateStatus();
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Pull failed');
    } finally {
      setIsPulling(false);
    }
  };

  const handlePublish = async (itemId?: string, force?: boolean) => {
    setIsPublishing(true);
    try {
      const response = itemId
        ? await client.POST('/sync/items/{itemId}/publish', {
            params: { path: { itemId }, query: { remoteNode } },
            body: {
              message: commitMessage || ts('Update {item}', { item: itemId }),
              force: force || false,
            },
          })
        : await client.POST('/sync/publish-all', {
            params: { query: { remoteNode } },
            body: {
              message: commitMessage || ts('Batch update'),
              itemIds: publishableSelectedIds,
            },
          });

      if (response.error) {
        showError(response.error.message || 'Publish failed');
      } else {
        const syncedCount = response.data?.synced?.length || 0;
        showToast(
          itemId
            ? ts('Published {item}', { item: itemId })
            : ts(
                syncedCount === 1
                  ? 'Published {count} item'
                  : 'Published {count} items',
                { count: syncedCount }
              )
        );
        setPublishModal({ open: false });
        setDiffModal({ open: false });
        setCommitMessage('');
        setPublishForce(false);
        setSelectedDags(new Set());
        userTouchedSelectionRef.current = false;
        mutateStatus();
      }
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
        showToast(`Discarded changes to ${itemId}`);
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

  const settingsDialog = canEditSettings && (
    <SyncSettingsDialog
      open={editingSettings}
      config={config}
      configError={configError}
      onRetry={() => void mutateConfig()}
      remoteNode={remoteNode}
      projectName={projectLabel}
      onClose={() => setEditingSettings(false)}
      onSaved={handleSettingsSaved}
    />
  );

  const handleTestConnection = async () => {
    try {
      const response = await client.POST('/sync/test-connection', {
        params: { query: { remoteNode } },
      });
      if (response.error) {
        showError(response.error.message || 'Connection test failed');
      } else if (response.data?.success) {
        showToast('Connection successful', { variant: 'info' });
      } else {
        showError(response.data?.error || 'Connection test failed');
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Connection test failed');
    }
  };

  const handleViewDiff = async (itemId: string) => {
    // Fetch data first, then open modal
    try {
      const response = await client.GET('/sync/items/{itemId}/diff', {
        params: { path: { itemId }, query: { remoteNode } },
      });
      if (response.data) {
        setDiffData(response.data);
        setDiffModal({ open: true, itemId });
      }
    } catch (err) {
      showError(err instanceof Error ? err.message : 'Failed to load diff');
    }
  };

  const filteredRows = useMemo(
    () =>
      syncRows.filter(({ itemId, item, kind }) => {
        const typeMatches = kind === typeFilter;
        const statusMatches =
          statusFilter === 'all' || item.status === statusFilter;
        const normalizedQuery = deferredSearchQuery.trim().toLowerCase();
        const searchMatches =
          normalizedQuery === '' ||
          itemId.toLowerCase().includes(normalizedQuery) ||
          item.displayName.toLowerCase().includes(normalizedQuery);
        return typeMatches && statusMatches && searchMatches;
      }),
    [syncRows, typeFilter, statusFilter, deferredSearchQuery]
  );

  const allVisibleItemIDs = useMemo(
    () => filteredRows.map(({ itemId }) => itemId),
    [filteredRows]
  );

  const allVisibleSelected = useMemo(
    () =>
      allVisibleItemIDs.length > 0 &&
      allVisibleItemIDs.every((id) => selectedDags.has(id)),
    [allVisibleItemIDs, selectedDags]
  );

  const handleToggleSelectAll = useCallback(() => {
    userTouchedSelectionRef.current = true;
    setSelectedDags((prev) => {
      const next = new Set(prev);
      if (allVisibleSelected) {
        for (const id of allVisibleItemIDs) next.delete(id);
      } else {
        for (const id of allVisibleItemIDs) next.add(id);
      }
      return next;
    });
  }, [allVisibleSelected, allVisibleItemIDs]);

  const handleToggleItem = useCallback((itemId: string) => {
    userTouchedSelectionRef.current = true;
    setSelectedDags((prev) => {
      const next = new Set(prev);
      if (next.has(itemId)) next.delete(itemId);
      else next.add(itemId);
      return next;
    });
  }, []);

  const typeCounts = useMemo(() => {
    const counts = createSyncKindCounts();
    for (const { kind } of syncRows) {
      counts[kind] += 1;
    }
    return counts;
  }, [syncRows]);

  const statusCounts = useMemo(() => {
    const counts: Record<StatusFilter, number> = {
      all: 0,
      modified: 0,
      untracked: 0,
      conflict: 0,
      missing: 0,
    };

    for (const { item, kind } of syncRows) {
      if (kind !== typeFilter) continue;
      counts.all += 1;
      if (item.status === SyncStatus.modified) counts.modified += 1;
      if (item.status === SyncStatus.untracked) counts.untracked += 1;
      if (item.status === SyncStatus.conflict) counts.conflict += 1;
      if (item.status === SyncStatus.missing) counts.missing += 1;
    }

    return counts;
  }, [syncRows, typeFilter]);

  const rowByID = useMemo(
    () => new Map(syncRows.map((row) => [row.itemId, row] as const)),
    [syncRows]
  );

  // Deletable items from the current selection exclude untracked entries.
  const deletableSelectedIds = useMemo(
    () =>
      Array.from(selectedDags).filter((id) => {
        const row = rowByID.get(id);
        return row && row.item.status !== SyncStatus.untracked;
      }),
    [selectedDags, rowByID]
  );

  const hasModifiedOrConflictInSelection = useMemo(
    () =>
      deletableSelectedIds.some((id) => {
        const row = rowByID.get(id);
        return (
          row &&
          (row.item.status === SyncStatus.modified ||
            row.item.status === SyncStatus.conflict)
        );
      }),
    [deletableSelectedIds, rowByID]
  );

  // Publishable items from the current selection.
  const publishableSelectedIds = useMemo(
    () =>
      Array.from(selectedDags).filter((id) => {
        const row = rowByID.get(id);
        return (
          row &&
          (row.item.status === SyncStatus.modified ||
            row.item.status === SyncStatus.untracked)
        );
      }),
    [selectedDags, rowByID]
  );

  const publishableSelectedCount = publishableSelectedIds.length;
  const publishItemStatus = publishModal.itemId
    ? rowByID.get(publishModal.itemId)?.item.status
    : undefined;
  const canForcePublish = publishItemStatus === SyncStatus.conflict;

  const selectedCounts = useMemo(() => {
    const counts = createSyncKindCounts();
    for (const itemID of selectedDags) {
      const row = rowByID.get(itemID);
      if (row) counts[row.kind] += 1;
    }
    return {
      ...counts,
      total: syncKindFilters.reduce((sum, kind) => sum + counts[kind], 0),
    };
  }, [selectedDags, rowByID]);

  const emptyStateMessage = useMemo(() => {
    const typeLabel = ts(syncKindLabels[typeFilter].plural);
    const statusLabel = ts(
      statusFilter.charAt(0).toUpperCase() + statusFilter.slice(1)
    );
    if (searchQuery.trim()) {
      if (statusFilter === 'all') {
        return ts('No {type} matching "{query}"', {
          type: typeLabel,
          query: searchQuery.trim(),
        });
      }
      return ts('No {type} with {status} status matching "{query}"', {
        type: typeLabel,
        status: statusLabel,
        query: searchQuery.trim(),
      });
    }
    if (statusFilter === 'all') {
      return ts('No {type}', { type: typeLabel });
    }
    return ts('No {type} with {status} status', {
      type: typeLabel,
      status: statusLabel,
    });
  }, [searchQuery, statusFilter, ts, typeFilter]);

  const selectedCountText = useMemo(
    () =>
      syncKindFilters
        .filter((kind) => selectedCounts[kind] > 0)
        .map((kind) => {
          const count = selectedCounts[kind];
          const label =
            count === 1
              ? syncKindLabels[kind].selectionSingular
              : syncKindLabels[kind].selectionPlural;
          return ts('{count} {type}', {
            count,
            type: ts(label),
          });
        })
        .join(', '),
    [selectedCounts, ts]
  );

  const missingCount = status?.counts?.missing || 0;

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
  if (!status.enabled && ownsSyncSettings) {
    return (
      <>
        <EmptyState
          headingLevel={1}
          icon={<GitBranch />}
          title={ts('Git sync is off for {project}', {
            project: projectLabel,
          })}
          description={
            settingsFromConfig ? (
              <I18nTemplate
                text="{setting} in the server’s {file} turns Git sync off for this project. Turn it on there, or remove {setting} from it to set it up here."
                values={{
                  setting: <code className="text-xs">git_sync</code>,
                  file: <code className="text-xs">config.yaml</code>,
                }}
              />
            ) : canEditSettings ? (
              ts(
                'Sync the DAGs and Wiki pages of this project with a Git repository, to pull changes from it and publish edits made here.'
              )
            ) : (
              ts(
                'An admin can sync the DAGs and Wiki pages of this project with a Git repository in its Git sync settings.'
              )
            )
          }
          action={
            canEditSettings &&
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
  if (!status.enabled) {
    return (
      <EmptyState
        headingLevel={1}
        icon={<GitBranch />}
        title={<I18nText text={'Git sync is not configured'} />}
        description={
          <I18nText
            text={
              'Git sync allows you to synchronize workflow definitions and Wiki pages with a remote Git repository. Configure it in your server settings.'
            }
          />
        }
      />
    );
  }

  return (
    <div className="flex flex-col gap-4 pb-8">
      {/* Compact Header */}
      <div className="flex items-center justify-between py-2">
        <div className="flex items-center gap-4">
          <h1 className="text-2xl font-semibold tracking-[-0.01em]">
            <I18nText text={'Git Sync'} />
          </h1>
          <span className="text-xs text-muted-foreground font-mono">
            {status?.repository}:{status?.branch}
          </span>
          {status?.summary && (
            <span
              className={cn(
                'text-xs px-2 py-0.5 rounded',
                summaryConfig[status.summary]?.badgeClass
              )}
            >
              <I18nText text={summaryConfig[status.summary]?.label ?? ''} />
            </span>
          )}
        </div>
        <div className="flex items-center gap-1">
          <Button
            variant="ghost"
            size="sm"
            className="h-8 w-8 p-0"
            onClick={handlePull}
            disabled={isPulling || !canWrite}
            title={ts(
              !canWrite ? 'Write permission required' : 'Pull from remote'
            )}
          >
            {isPulling ? (
              <RefreshCw className="h-4 w-4 animate-spin" />
            ) : (
              <Download className="h-4 w-4" />
            )}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            className="h-8 w-8 p-0"
            onClick={() => setPublishModal({ open: true })}
            disabled={
              publishableSelectedCount === 0 ||
              !config?.pushEnabled ||
              !canWrite
            }
            title={
              !canWrite
                ? ts('Write permission required')
                : !config?.pushEnabled
                  ? ts('Push disabled in read-only mode')
                  : ts('Publish {count} selected', {
                      count: publishableSelectedCount,
                    })
            }
          >
            <Upload className="h-4 w-4" />
          </Button>
          {deletableSelectedIds.length > 0 &&
            config?.pushEnabled &&
            canWrite && (
              <Button
                variant="ghost"
                size="sm"
                className="h-8 px-2 text-xs text-destructive hover:text-destructive"
                onClick={() => setBatchDeleteModal(true)}
                title={ts('Delete {count} selected', {
                  count: deletableSelectedIds.length,
                })}
              >
                <Trash2 className="h-4 w-4 mr-1" />
                <I18nText text={'Delete ('} />
                {deletableSelectedIds.length})
              </Button>
            )}
          {missingCount > 0 && canWrite && (
            <I18nProps>
              <Button
                variant="ghost"
                size="sm"
                className="h-8 px-2 text-xs"
                onClick={() => setCleanupModal(true)}
                title="Remove missing items from sync tracking"
              >
                <EyeOff className="h-4 w-4 mr-1" />
                <I18nText text={'Cleanup'} />
              </Button>
            </I18nProps>
          )}
          {missingCount > 0 && config?.pushEnabled && canWrite && (
            <I18nProps>
              <Button
                variant="ghost"
                size="sm"
                className="h-8 px-2 text-xs text-destructive hover:text-destructive"
                onClick={() => setDeleteMissingModal(true)}
                title="Delete all missing items from remote repository"
              >
                <Trash2 className="h-4 w-4 mr-1" />
                <I18nText text={'Delete missing'} />
              </Button>
            </I18nProps>
          )}
          <I18nProps>
            <Button
              variant="ghost"
              size="sm"
              className="h-8 w-8 p-0"
              onClick={async () => {
                await mutateStatus();
                showToast('Status refreshed');
              }}
              title="Refresh status"
            >
              <RefreshCw className="h-4 w-4" />
            </Button>
          </I18nProps>
          <I18nProps>
            <Button
              variant="ghost"
              size="sm"
              className="h-8 w-8 p-0"
              onClick={() => setShowConfig(true)}
              title="Configuration"
            >
              <Settings className="h-4 w-4" />
            </Button>
          </I18nProps>
        </div>
      </div>

      {/* Filter Controls */}
      <div className="flex items-center justify-between gap-2">
        <div className="inline-flex items-center rounded-md border border-border/60 bg-card p-0.5 text-xs">
          {syncKindFilters.map((kind) => (
            <button
              key={kind}
              type="button"
              onClick={() => setFilters({ type: kind })}
              className={cn(
                'px-2.5 py-1 rounded transition-colors',
                typeFilter === kind
                  ? 'bg-muted text-foreground'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              <I18nText text={syncKindLabels[kind].plural} /> (
              {typeCounts[kind]})
            </button>
          ))}
        </div>
        <div className="w-full max-w-sm">
          <I18nProps>
            <Input
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              placeholder="Search items..."
              className="h-8 text-xs"
              aria-label="Search git sync items"
            />
          </I18nProps>
        </div>
        {selectedCounts.total > 0 && (
          <span className="text-xs text-muted-foreground">
            <I18nText text={'Selected:'} /> {selectedCountText}
          </span>
        )}
      </div>

      <I18nProps>
        <div
          className="flex items-center gap-1 text-xs border-b border-border/40"
          role="tablist"
          aria-label="Filter items by status"
        >
          {statusFilters.map((f, index) => (
            <button
              key={f}
              role="tab"
              aria-selected={statusFilter === f}
              tabIndex={statusFilter === f ? 0 : -1}
              onClick={() => setFilters({ status: f })}
              onKeyDown={(e) => {
                if (e.key === 'ArrowRight') {
                  e.preventDefault();
                  const nextFilter =
                    statusFilters[(index + 1) % statusFilters.length];
                  if (nextFilter) setFilters({ status: nextFilter });
                } else if (e.key === 'ArrowLeft') {
                  e.preventDefault();
                  const prevFilter =
                    statusFilters[
                      (index - 1 + statusFilters.length) % statusFilters.length
                    ];
                  if (prevFilter) setFilters({ status: prevFilter });
                }
              }}
              className={cn(
                'px-3 py-1.5 border-b-2 -mb-px transition-colors focus:outline-none',
                statusFilter === f
                  ? 'border-foreground text-foreground'
                  : 'border-transparent text-muted-foreground hover:text-foreground'
              )}
            >
              <I18nText text={f.charAt(0).toUpperCase() + f.slice(1)} /> (
              {statusCounts[f]})
            </button>
          ))}
        </div>
      </I18nProps>

      {/* Items Table */}
      <div className="bg-card border border-border rounded-md overflow-hidden shadow-sm">
        <Table className="text-xs [&_table]:table-fixed">
          <TableHeader>
            <TableRow>
              <TableHead className="w-8">
                {allVisibleItemIDs.length > 0 && (
                  <Checkbox
                    checked={allVisibleSelected}
                    onCheckedChange={handleToggleSelectAll}
                    aria-label={ts('Select all {type}', {
                      type: ts(syncKindLabels[typeFilter].plural),
                    })}
                  />
                )}
              </TableHead>
              <TableHead>
                <I18nText text={'Item'} />
              </TableHead>
              <TableHead className="w-24">
                <I18nText text={'Status'} />
              </TableHead>
              <TableHead className="w-28">
                <I18nText text={'Synced'} />
              </TableHead>
              <TableHead className="w-28">
                <span className="sr-only">
                  <I18nText text={'Actions'} />
                </span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {filteredRows.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={5}
                  className="text-center text-muted-foreground py-8 text-xs"
                >
                  {emptyStateMessage}
                </TableCell>
              </TableRow>
            ) : (
              filteredRows.map(({ itemId, item, kind }) => (
                <TableRow
                  key={itemId}
                  className="h-9 cursor-pointer hover:bg-muted/50"
                  onClick={() => handleViewDiff(itemId)}
                >
                  <TableCell onClick={(e) => e.stopPropagation()}>
                    <Checkbox
                      checked={selectedDags.has(itemId)}
                      onCheckedChange={() => handleToggleItem(itemId)}
                      aria-label={`Select ${itemId}`}
                    />
                  </TableCell>
                  <TableCell className="max-w-0 overflow-hidden">
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span
                        className="font-mono truncate"
                        title={item.displayName}
                      >
                        {item.displayName}
                      </span>
                      {syncKindBadgeClass[kind] && (
                        <span
                          className={cn(
                            'text-[10px] px-1 py-0 rounded',
                            syncKindBadgeClass[kind]
                          )}
                        >
                          <I18nText text={syncKindLabels[kind].badge} />
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <StatusDot status={item.status} />
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {item.lastSyncedAt
                      ? dayjs(item.lastSyncedAt)
                          .locale(locale === 'zh-CN' ? 'zh-cn' : locale)
                          .fromNow()
                      : '-'}
                  </TableCell>
                  <TableCell onClick={(e) => e.stopPropagation()}>
                    <div className="flex items-center justify-end gap-0.5">
                      <I18nProps>
                        <Button
                          variant="ghost"
                          size="sm"
                          className="h-6 w-6 p-0"
                          onClick={() => handleViewDiff(itemId)}
                          title="View diff"
                        >
                          <FileCode className="h-3 w-3" />
                        </Button>
                      </I18nProps>
                      {(item.status === SyncStatus.modified ||
                        item.status === SyncStatus.untracked ||
                        item.status === SyncStatus.conflict) &&
                        config?.pushEnabled &&
                        canWrite && (
                          <I18nProps>
                            <Button
                              variant="ghost"
                              size="sm"
                              className="h-6 w-6 p-0"
                              onClick={() =>
                                setPublishModal({ open: true, itemId })
                              }
                              title="Publish"
                            >
                              <Upload className="h-3 w-3" />
                            </Button>
                          </I18nProps>
                        )}
                      {item.status === SyncStatus.missing &&
                        config?.pushEnabled &&
                        canWrite && (
                          <I18nProps>
                            <Button
                              variant="ghost"
                              size="sm"
                              className="h-6 w-6 p-0 text-muted-foreground hover:text-rose-600"
                              onClick={() =>
                                setDeleteModal({ open: true, itemId })
                              }
                              title="Delete from remote"
                            >
                              <Trash2 className="h-3 w-3" />
                            </Button>
                          </I18nProps>
                        )}
                      {(item.status === SyncStatus.modified ||
                        item.status === SyncStatus.conflict) &&
                        canWrite && (
                          <I18nProps>
                            <Button
                              variant="ghost"
                              size="sm"
                              className="h-6 w-6 p-0 text-muted-foreground hover:text-rose-600"
                              onClick={() =>
                                setRevertModal({ open: true, itemId })
                              }
                              title="Discard"
                            >
                              <Trash2 className="h-3 w-3" />
                            </Button>
                          </I18nProps>
                        )}
                      <RowActionMenu
                        itemId={itemId}
                        status={item.status}
                        pushEnabled={!!config?.pushEnabled}
                        canWrite={canWrite}
                        onForget={(id) =>
                          setForgetModal({ open: true, itemId: id })
                        }
                        onDelete={(id) =>
                          setDeleteModal({ open: true, itemId: id })
                        }
                        onMove={(id) =>
                          setMoveModal({ open: true, itemId: id })
                        }
                      />
                    </div>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>

      {/* Configuration Modal */}
      <Dialog open={showConfig} onOpenChange={setShowConfig}>
        <DialogContent className="sm:max-w-sm">
          <div className="space-y-3 text-sm">
            <div>
              <span className="text-muted-foreground text-xs">
                <I18nText text={'Repository'} />
              </span>
              <div className="font-mono text-xs mt-0.5 select-all overflow-x-auto whitespace-nowrap scrollbar-thin">
                {config?.repository || '-'}
              </div>
            </div>
            <div className="flex justify-between">
              <span className="text-muted-foreground">
                <I18nText text={'Branch'} />
              </span>
              <span className="font-mono text-xs">{config?.branch || '-'}</span>
            </div>
            <div className="flex justify-between">
              <span className="text-muted-foreground">
                <I18nText text={'Push'} />
              </span>
              <span className="text-xs">
                {config?.pushEnabled ? (
                  <I18nText text={'Enabled'} />
                ) : (
                  <I18nText text={'Disabled'} />
                )}
              </span>
            </div>
            <div className="flex justify-between">
              <span className="text-muted-foreground">
                <I18nText text={'Auto-sync'} />
              </span>
              <span className="text-xs">
                {config?.autoSync?.enabled ? (
                  ts('Every {count} seconds', {
                    count: config.autoSync.interval || 300,
                  })
                ) : (
                  <I18nText text="Off" />
                )}
              </span>
            </div>
            <div className="flex justify-between">
              <span className="text-muted-foreground">
                <I18nText text={'Last Sync'} />
              </span>
              <span className="text-xs">
                {status?.lastSyncAt ? (
                  dayjs(status.lastSyncAt).format('MMM D, HH:mm')
                ) : (
                  <I18nText text={'Never'} />
                )}
              </span>
            </div>
            {canEditSettings && (
              <Button
                variant="outline"
                size="sm"
                className="w-full mt-2"
                onClick={() => {
                  setShowConfig(false);
                  setEditingSettings(true);
                }}
              >
                <Pencil className="h-4 w-4" />
                {ts('Edit settings')}
              </Button>
            )}
            {isAdmin && (
              <Button
                variant="outline"
                size="sm"
                className="w-full mt-2"
                onClick={handleTestConnection}
              >
                <I18nText text={'Test connection'} />
              </Button>
            )}
          </div>
        </DialogContent>
      </Dialog>
      {settingsDialog}

      {/* Publish Modal */}
      <Dialog
        open={publishModal.open}
        onOpenChange={(open) => {
          setPublishModal({ open });
          if (!open) {
            setPublishForce(false);
          }
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="text-base">
              {publishModal.itemId
                ? ts('Publish {item}', { item: publishModal.itemId })
                : ts('Publish {count} selected', {
                    count: publishableSelectedCount,
                  })}
            </DialogTitle>
            <DialogDescription className="text-xs">
              <I18nText text={'Enter a commit message for this change.'} />
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1.5">
              <Label htmlFor="commit-message" className="text-xs">
                <I18nText text={'Commit Message'} />
              </Label>
              <I18nProps>
                <Input
                  id="commit-message"
                  className="h-8 text-sm"
                  placeholder={
                    publishModal.itemId
                      ? ts('Update {item}', { item: publishModal.itemId })
                      : ts('Batch update')
                  }
                  value={commitMessage}
                  onChange={(e) => setCommitMessage(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && !isPublishing) {
                      e.preventDefault();
                      handlePublish(publishModal.itemId, publishForce);
                    }
                  }}
                />
              </I18nProps>
            </div>
            {canForcePublish && (
              <div className="flex items-center gap-2">
                <Checkbox
                  id="publish-force"
                  checked={publishForce}
                  onCheckedChange={(checked) =>
                    setPublishForce(checked === true)
                  }
                />
                <Label htmlFor="publish-force" className="text-xs">
                  <I18nText text={'Force publish (override conflict)'} />
                </Label>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                setPublishModal({ open: false });
                setPublishForce(false);
              }}
            >
              <I18nText text={'Cancel'} />
            </Button>
            <Button
              size="sm"
              onClick={() => handlePublish(publishModal.itemId, publishForce)}
              disabled={isPublishing}
            >
              {isPublishing ? (
                <>
                  <RefreshCw className="h-3.5 w-3.5 mr-1 animate-spin" />
                  <I18nText text={'Publishing...'} />
                </>
              ) : (
                <>
                  <Upload className="h-3.5 w-3.5 mr-1" />
                  <I18nText text={'Publish'} />
                </>
              )}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Diff Modal */}
      <DiffModal
        open={diffModal.open}
        onOpenChange={(open) => setDiffModal({ open })}
        dagId={diffModal.itemId || ''}
        status={diffData?.status}
        binary={diffData?.binary}
        localSize={diffData?.localSize}
        remoteSize={diffData?.remoteSize}
        localContent={diffData?.localContent}
        remoteContent={diffData?.remoteContent}
        remoteCommit={diffData?.remoteCommit}
        remoteAuthor={diffData?.remoteAuthor}
        remoteDeleted={diffData?.remoteDeleted}
        localExecutable={diffData?.localExecutable}
        remoteExecutable={diffData?.remoteExecutable}
        canPublish={
          canWrite &&
          config?.pushEnabled &&
          (diffData?.status === SyncStatus.modified ||
            diffData?.status === SyncStatus.untracked ||
            diffData?.status === SyncStatus.conflict)
        }
        canRevert={
          canWrite &&
          (diffData?.status === SyncStatus.modified ||
            diffData?.status === SyncStatus.conflict)
        }
        onPublish={() => {
          setPublishModal({ open: true, itemId: diffModal.itemId });
        }}
        onRevert={() => {
          if (diffModal.itemId) {
            setRevertModal({ open: true, itemId: diffModal.itemId });
          }
        }}
        onForget={
          diffData?.status === SyncStatus.missing &&
          canWrite &&
          diffModal.itemId
            ? () => setForgetModal({ open: true, itemId: diffModal.itemId })
            : undefined
        }
        onDelete={
          diffData?.status === SyncStatus.missing &&
          canWrite &&
          config?.pushEnabled &&
          diffModal.itemId
            ? () => setDeleteModal({ open: true, itemId: diffModal.itemId })
            : undefined
        }
        isForgetting={reconcile.isForgetting}
        isDeleting={reconcile.isDeleting}
      />

      {/* Revert Confirmation Modal */}
      <I18nProps>
        <ConfirmModal
          title="Discard Changes"
          buttonText="Discard"
          visible={revertModal.open}
          dismissModal={() => setRevertModal({ open: false })}
          onSubmit={() => {
            if (revertModal.itemId) {
              handleDiscard(revertModal.itemId);
            }
            setRevertModal({ open: false });
            setDiffModal({ open: false });
          }}
        >
          <p className="text-sm text-muted-foreground">
            <I18nTemplate
              text="Discard local changes to {item}? This cannot be undone."
              values={{
                item: (
                  <span className="font-mono font-medium text-foreground">
                    {revertModal.itemId}
                  </span>
                ),
              }}
            />
          </p>
        </ConfirmModal>
      </I18nProps>

      {/* Forget Dialog */}
      <ForgetDialog
        open={forgetModal.open}
        itemId={forgetModal.itemId || ''}
        isForgetting={reconcile.isForgetting}
        onConfirm={async () => {
          if (
            forgetModal.itemId &&
            (await reconcile.handleForget(forgetModal.itemId))
          ) {
            setForgetModal({ open: false });
            setDiffModal({ open: false });
          }
        }}
        onCancel={() => setForgetModal({ open: false })}
      />

      {/* Delete Dialog */}
      <DeleteDialog
        open={deleteModal.open}
        itemId={deleteModal.itemId || ''}
        itemStatus={
          deleteModal.itemId
            ? rowByID.get(deleteModal.itemId)?.item.status || SyncStatus.synced
            : SyncStatus.synced
        }
        isDeleting={reconcile.isDeleting}
        onConfirm={async (force) => {
          if (
            deleteModal.itemId &&
            (await reconcile.handleDelete(deleteModal.itemId, force))
          ) {
            setDeleteModal({ open: false });
            setDiffModal({ open: false });
          }
        }}
        onCancel={() => setDeleteModal({ open: false })}
      />

      {/* Move Dialog */}
      <MoveDialog
        open={moveModal.open}
        itemId={moveModal.itemId || ''}
        itemStatus={
          moveModal.itemId
            ? rowByID.get(moveModal.itemId)?.item.status || SyncStatus.synced
            : SyncStatus.synced
        }
        isMoving={reconcile.isMoving}
        onConfirm={async (newItemId, message, force) => {
          if (
            moveModal.itemId &&
            (await reconcile.handleMove(
              moveModal.itemId,
              newItemId,
              message,
              force
            ))
          ) {
            setMoveModal({ open: false });
          }
        }}
        onCancel={() => setMoveModal({ open: false })}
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
            setSelectedDags(new Set());
            userTouchedSelectionRef.current = false;
          }
        }}
        onCancel={() => setBatchDeleteModal(false)}
      />
    </div>
  );
}
