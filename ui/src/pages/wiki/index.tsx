// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronLeft } from 'lucide-react';
import { useCallback, useContext, useEffect, useRef, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import {
  PathsWikiGetParametersQueryOrder,
  PathsWikiGetParametersQuerySort,
} from '@/api/v1/schema';
import SplitLayout from '@/components/SplitLayout';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useAuth, useCanWrite } from '@/contexts/AuthContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import {
  WikiPageTabProvider,
  useWikiPageTabContext,
} from '@/contexts/WikiPageTabContext';
import { UnsavedChangesProvider } from '@/contexts/UnsavedChangesContext';
import { useUserPreferences } from '@/contexts/UserPreference';
import { CockpitToolbar } from '@/features/cockpit/components/CockpitToolbar';
import { useClient, useQuery } from '@/hooks/api';
import { useIsMobile } from '@/hooks/useIsMobile';
import { useWikiTreeSSE } from '@/hooks/useWikiTreeSSE';
import { sseFallbackOptions, useSSECacheSync } from '@/hooks/useSSECacheSync';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { CreateWikiPageModal } from './components/CreateWikiPageModal';
import WikiPageTabEditorPanel from './components/WikiPageTabEditorPanel';
import WikiTreeSidebar from './components/WikiTreeSidebar';
import { RenameWikiPageModal } from './components/RenameWikiPageModal';
import { WIKI_SSE_FALLBACK_INTERVAL_MS } from './lib/wiki-page-polling';
import { encodeWikiPagePathForURL } from './lib/wiki-page-path';
import { normalizeWikiPagePathFromURL } from './lib/wiki-page-url';
import { useWikiPageMutations } from './hooks/useWikiPageMutations';
import type { ContextAction } from './components/WikiPageTreeNode';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';

function titleFromPath(wikiPagePath: string): string {
  const segments = wikiPagePath.split('/');
  return segments[segments.length - 1] || wikiPagePath;
}

function safeDecodeURIComponent(value: string): string | null {
  try {
    return decodeURIComponent(value);
  } catch {
    return null;
  }
}

function WikiContent() {
  const { ts } = useI18n();
  const appBarContext = useContext(AppBarContext);
  const { setTitle } = appBarContext;
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const navigate = useNavigate();
  const location = useLocation();
  const client = useClient();
  const { showToast } = useSimpleToast();
  const isMobile = useIsMobile();

  const canWrite = useCanWrite();

  const { tabs, activeTabId, openWikiPage } = useWikiPageTabContext();

  // Mobile view state
  const [mobileView, setMobileView] = useState<'tree' | 'editor'>('tree');

  // Active page content for outline panel
  const [activeWikiPageContent, setActiveWikiPageContent] = useState<
    string | null
  >(null);

  // Clear stale content when switching tabs so the outline panel doesn't show old headings
  useEffect(() => {
    setActiveWikiPageContent(null);
  }, [activeTabId]);

  // Modal state
  const [createModalOpen, setCreateModalOpen] = useState(false);
  const [createParentDir, setCreateParentDir] = useState('');
  const [createLoading, setCreateLoading] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const [renameModalOpen, setRenameModalOpen] = useState(false);
  const [renameWikiPagePath, setRenameWikiPagePath] = useState('');
  const [renameLoading, setRenameLoading] = useState(false);
  const [renameError, setRenameError] = useState<string | null>(null);

  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(false);
  const [deleteWikiPagePath, setDeleteWikiPagePath] = useState('');
  const [deleteWikiPageTitle, setDeleteWikiPageTitle] = useState('');

  // Batch delete state
  const [batchDeletePaths, setBatchDeletePaths] = useState<string[]>([]);
  const [batchDeleteConfirmOpen, setBatchDeleteConfirmOpen] = useState(false);

  // Sort preferences
  const { preferences, updatePreference } = useUserPreferences();
  const { wikiSortField, wikiSortOrder } = preferences;
  const sort = wikiSortField as PathsWikiGetParametersQuerySort;
  const order = wikiSortOrder as PathsWikiGetParametersQueryOrder;

  const wikiTreeSSE = useWikiTreeSSE({
    sort,
    order,
    remoteNode,
  });

  const {
    data: treeData,
    mutate,
    error: treeError,
    isLoading: treeIsLoading,
  } = useQuery(
    '/wiki',
    {
      params: {
        query: {
          remoteNode,
          perPage: 200,
          sort,
          order,
        },
      },
    },
    {
      ...sseFallbackOptions(wikiTreeSSE, WIKI_SSE_FALLBACK_INTERVAL_MS),
      revalidateIfStale: false,
      revalidateOnFocus: false,
      revalidateOnReconnect: false,
      keepPreviousData: true,
    }
  );
  useSSECacheSync(wikiTreeSSE, mutate);
  const revalidateTree = useCallback(() => {
    void mutate();
  }, [mutate]);
  const { changePath, deleteBatch, deletePath, hasUnsavedTabs } =
    useWikiPageMutations({ remoteNode, revalidateTree });

  // Set page title
  useEffect(() => {
    setTitle('Wiki');
  }, [setTitle]);

  // URL ↔ Tab sync with loop prevention
  const isNavigatingRef = useRef(false);
  const isInitialMountRef = useRef(true);

  // URL → Tab (source of truth on mount)
  useEffect(() => {
    if (isNavigatingRef.current) return;
    const wikiPagePath = location.pathname.replace(/^\/wiki\/?/, '');
    if (wikiPagePath) {
      const decodedWikiPagePath = safeDecodeURIComponent(wikiPagePath);
      if (decodedWikiPagePath === null) {
        navigate('/wiki', { replace: true });
        return;
      }
      const decodedPath = normalizeWikiPagePathFromURL(decodedWikiPagePath);
      openWikiPage(decodedPath, titleFromPath(decodedPath));
    }
  }, [location.pathname, navigate, openWikiPage]);

  // Tab → URL (skip on initial mount — URL takes precedence).
  // Deliberately triggered by tab changes only: reacting to location changes
  // here races the URL → Tab effect above (an external navigation lands
  // before the tab state catches up) and the two effects then navigate
  // against each other. The latest location is read through a ref instead.
  const locationRef = useRef(location);
  locationRef.current = location;
  useEffect(() => {
    if (isInitialMountRef.current) {
      isInitialMountRef.current = false;
      return;
    }
    if (isNavigatingRef.current) return;
    const activeTab = activeTabId
      ? tabs.find((t) => t.id === activeTabId)
      : null;
    const wikiPagePath = activeTab?.wikiPagePath;
    const currentLocation = locationRef.current;
    const currentPath = currentLocation.pathname.replace(/^\/wiki\/?/, '');
    const encodedWikiPagePath = wikiPagePath
      ? encodeWikiPagePathForURL(wikiPagePath)
      : '';
    if (wikiPagePath && encodedWikiPagePath !== currentPath) {
      isNavigatingRef.current = true;
      navigate(`/wiki/${encodedWikiPagePath}`, {
        replace: true,
      });
      requestAnimationFrame(() => {
        isNavigatingRef.current = false;
      });
    } else if (!wikiPagePath && currentLocation.pathname !== '/wiki') {
      isNavigatingRef.current = true;
      navigate('/wiki', { replace: true });
      requestAnimationFrame(() => {
        isNavigatingRef.current = false;
      });
    }
  }, [activeTabId, tabs, navigate]);

  // File selection handler
  const handleSelectFile = useCallback(
    (wikiPagePath: string, title: string) => {
      openWikiPage(wikiPagePath, title);
      if (isMobile) setMobileView('editor');
    },
    [openWikiPage, isMobile]
  );

  // Context menu actions
  const handleContextAction = useCallback((action: ContextAction) => {
    switch (action.type) {
      case 'create':
        setCreateParentDir(action.parentDir);
        setCreateError(null);
        setCreateModalOpen(true);
        break;
      case 'rename':
        setRenameWikiPagePath(action.wikiPagePath);
        setRenameError(null);
        setRenameModalOpen(true);
        break;
      case 'delete':
        setDeleteWikiPagePath(action.wikiPagePath);
        setDeleteWikiPageTitle(action.title);
        setDeleteConfirmOpen(true);
        break;
      case 'deleteBatch':
        setBatchDeletePaths([...action.paths]);
        setBatchDeleteConfirmOpen(true);
        break;
    }
  }, []);

  // Create handler
  const handleCreate = useCallback(
    async (path: string, content: string) => {
      if (!canWrite) {
        setCreateError('You do not have permission to create Wiki pages');
        return;
      }
      setCreateLoading(true);
      setCreateError(null);
      try {
        const { error } = await client.POST('/wiki', {
          params: { query: { remoteNode } },
          body: { id: path, content },
        });
        if (error) {
          setCreateError(error?.message || 'Failed to create Wiki page');
          return;
        }
        mutate();
        openWikiPage(path, titleFromPath(path));
        showToast('Wiki page created');
        setCreateModalOpen(false);
      } catch {
        setCreateError('Failed to create Wiki page');
      } finally {
        setCreateLoading(false);
      }
    },
    [canWrite, client, remoteNode, mutate, openWikiPage, showToast]
  );

  // Rename handler (from modal)
  const handleRenameModal = useCallback(
    async (newPath: string) => {
      if (!canWrite) {
        setRenameError('You do not have permission to rename Wiki pages');
        return;
      }
      if (hasUnsavedTabs(renameWikiPagePath)) {
        setRenameError('Save open changes before renaming this path');
        return;
      }
      setRenameLoading(true);
      setRenameError(null);
      try {
        const error = await changePath({
          oldPath: renameWikiPagePath,
          newPath,
          failureMessage: 'Failed to rename Wiki page',
        });
        if (error) {
          setRenameError(error);
          return;
        }
        showToast('Wiki page renamed');
        setRenameModalOpen(false);
      } finally {
        setRenameLoading(false);
      }
    },
    [canWrite, renameWikiPagePath, changePath, hasUnsavedTabs, showToast]
  );

  // Shared path-change handler for rename and move
  const handlePathChange = useCallback(
    async (oldPath: string, newPath: string, action: 'renamed' | 'moved') => {
      if (!canWrite) {
        showToast('You do not have permission to edit Wiki pages', {
          variant: 'error',
        });
        return;
      }
      if (hasUnsavedTabs(oldPath)) {
        showToast('Save open changes before renaming or moving this path', {
          variant: 'info',
        });
        return;
      }
      const failureMessage = `Failed to ${
        action === 'renamed' ? 'rename' : 'move'
      } Wiki page`;
      const error = await changePath({
        oldPath,
        newPath,
        failureMessage,
        revalidateOnFailure: true,
      });
      if (error) {
        showToast(error, { variant: 'error' });
        return;
      }
      showToast(`Wiki page ${action}`);
    },
    [canWrite, changePath, hasUnsavedTabs, showToast]
  );

  const handleInlineRename = useCallback(
    (oldPath: string, newPath: string) =>
      handlePathChange(oldPath, newPath, 'renamed'),
    [handlePathChange]
  );

  const handleMove = useCallback(
    (oldPath: string, newPath: string) =>
      handlePathChange(oldPath, newPath, 'moved'),
    [handlePathChange]
  );

  // Heading click for outline panel
  const handleHeadingClick = useCallback((anchor: string) => {
    // Find the heading in the preview panel and scroll to it
    const el = document.getElementById(anchor);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  }, []);

  // Delete handler (supports both files and directories)
  const handleDelete = useCallback(async () => {
    if (!canWrite) {
      showToast('You do not have permission to delete Wiki pages', {
        variant: 'error',
      });
      setDeleteConfirmOpen(false);
      return;
    }
    try {
      const error = await deletePath(deleteWikiPagePath);
      if (error) {
        showToast(error, { variant: 'error' });
        return;
      }
      showToast('Wiki page deleted');
    } finally {
      setDeleteConfirmOpen(false);
    }
  }, [canWrite, deleteWikiPagePath, deletePath, showToast]);

  // Batch delete handler
  const handleBatchDelete = useCallback(async () => {
    if (!canWrite) {
      showToast('You do not have permission to delete Wiki pages', {
        variant: 'error',
      });
      setBatchDeleteConfirmOpen(false);
      setBatchDeletePaths([]);
      return;
    }
    try {
      const { deletedCount, failedCount } = await deleteBatch(batchDeletePaths);
      if (failedCount > 0) {
        showToast(
          ts('Deleted {deleted}, {failed} failed', {
            deleted: deletedCount,
            failed: failedCount,
          }),
          { variant: 'error' }
        );
      } else {
        showToast(
          ts(
            deletedCount === 1
              ? 'Deleted {count} item'
              : 'Deleted {count} items',
            { count: deletedCount }
          )
        );
      }
    } catch {
      showToast('Failed to delete Wiki pages', { variant: 'error' });
    } finally {
      setBatchDeleteConfirmOpen(false);
      setBatchDeletePaths([]);
    }
  }, [batchDeletePaths, canWrite, deleteBatch, showToast, ts]);

  // Batch delete from selection bar
  const handleBatchDeleteFromBar = useCallback((paths: string[]) => {
    setBatchDeletePaths(paths);
    setBatchDeleteConfirmOpen(true);
  }, []);

  // Delete triggered from tab menu or editor header
  const handleDeleteFromTab = useCallback(
    (wikiPagePath: string, title: string) => {
      setDeleteWikiPagePath(wikiPagePath);
      setDeleteWikiPageTitle(title);
      setDeleteConfirmOpen(true);
    },
    []
  );

  const leftPanel = (
    <WikiTreeSidebar
      tree={treeData?.tree}
      isLoading={treeIsLoading}
      error={treeError}
      onRetry={() => mutate()}
      onContextAction={handleContextAction}
      onCreateNew={() => {
        setCreateParentDir('');
        setCreateError(null);
        setCreateModalOpen(true);
      }}
      onSelectFile={handleSelectFile}
      onRename={handleInlineRename}
      onMove={handleMove}
      onBatchDelete={handleBatchDeleteFromBar}
      activeWikiPageContent={activeWikiPageContent}
      onHeadingClick={handleHeadingClick}
      sortField={wikiSortField}
      sortOrder={wikiSortOrder}
      onSortChange={(field, order) => {
        updatePreference('wikiSortField', field);
        updatePreference('wikiSortOrder', order);
      }}
    />
  );

  const cockpitToolbar = (
    <div className="[&>div]:mb-0">
      <CockpitToolbar />
    </div>
  );

  const rightPanel =
    tabs.length > 0 ? (
      <WikiPageTabEditorPanel
        onDeleteWikiPage={handleDeleteFromTab}
        toolbar={cockpitToolbar}
        onContentChange={setActiveWikiPageContent}
      />
    ) : null;

  const modals = (
    <>
      <CreateWikiPageModal
        isOpen={createModalOpen}
        onClose={() => setCreateModalOpen(false)}
        onSubmit={handleCreate}
        parentDir={createParentDir}
        isLoading={createLoading}
        externalError={createError}
      />
      <RenameWikiPageModal
        isOpen={renameModalOpen}
        onClose={() => setRenameModalOpen(false)}
        onSubmit={handleRenameModal}
        currentPath={renameWikiPagePath}
        isLoading={renameLoading}
        externalError={renameError}
      />
      <I18nProps>
        <ConfirmModal
          title="Delete Wiki page"
          buttonText="Delete"
          visible={deleteConfirmOpen}
          dismissModal={() => setDeleteConfirmOpen(false)}
          onSubmit={handleDelete}
        >
          <p className="text-sm text-muted-foreground">
            <I18nTemplate
              text="Are you sure you want to delete {name}? This action cannot be undone."
              values={{ name: <strong>{deleteWikiPageTitle}</strong> }}
            />
          </p>
        </ConfirmModal>
      </I18nProps>
      <I18nProps>
        <ConfirmModal
          title="Delete Wiki"
          buttonText={ts(
            batchDeletePaths.length === 1
              ? 'Delete {count} item'
              : 'Delete {count} items',
            { count: batchDeletePaths.length }
          )}
          visible={batchDeleteConfirmOpen}
          dismissModal={() => setBatchDeleteConfirmOpen(false)}
          onSubmit={handleBatchDelete}
        >
          <p className="text-sm text-muted-foreground">
            {ts(
              batchDeletePaths.length === 1
                ? 'Are you sure you want to delete {count} item? This cannot be undone.'
                : 'Are you sure you want to delete {count} items? This cannot be undone.',
              { count: batchDeletePaths.length }
            )}
          </p>
        </ConfirmModal>
      </I18nProps>
    </>
  );

  // Mobile layout
  if (isMobile) {
    return (
      <div className="-m-4 w-[calc(100%+2rem)] h-[calc(100%+2rem)]">
        {mobileView === 'tree' ? (
          <div className="h-full">{leftPanel}</div>
        ) : (
          <div className="flex flex-col h-full">
            <button
              type="button"
              className="flex items-center gap-1 px-3 py-2 text-sm text-muted-foreground hover:text-foreground border-b border-border"
              onClick={() => setMobileView('tree')}
            >
              <ChevronLeft className="h-4 w-4" />
              <I18nText text={'Wiki'} />
            </button>
            <div className="flex-1 overflow-hidden min-h-0">
              {rightPanel || (
                <div className="flex items-center justify-center h-full">
                  <p className="text-sm text-muted-foreground">
                    <I18nText text={'Select a Wiki page to start editing.'} />
                  </p>
                </div>
              )}
            </div>
          </div>
        )}

        {modals}
      </div>
    );
  }

  // Desktop layout
  return (
    <div className="-m-4 md:-m-6 w-[calc(100%+2rem)] md:w-[calc(100%+3rem)] h-[calc(100%+2rem)] md:h-[calc(100%+3rem)]">
      <SplitLayout
        leftPanel={leftPanel}
        rightPanel={rightPanel}
        defaultLeftWidth={25}
        minLeftWidth={15}
        maxLeftWidth={40}
        storageKey="wikiTreeWidth"
        legacyStorageKey="docTreeWidth"
        emptyRightMessage="Select a Wiki page to start editing"
      />

      {modals}
    </div>
  );
}

function WikiPage() {
  const appBarContext = useContext(AppBarContext);
  const { user } = useAuth();
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  // Each namespace keeps the tabs of its own wiki.
  const namespace = useRequestNamespace();
  const tabScope = {
    userId: user?.id ?? 'anonymous',
    remoteNode,
  };
  const wikiTabStorageKey = `dagu_wiki_tabs:${JSON.stringify({
    ...tabScope,
    namespace: namespace || undefined,
  })}`;
  // Releases with namespaces as an option kept a namespace's tabs, unsaved
  // drafts included, under a key that also names the workspace view all.
  // Those before the rename name the namespace project.
  const optInScope = { ...tabScope, workspace: 'workspace:all' };
  const namespaceKeys = namespace
    ? [
        `dagu_wiki_tabs:${JSON.stringify({ ...optInScope, namespace })}`,
        `dagu_wiki_tabs:${JSON.stringify({ ...optInScope, project: namespace })}`,
      ]
    : [];
  // Tabs saved by v2 are keyed by its workspace selection, and each names
  // the workspace of its page. A namespace made from a workspace holds the
  // pages v2 showed in that workspace's view and in the all view. The
  // default namespace holds the pages of no workspace, shown in the all and
  // default views.
  const v2Workspace = !namespace || namespace === 'default' ? null : namespace;
  const v2TabStorageKey = (selection: string) =>
    `dagu_wiki_tabs:${JSON.stringify({
      ...tabScope,
      workspace: `workspace:${selection}`,
    })}`;
  const previousTabStorage = {
    namespaceKeys,
    keys: [v2TabStorageKey(v2Workspace ?? 'default'), v2TabStorageKey('all')],
    workspace: v2Workspace,
  };

  return (
    <UnsavedChangesProvider>
      <WikiPageTabProvider
        key={wikiTabStorageKey}
        storageKey={wikiTabStorageKey}
        previous={previousTabStorage}
      >
        <h1 className="sr-only">
          <I18nText text={'Wiki'} />
        </h1>
        <WikiContent />
      </WikiPageTabProvider>
    </UnsavedChangesProvider>
  );
}

export default WikiPage;
