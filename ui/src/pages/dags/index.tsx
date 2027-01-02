// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import {
  components,
  PathsDagsGetParametersQueryOrder,
  PathsDagsGetParametersQuerySort,
  ViewSortField,
  ViewSortOrder,
  ViewSpecType,
} from '../../api/v1/schema';
import { PageControls } from '@/components/PageControls';
import Title from '@/components/ui/title';
import { Button } from '@/components/ui/button';
import { RefreshButton } from '@/components/ui/refresh-button';
import { useErrorModal } from '@/components/ui/error-modal';
import { AppBarContext } from '../../contexts/AppBarContext';
import { useFullBleed } from '../../contexts/LayoutChromeContext';
import { useCanManageViews, useCanWrite } from '../../contexts/AuthContext';
import { useSearchState } from '../../contexts/SearchStateContext';
import { useUserPreferences } from '../../contexts/UserPreference';
import { CreateDAGButton } from '../../features/dags/components/common';
import DAGErrors from '../../features/dags/components/dag-editor/DAGErrors';
import {
  DAGTable,
  type DAGDeleteResult,
} from '../../features/dags/components/dag-list';
import { useListShowsActivity } from '../../features/dags/components/dag-list/activityVisibility';
import DAGListHeader from '../../features/dags/components/dag-list/DAGListHeader';
import {
  isRunSortField,
  maxRunSortDAGs,
  type WorkflowFilterSet,
  type WorkflowFilterView,
} from '../../features/dags/components/dag-list/workflowViews';
import { buildDAGPageURL } from '../../features/dag-runs/lib/dagRunUrls';
import { useDAGListMissedSlots } from '../../features/backfills/hooks/useDAGListMissedSlots';
import { useDAGListActivity } from '../../features/dags/hooks/useDAGListActivity';
import { setDAGPinned } from '../../features/dags/lib/dagPins';
import { PeekHost } from '../../features/peek/PeekHost';
import { withoutPeek } from '../../features/peek/peekParams';
import { useWorkflowOverlay } from '../../features/peek/WorkflowOverlay';
import { useClient, useQuery } from '../../hooks/api';
import { useDAGsListSSE } from '../../hooks/useDAGsListSSE';
import {
  sseFallbackOptions,
  useSSECacheSync,
} from '../../hooks/useSSECacheSync';
import { isDesktopSession } from '../../lib/desktopSession';
import { withoutWorkspaceLabels } from '../../lib/workspace';
import { useViews, type View, type ViewSpec } from '@/hooks/useViews';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { LoadErrorState, PageLoading } from '@/components/PageStates';

type DAGDefinitionsFilters = WorkflowFilterSet;

type AppliedDAGDefinitionsFilters = {
  scope: string;
  filters: DAGDefinitionsFilters;
};

type DAGsPageResponse = {
  dags: components['schemas']['DAGFile'][];
  errors: string[];
  pagination: components['schemas']['Pagination'];
};

const areLabelsEqual = (a: string[], b: string[]): boolean => {
  if (a.length !== b.length) return false;
  const sortedA = [...a].sort();
  const sortedB = [...b].sort();
  return sortedA.every((label, i) => label === sortedB[i]);
};

const areDAGDefinitionsFiltersEqual = (
  a: DAGDefinitionsFilters,
  b: DAGDefinitionsFilters
) =>
  a.searchText === b.searchText &&
  areLabelsEqual(a.searchLabels, b.searchLabels) &&
  a.activeOnly === b.activeOnly &&
  a.sortField === b.sortField &&
  a.sortOrder === b.sortOrder;

const ALL_WORKFLOWS_VIEW_PARAM = 'all';
const DELETE_BATCH_SIZE = 5;
// All pins share one record on the server, so a group pins a few at a time.
const PIN_BATCH_SIZE = 5;

function normalizeWorkflowSortField(value?: string | null): ViewSortField {
  return value === ViewSortField.nextRun ||
    value === ViewSortField.status ||
    value === ViewSortField.lastRun
    ? (value as ViewSortField)
    : ViewSortField.name;
}

function normalizeWorkflowSortOrder(value?: string | null): ViewSortOrder {
  return value === ViewSortOrder.desc ? ViewSortOrder.desc : ViewSortOrder.asc;
}

function workflowSortFieldQuery(
  value: ViewSortField
): PathsDagsGetParametersQuerySort {
  return value === ViewSortField.nextRun
    ? PathsDagsGetParametersQuerySort.nextRun
    : value === ViewSortField.status
      ? PathsDagsGetParametersQuerySort.status
      : value === ViewSortField.lastRun
        ? PathsDagsGetParametersQuerySort.lastRun
        : PathsDagsGetParametersQuerySort.name;
}

function workflowSortOrderQuery(
  value: ViewSortOrder
): PathsDagsGetParametersQueryOrder {
  return value === ViewSortOrder.desc
    ? PathsDagsGetParametersQueryOrder.desc
    : PathsDagsGetParametersQueryOrder.asc;
}

function workflowFilterViewFromView(view: View): WorkflowFilterView {
  return {
    id: view.id,
    name: view.name,
    pinned: view.pinned ?? false,
    filters: {
      searchText: view.dagName ?? '',
      searchLabels: view.labels ?? [],
      activeOnly: view.activeOnly ?? false,
      sortField: normalizeWorkflowSortField(view.sortField),
      sortOrder: normalizeWorkflowSortOrder(view.sortOrder),
    },
  };
}

const cloneFilters = (
  filters: DAGDefinitionsFilters
): DAGDefinitionsFilters => ({
  ...filters,
  searchLabels: [...filters.searchLabels],
});

function buildWorkflowFilterSearch(
  currentSearch: string,
  filters: DAGDefinitionsFilters,
  viewId: string | null
): string {
  const params = new URLSearchParams(currentSearch);
  params.delete('view');
  params.delete('search');
  params.delete('labels');
  params.delete('tags');
  params.delete('active');
  params.delete('sort');
  params.delete('order');

  if (viewId === ALL_WORKFLOWS_VIEW_PARAM) {
    params.set('view', ALL_WORKFLOWS_VIEW_PARAM);
  } else {
    if (viewId) {
      params.set('view', viewId);
    }
    if (filters.searchText) {
      params.set('search', filters.searchText);
    }
    if (filters.searchLabels.length > 0) {
      params.set('labels', filters.searchLabels.join(','));
    }
    if (filters.activeOnly) {
      params.set('active', 'true');
    }
    params.set('sort', filters.sortField);
    params.set('order', filters.sortOrder);
  }

  const search = params.toString();
  return search ? `?${search}` : '';
}

function mergeUniqueDAGFiles(
  head: components['schemas']['DAGFile'][],
  older: components['schemas']['DAGFile'][]
): components['schemas']['DAGFile'][] {
  const merged: components['schemas']['DAGFile'][] = [];
  const seen = new Set<string>();

  for (const dag of [...head, ...older]) {
    if (seen.has(dag.fileName)) {
      continue;
    }
    seen.add(dag.fileName);
    merged.push(dag);
  }

  return merged;
}

const NO_LOADED_PAGES = { through: 1, headOrder: '' };

function getNextPage(
  pagination: components['schemas']['Pagination'] | undefined
): number | null {
  if (!pagination) {
    return null;
  }

  if (
    pagination.nextPage > pagination.currentPage &&
    pagination.nextPage <= pagination.totalPages
  ) {
    return pagination.nextPage;
  }

  if (pagination.currentPage < pagination.totalPages) {
    return pagination.currentPage + 1;
  }

  return null;
}

function getDAGListQueryKey(query: Record<string, unknown>): string {
  return JSON.stringify(
    Object.entries(query)
      .filter(([, value]) => value !== undefined)
      .sort(([left], [right]) => left.localeCompare(right))
  );
}

function useAutoLoadMore(
  sentinelRef: React.RefObject<HTMLDivElement | null>,
  enabled: boolean,
  onLoadMore: () => void
) {
  React.useEffect(() => {
    const el = sentinelRef.current;
    if (!el || !enabled || typeof IntersectionObserver === 'undefined') {
      return;
    }

    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry?.isIntersecting) {
          onLoadMore();
        }
      },
      { threshold: 0.1 }
    );
    observer.observe(el);
    return () => observer.disconnect();
  }, [enabled, onLoadMore, sentinelRef]);
}

function supportsIntersectionObserver(): boolean {
  return typeof IntersectionObserver !== 'undefined';
}

function DAGsContent() {
  const location = useLocation();
  const navigate = useNavigate();
  const { ts } = useI18n();
  // The desktop window has one toolbar over a list that fills the page.
  const inDesktop = isDesktopSession();
  const [toolbar, setToolbar] = React.useState<HTMLDivElement | null>(null);
  useFullBleed(inDesktop);
  const query = React.useMemo(
    () => new URLSearchParams(location.search),
    [location.search]
  );
  const group = query.get('group') || '';
  const appBarContext = React.useContext(AppBarContext);
  const searchState = useSearchState();
  const client = useClient();
  const { showError } = useErrorModal();
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const searchStateScope = JSON.stringify({ remoteNode });
  const { preferences } = useUserPreferences();
  const canManageWorkflowViews = useCanManageViews();
  // Saved views are kept for the whole server; workflows, per namespace.
  const canDeleteDAGs = useCanWrite();
  const canWriteDAG = React.useCallback(() => canDeleteDAGs, [canDeleteDAGs]);
  const {
    views: sharedWorkflowViews,
    isLoading: workflowViewsLoading,
    createView,
    updateView,
    deleteView,
  } = useViews(ViewSpecType.workflow);
  const workflowViews = React.useMemo(
    () => sharedWorkflowViews.map(workflowFilterViewFromView),
    [sharedWorkflowViews]
  );
  const defaultWorkflowViewId = sharedWorkflowViews.find(
    (view) => view.isDefault
  )?.id;
  const [olderDAGFiles, setOlderDAGFiles] = React.useState<
    components['schemas']['DAGFile'][]
  >([]);
  const [continuationPageOverride, setContinuationPageOverride] =
    React.useState<number | null | undefined>(undefined);
  const [isLoadingMore, setIsLoadingMore] = React.useState(false);
  const [loadMoreError, setLoadMoreError] = React.useState<string | null>(null);
  const [activeWorkflowViewId, setActiveWorkflowViewId] = React.useState<
    string | null
  >(null);
  const [workflowViewError, setWorkflowViewError] = React.useState<
    string | null
  >(null);
  const loadMoreSentinelRef = React.useRef<HTMLDivElement>(null);
  const autoLoadPendingRef = React.useRef(false);
  const loadMoreControllerRef = React.useRef<AbortController | null>(null);
  const paginationGenerationRef = React.useRef(0);
  // The last page that the list holds, 1 while it holds only the first one,
  // and the order of the first page that the pages after it were read with.
  const [loadedPages, setLoadedPages] = React.useState(NO_LOADED_PAGES);

  const defaultFilters = React.useMemo<DAGDefinitionsFilters>(
    () => ({
      searchText: '',
      searchLabels: [],
      activeOnly: false,
      sortField: ViewSortField.name,
      sortOrder: ViewSortOrder.asc,
    }),
    []
  );
  const [searchText, setSearchText] = React.useState(defaultFilters.searchText);
  const [searchLabels, setSearchLabels] = React.useState<string[]>(
    defaultFilters.searchLabels
  );
  const [activeOnly, setActiveOnly] = React.useState(defaultFilters.activeOnly);
  const [sortField, setSortField] = React.useState(defaultFilters.sortField);
  const [sortOrder, setSortOrder] = React.useState(defaultFilters.sortOrder);
  const [appliedFilters, setAppliedFilters] =
    React.useState<AppliedDAGDefinitionsFilters | null>(null);
  const appliedFiltersRef = React.useRef<AppliedDAGDefinitionsFilters | null>(
    null
  );

  // Links from before the workflow page replaced the side panel carry the
  // workflow in ?selectedDAG; they open its page.
  React.useEffect(() => {
    const fileName = query.get('selectedDAG');
    if (fileName) {
      navigate(buildDAGPageURL({ fileName, remoteNode }), { replace: true });
    }
  }, [navigate, query, remoteNode]);

  const resetLoadedPages = React.useCallback(() => {
    paginationGenerationRef.current += 1;
    loadMoreControllerRef.current?.abort();
    loadMoreControllerRef.current = null;
    setLoadedPages(NO_LOADED_PAGES);
    setOlderDAGFiles([]);
    setContinuationPageOverride(undefined);
    setLoadMoreError(null);
    setIsLoadingMore(false);
  }, []);

  const currentFilters = React.useMemo<DAGDefinitionsFilters>(
    () => ({
      searchText,
      searchLabels,
      activeOnly,
      sortField,
      sortOrder,
    }),
    [searchText, searchLabels, activeOnly, sortField, sortOrder]
  );

  const currentFiltersRef = React.useRef(currentFilters);
  React.useEffect(() => {
    currentFiltersRef.current = currentFilters;
  }, [currentFilters]);

  const applyQueryFilters = React.useCallback(
    (filters: DAGDefinitionsFilters) => {
      const next = {
        scope: searchStateScope,
        filters: cloneFilters(filters),
      };
      appliedFiltersRef.current = next;
      setAppliedFilters(next);
    },
    [searchStateScope]
  );

  const lastPersistedFiltersRef = React.useRef<DAGDefinitionsFilters | null>(
    null
  );
  // Names the open view as soon as it opens, before the next render.
  const activeWorkflowViewIdRef = React.useRef<string | null>(null);
  const activateWorkflowView = React.useCallback((viewId: string | null) => {
    activeWorkflowViewIdRef.current = viewId;
    setActiveWorkflowViewId(viewId);
  }, []);
  // The session keeps the filters of the page without a view. A view has its
  // own, which would otherwise come back as the filters of the plain page.
  const persistFilters = React.useCallback(
    (filters: DAGDefinitionsFilters) => {
      if (activeWorkflowViewIdRef.current !== null) {
        return;
      }
      lastPersistedFiltersRef.current = filters;
      searchState.writeState('dagDefinitions', searchStateScope, filters);
    },
    [searchState, searchStateScope]
  );
  const previousFilterScopeRef = React.useRef(searchStateScope);

  React.useEffect(() => {
    if (workflowViewsLoading) {
      return;
    }
    const params = new URLSearchParams(location.search);
    const stored = searchState.readState<DAGDefinitionsFilters>(
      'dagDefinitions',
      searchStateScope
    );
    const urlFilters: Partial<DAGDefinitionsFilters> = {};
    let hasUrlFilters = false;

    if (params.has('search')) {
      urlFilters.searchText = params.get('search') ?? '';
      hasUrlFilters = true;
    }

    if (params.has('labels') || params.has('tags')) {
      const labelsParam = params.get('labels') ?? params.get('tags') ?? '';
      urlFilters.searchLabels = labelsParam
        ? labelsParam
            .split(',')
            .map((t) => t.trim().toLowerCase())
            .filter((t) => t !== '')
            .filter((t) => withoutWorkspaceLabels([t]).length > 0)
        : [];
      hasUrlFilters = true;
    }

    if (params.has('active')) {
      urlFilters.activeOnly = params.get('active') === 'true';
      hasUrlFilters = true;
    }

    if (params.has('sort')) {
      urlFilters.sortField = normalizeWorkflowSortField(params.get('sort'));
      hasUrlFilters = true;
    }

    if (params.has('order')) {
      urlFilters.sortOrder = normalizeWorkflowSortOrder(params.get('order'));
      hasUrlFilters = true;
    }

    const scopeChanged = previousFilterScopeRef.current !== searchStateScope;
    previousFilterScopeRef.current = searchStateScope;
    const requestedViewId = scopeChanged ? null : params.get('view');
    const requestedView = workflowViews.find(
      (view) => view.id === requestedViewId
    );
    const defaultView = workflowViews.find(
      (view) => view.id === defaultWorkflowViewId
    );

    let base = defaultFilters;
    let nextActiveViewId: string | null = null;

    if (scopeChanged) {
      hasUrlFilters = false;
    }

    if (requestedView && hasUrlFilters) {
      if (!params.has('search')) {
        urlFilters.searchText = '';
      }
      if (!params.has('labels') && !params.has('tags')) {
        urlFilters.searchLabels = [];
      }
      if (!params.has('active')) {
        urlFilters.activeOnly = false;
      }
    }

    if (requestedViewId === ALL_WORKFLOWS_VIEW_PARAM) {
      hasUrlFilters = false;
    } else if (requestedView) {
      base = requestedView.filters;
      nextActiveViewId = requestedView.id;
    } else if (!hasUrlFilters && defaultView) {
      base = defaultView.filters;
      nextActiveViewId = defaultView.id;
    } else if (!hasUrlFilters && stored) {
      base = { ...defaultFilters, ...stored };
    }

    const nextFilters = hasUrlFilters
      ? { ...cloneFilters(base), ...urlFilters }
      : cloneFilters(base);
    const next = {
      ...nextFilters,
      sortField: normalizeWorkflowSortField(nextFilters.sortField),
      sortOrder: normalizeWorkflowSortOrder(nextFilters.sortOrder),
    };

    if (scopeChanged) {
      // A peek of the previous scope does not carry over.
      const nextSearch = buildWorkflowFilterSearch(
        withoutPeek(params.toString()),
        next,
        nextActiveViewId ?? ALL_WORKFLOWS_VIEW_PARAM
      );
      if (nextSearch !== location.search) {
        navigate(
          { pathname: location.pathname, search: nextSearch },
          { replace: true }
        );
      }
    }

    const current = currentFiltersRef.current;

    activateWorkflowView(nextActiveViewId);
    persistFilters(next);

    if (
      appliedFiltersRef.current?.scope !== searchStateScope ||
      !areDAGDefinitionsFiltersEqual(current, next)
    ) {
      applyQueryFilters(next);
    }

    if (current && areDAGDefinitionsFiltersEqual(current, next)) {
      return;
    }

    currentFiltersRef.current = next;
    setSearchText(next.searchText);
    setSearchLabels(next.searchLabels);
    setActiveOnly(next.activeOnly);
    setSortField(next.sortField);
    setSortOrder(next.sortOrder);
  }, [
    activateWorkflowView,
    defaultFilters,
    applyQueryFilters,
    location.pathname,
    location.search,
    navigate,
    persistFilters,
    searchState,
    searchStateScope,
    workflowViews,
    workflowViewsLoading,
    defaultWorkflowViewId,
  ]);

  React.useEffect(() => {
    const applied = appliedFiltersRef.current;
    if (
      workflowViewsLoading ||
      applied?.scope !== searchStateScope ||
      areDAGDefinitionsFiltersEqual(applied.filters, currentFilters)
    ) {
      return;
    }

    const timer = window.setTimeout(() => {
      applyQueryFilters(currentFilters);
    }, 500);

    return () => window.clearTimeout(timer);
  }, [
    applyQueryFilters,
    currentFilters,
    searchStateScope,
    workflowViewsLoading,
  ]);

  // While the views load, the page still has the default filters: they would
  // replace those of the session before they are read.
  React.useEffect(() => {
    if (workflowViewsLoading) {
      return;
    }
    const persisted = lastPersistedFiltersRef.current;
    if (persisted && areDAGDefinitionsFiltersEqual(persisted, currentFilters)) {
      return;
    }

    persistFilters(currentFilters);
  }, [currentFilters, persistFilters, workflowViewsLoading]);

  const requestFilters = appliedFilters?.filters ?? defaultFilters;
  const filtersReady =
    !workflowViewsLoading && appliedFilters?.scope === searchStateScope;

  const queryParams = React.useMemo(
    () => ({
      remoteNode,
      page: 1,
      perPage: preferences.pageLimit || 200,
      name: requestFilters.searchText || undefined,
      labels:
        requestFilters.searchLabels.length > 0
          ? requestFilters.searchLabels.join(',')
          : undefined,
      active: requestFilters.activeOnly || undefined,
      sort: workflowSortFieldQuery(requestFilters.sortField),
      order: workflowSortOrderQuery(requestFilters.sortOrder),
    }),
    [remoteNode, preferences.pageLimit, requestFilters]
  );
  const queryKey = React.useMemo(
    () => getDAGListQueryKey(queryParams),
    [queryParams]
  );

  const dagsListSSE = useDAGsListSSE(queryParams, filtersReady);
  const { data, error, mutate, isLoading } = useQuery(
    '/dags',
    filtersReady
      ? {
          params: {
            query: queryParams,
          },
        }
      : null,
    {
      ...sseFallbackOptions(dagsListSSE),
      keepPreviousData: true,
      revalidateIfStale: false,
      revalidateOnFocus: false,
      revalidateOnReconnect: false,
    }
  );
  useSSECacheSync(dagsListSSE, mutate);

  React.useEffect(() => {
    resetLoadedPages();
  }, [queryKey, resetLoadedPages]);

  const updateFilterLocation = React.useCallback(
    (filters: DAGDefinitionsFilters, viewId: string | null, replace = true) => {
      const search = buildWorkflowFilterSearch(
        location.search,
        filters,
        viewId
      );
      navigate({ pathname: location.pathname, search }, { replace });
    },
    [location.pathname, location.search, navigate]
  );

  const applyFilters = React.useCallback(
    (
      filters: DAGDefinitionsFilters,
      viewId: string | null,
      replace = false
    ) => {
      const next = cloneFilters(filters);
      currentFiltersRef.current = next;
      activateWorkflowView(viewId === ALL_WORKFLOWS_VIEW_PARAM ? null : viewId);
      applyQueryFilters(next);
      updateFilterLocation(next, viewId, replace);
      setSearchText(next.searchText);
      setSearchLabels(next.searchLabels);
      setActiveOnly(next.activeOnly);
      setSortField(next.sortField);
      setSortOrder(next.sortOrder);
    },
    [activateWorkflowView, applyQueryFilters, updateFilterLocation]
  );

  const buildWorkflowViewSpec = React.useCallback(
    (
      name: string,
      filters: DAGDefinitionsFilters,
      isDefault: boolean,
      pinned: boolean
    ): ViewSpec => ({
      name,
      type: ViewSpecType.workflow,
      labels: [...filters.searchLabels],
      dagName: filters.searchText,
      activeOnly: filters.activeOnly,
      intervalDays: 1,
      pinned,
      sortField: normalizeWorkflowSortField(filters.sortField),
      sortOrder: normalizeWorkflowSortOrder(filters.sortOrder),
      isDefault,
    }),
    []
  );

  const refreshFn = React.useCallback(() => {
    resetLoadedPages();
    setTimeout(() => mutate(), 500);
  }, [mutate, resetLoadedPages]);

  const handleDeleteDAGs = React.useCallback(
    async (fileNames: string[]): Promise<DAGDeleteResult[]> => {
      const deleteOne = async (fileName: string): Promise<DAGDeleteResult> => {
        try {
          const { error } = await client.DELETE('/dags/{fileName}', {
            params: {
              path: { fileName },
              query: { remoteNode },
            },
          });
          return {
            fileName,
            error: error
              ? error.message || 'The delete request failed'
              : undefined,
          };
        } catch (error) {
          return {
            fileName,
            error:
              error instanceof Error
                ? error.message
                : 'Unexpected server error',
          };
        }
      };

      const results: DAGDeleteResult[] = [];
      for (
        let index = 0;
        index < fileNames.length;
        index += DELETE_BATCH_SIZE
      ) {
        const batch = fileNames.slice(index, index + DELETE_BATCH_SIZE);
        results.push(...(await Promise.all(batch.map(deleteOne))));
      }
      const deletedFileNames = results
        .filter((result) => !result.error)
        .map((result) => result.fileName);

      if (deletedFileNames.length > 0) {
        resetLoadedPages();
        await mutate();
      }

      return results;
    },
    [client, mutate, remoteNode, resetLoadedPages]
  );

  // Pinning moves a workflow across pages, so the list reloads from page one.
  const reloadDAGList = React.useCallback(async () => {
    resetLoadedPages();
    await mutate();
  }, [mutate, resetLoadedPages]);

  const handleSetDAGPinned = React.useCallback(
    async (fileName: string, pinned: boolean): Promise<void> => {
      try {
        await setDAGPinned(client, { fileName, pinned, remoteNode });
      } catch (error) {
        showError(
          error instanceof Error ? error.message : String(error),
          'Please try again or check the server connection.'
        );
        return;
      }
      await reloadDAGList();
    },
    [client, reloadDAGList, remoteNode, showError]
  );

  // A group pins in one go: the requests run in batches, the list reloads once.
  const handleSetDAGsPinned = React.useCallback(
    async (fileNames: string[], pinned: boolean): Promise<void> => {
      const results: PromiseSettledResult<void>[] = [];
      for (let index = 0; index < fileNames.length; index += PIN_BATCH_SIZE) {
        const batch = fileNames.slice(index, index + PIN_BATCH_SIZE);
        results.push(
          ...(await Promise.allSettled(
            batch.map((fileName) =>
              setDAGPinned(client, { fileName, pinned, remoteNode })
            )
          ))
        );
      }
      const failed = results.find(
        (result): result is PromiseRejectedResult =>
          result.status === 'rejected'
      );
      if (failed) {
        showError(
          failed.reason instanceof Error
            ? failed.reason.message
            : String(failed.reason),
          'Please try again or check the server connection.'
        );
      }
      await reloadDAGList();
    },
    [client, reloadDAGList, remoteNode, showError]
  );

  React.useEffect(() => {
    appBarContext.setTitle('Workflows');
  }, [appBarContext]);

  const patchFilters = React.useCallback(
    (patch: Partial<DAGDefinitionsFilters>, applyImmediately = false) => {
      const next = cloneFilters({ ...currentFiltersRef.current, ...patch });
      currentFiltersRef.current = next;
      if (applyImmediately) {
        applyQueryFilters(next);
      }
      setSearchText(next.searchText);
      setSearchLabels(next.searchLabels);
      setActiveOnly(next.activeOnly);
      setSortField(next.sortField);
      setSortOrder(next.sortOrder);
      updateFilterLocation(next, activeWorkflowViewId);
    },
    [activeWorkflowViewId, applyQueryFilters, updateFilterLocation]
  );

  // Above maxRunSortDAGs matching workflows the server sorts a status or
  // lastRun request by name instead. Switch the filters to the name sort too,
  // keeping the user's order, so the header, the URL and a saved view match
  // the order on screen.
  React.useEffect(() => {
    if (
      data &&
      !isLoading &&
      data.pagination.totalRecords > maxRunSortDAGs &&
      isRunSortField(requestFilters.sortField)
    ) {
      patchFilters({ sortField: ViewSortField.name }, true);
    }
  }, [data, isLoading, requestFilters.sortField, patchFilters]);

  const searchTextChange = (nextSearchText: string) => {
    patchFilters({ searchText: nextSearchText });
  };

  const searchLabelsChange = (labels: string[]) => {
    patchFilters({ searchLabels: labels });
  };

  const handleActiveOnlyChange = (checked: boolean) => {
    patchFilters({ activeOnly: checked }, true);
  };

  const handleSortChange = (field: string, order: string) => {
    patchFilters(
      {
        sortField: normalizeWorkflowSortField(field),
        sortOrder: normalizeWorkflowSortOrder(order),
      },
      true
    );
  };

  const handleSelectWorkflowView = (viewId: string) => {
    const view = workflowViews.find((item) => item.id === viewId);
    if (view) {
      setWorkflowViewError(null);
      applyFilters(view.filters, view.id);
    }
  };

  const handleShowAllWorkflows = () => {
    setWorkflowViewError(null);
    applyFilters(defaultFilters, ALL_WORKFLOWS_VIEW_PARAM);
  };

  const handleResetWorkflowView = () => {
    const view = workflowViews.find((item) => item.id === activeWorkflowViewId);
    if (view) {
      setWorkflowViewError(null);
      applyFilters(view.filters, view.id, true);
    }
  };

  const handleSaveWorkflowView = async (
    name: string,
    makeDefault: boolean,
    pinned: boolean
  ): Promise<void> => {
    const filters = cloneFilters(currentFiltersRef.current);
    setWorkflowViewError(null);
    try {
      const view = await createView(
        buildWorkflowViewSpec(name, filters, makeDefault, pinned)
      );
      applyFilters(workflowFilterViewFromView(view).filters, view.id, true);
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error ? error.message : 'Failed to save workflow view'
      );
      throw error;
    }
  };

  const handleUpdateWorkflowView = async (): Promise<void> => {
    const view = sharedWorkflowViews.find(
      (item) => item.id === activeWorkflowViewId
    );
    if (!view) {
      return;
    }
    const filters = cloneFilters(currentFiltersRef.current);
    setWorkflowViewError(null);
    try {
      const updated = await updateView(
        view.id,
        buildWorkflowViewSpec(
          view.name,
          filters,
          view.isDefault ?? false,
          view.pinned ?? false
        )
      );
      applyFilters(
        workflowFilterViewFromView(updated).filters,
        updated.id,
        true
      );
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error
          ? error.message
          : 'Failed to update workflow view'
      );
      throw error;
    }
  };

  const handleSetDefaultWorkflowView = async (
    viewId: string | undefined
  ): Promise<void> => {
    const target = sharedWorkflowViews.find(
      (view) => view.id === (viewId ?? defaultWorkflowViewId)
    );
    if (!target) {
      return;
    }
    setWorkflowViewError(null);
    try {
      await updateView(
        target.id,
        buildWorkflowViewSpec(
          target.name,
          workflowFilterViewFromView(target).filters,
          viewId !== undefined,
          target.pinned ?? false
        )
      );
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error
          ? error.message
          : 'Failed to update the default workflow view'
      );
      throw error;
    }
  };

  const handleSetPinnedWorkflowView = async (
    viewId: string,
    pinned: boolean
  ): Promise<void> => {
    const target = sharedWorkflowViews.find((view) => view.id === viewId);
    if (!target) {
      return;
    }
    setWorkflowViewError(null);
    try {
      await updateView(
        target.id,
        buildWorkflowViewSpec(
          target.name,
          workflowFilterViewFromView(target).filters,
          target.isDefault ?? false,
          pinned
        )
      );
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error
          ? error.message
          : 'Failed to update the starred workflow view'
      );
      throw error;
    }
  };

  const handleRenameWorkflowView = async (
    viewId: string,
    name: string
  ): Promise<void> => {
    const target = sharedWorkflowViews.find((view) => view.id === viewId);
    if (!target) {
      return;
    }
    setWorkflowViewError(null);
    try {
      // The saved filters stay as they are: a rename does not save the edits.
      await updateView(
        target.id,
        buildWorkflowViewSpec(
          name,
          workflowFilterViewFromView(target).filters,
          target.isDefault ?? false,
          target.pinned ?? false
        )
      );
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error
          ? error.message
          : 'Failed to rename the workflow view'
      );
      throw error;
    }
  };

  const handleDeleteWorkflowView = async (viewId: string): Promise<void> => {
    const deletingActiveView = viewId === activeWorkflowViewId;
    setWorkflowViewError(null);
    try {
      await deleteView(viewId);
      if (deletingActiveView) {
        applyFilters(defaultFilters, ALL_WORKFLOWS_VIEW_PARAM, true);
      }
    } catch (error) {
      setWorkflowViewError(
        error instanceof Error
          ? error.message
          : 'Failed to delete workflow view'
      );
      throw error;
    }
  };

  const activeWorkflowView = workflowViews.find(
    (view) => view.id === activeWorkflowViewId
  );
  const isWorkflowViewEdited = activeWorkflowView
    ? !areDAGDefinitionsFiltersEqual(activeWorkflowView.filters, currentFilters)
    : false;
  const areWorkflowFiltersSaved = workflowViews.some((view) =>
    areDAGDefinitionsFiltersEqual(view.filters, currentFilters)
  );
  const isAllWorkflowsView =
    activeWorkflowViewId === null &&
    areDAGDefinitionsFiltersEqual(currentFilters, defaultFilters);

  const nextPage =
    continuationPageOverride === undefined
      ? getNextPage(data?.pagination)
      : continuationPageOverride;
  const hasMore = nextPage !== null;
  const { dagFiles, errorCount } = React.useMemo(() => {
    const dags = data?.dags ?? [];
    const mergedDags = mergeUniqueDAGFiles(dags, olderDAGFiles);
    return {
      dagFiles: mergedDags,
      errorCount: mergedDags.filter((dag) => dag.errors?.length).length,
    };
  }, [data?.dags, olderDAGFiles]);

  // The activity is read once the list has rows to draw it in, so that the
  // list does not wait for it.
  const showsActivity = useListShowsActivity();
  const activityFileNames = React.useMemo(
    () => dagFiles.map((dag) => dag.fileName),
    [dagFiles]
  );
  const activity = useDAGListActivity(
    activityFileNames,
    remoteNode,
    filtersReady && showsActivity && activityFileNames.length > 0
  );

  const { missedSlots, reread: rereadMissedSlots } = useDAGListMissedSlots(
    dagFiles,
    remoteNode,
    filtersReady
  );
  const refreshList = React.useCallback(() => {
    refreshFn();
    rereadMissedSlots();
  }, [refreshFn, rereadMissedSlots]);

  // The order of the first page: its workflows and the total. A rename in the
  // overlay counts too: it can change a later page alone.
  const renames = useWorkflowOverlay()?.renames ?? 0;
  const headOrder = React.useMemo(
    () =>
      [
        renames,
        data?.pagination.totalRecords ?? 0,
        ...(data?.dags ?? []).map((dag) => dag.fileName),
      ].join('\n'),
    [data, renames]
  );

  const handleLoadMore = React.useCallback(async (): Promise<void> => {
    if (isLoadingMore || !nextPage) {
      return;
    }
    const readWith = headOrder;

    const generation = paginationGenerationRef.current;
    loadMoreControllerRef.current?.abort();
    const controller = new AbortController();
    loadMoreControllerRef.current = controller;
    setIsLoadingMore(true);
    setLoadMoreError(null);

    try {
      const response = await client.GET('/dags', {
        params: {
          query: {
            ...queryParams,
            page: nextPage,
          },
        },
        signal: controller.signal,
      });

      if (
        controller.signal.aborted ||
        generation !== paginationGenerationRef.current
      ) {
        return;
      }

      if (response.error) {
        const message =
          response.error &&
          typeof response.error === 'object' &&
          'message' in response.error
            ? String(response.error.message)
            : 'Failed to load more workflows';
        setLoadMoreError(message);
        return;
      }

      const pageData = (response.data ?? {
        dags: [],
        errors: [],
        pagination: {
          totalRecords: 0,
          currentPage: nextPage,
          totalPages: nextPage,
          nextPage: 0,
          prevPage: nextPage - 1,
        },
      }) as DAGsPageResponse;
      setOlderDAGFiles((previous) =>
        mergeUniqueDAGFiles(previous, pageData.dags ?? [])
      );
      setLoadedPages({ through: nextPage, headOrder: readWith });
      setContinuationPageOverride(getNextPage(pageData.pagination));
    } catch (caughtError) {
      if (controller.signal.aborted) {
        return;
      }
      setLoadMoreError(
        caughtError instanceof Error
          ? caughtError.message
          : 'Failed to load more workflows'
      );
    } finally {
      if (loadMoreControllerRef.current === controller) {
        loadMoreControllerRef.current = null;
      }
      if (generation === paginationGenerationRef.current) {
        setIsLoadingMore(false);
      }
    }
  }, [client, headOrder, isLoadingMore, nextPage, queryParams]);

  // The first page is live; the pages after it are read once. When the first
  // page gains or loses a workflow, as a sort by status or last run does when
  // runs start and end, a workflow crosses into the next page: the pages
  // after it are read again, also when they were read while it changed, so
  // that the workflow is neither lost nor shown twice.
  React.useEffect(() => {
    const { through, headOrder: readWith } = loadedPages;
    if (through < 2 || readWith === headOrder) {
      return;
    }
    const generation = paginationGenerationRef.current;
    const controller = new AbortController();
    const pages = Array.from({ length: through - 1 }, (_, index) => index + 2);
    void Promise.all(
      pages.map((page) =>
        client.GET('/dags', {
          params: { query: { ...queryParams, page } },
          signal: controller.signal,
        })
      )
    )
      .then((responses) => {
        if (
          controller.signal.aborted ||
          generation !== paginationGenerationRef.current
        ) {
          return;
        }
        // A failed read keeps the rows on screen until the next change.
        if (responses.some((response) => response.error || !response.data)) {
          return;
        }
        setOlderDAGFiles(
          responses.flatMap((response) => response.data?.dags ?? [])
        );
        setContinuationPageOverride(
          getNextPage(responses[responses.length - 1]?.data?.pagination)
        );
        setLoadedPages({ through, headOrder });
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [client, headOrder, loadedPages, queryParams]);

  React.useEffect(() => {
    if (!isLoadingMore) {
      autoLoadPendingRef.current = false;
    }
  }, [isLoadingMore]);

  const canAutoLoadMore = supportsIntersectionObserver();
  useAutoLoadMore(
    loadMoreSentinelRef,
    filtersReady &&
      canAutoLoadMore &&
      hasMore &&
      !isLoadingMore &&
      !loadMoreError,
    () => {
      if (autoLoadPendingRef.current) {
        return;
      }
      autoLoadPendingRef.current = true;
      void handleLoadMore();
    }
  );

  const list = (
    <>
      {filtersReady && data ? (
        <>
          <DAGErrors
            dags={dagFiles}
            errors={data.errors || []}
            hasError={(errorCount > 0 || data.errors?.length > 0) && !isLoading}
          />
          <DAGTable
            dags={dagFiles}
            toolbar={inDesktop ? toolbar : undefined}
            activity={activity}
            missedSlots={missedSlots}
            onBackfillsStarted={refreshList}
            group={group}
            refreshFn={refreshFn}
            searchText={searchText}
            handleSearchTextChange={searchTextChange}
            searchLabels={searchLabels}
            handleSearchLabelsChange={searchLabelsChange}
            activeOnly={activeOnly}
            handleActiveOnlyChange={handleActiveOnlyChange}
            isLoading={isLoading}
            sortField={sortField}
            sortOrder={sortOrder}
            onSortChange={handleSortChange}
            workflowViews={workflowViews}
            activeWorkflowViewId={activeWorkflowViewId}
            defaultWorkflowViewId={defaultWorkflowViewId}
            isAllWorkflowsView={isAllWorkflowsView}
            isWorkflowViewEdited={isWorkflowViewEdited}
            areWorkflowFiltersSaved={areWorkflowFiltersSaved}
            canManageWorkflowViews={canManageWorkflowViews}
            canDeleteDAGs={canDeleteDAGs}
            workflowViewError={workflowViewError}
            onSelectWorkflowView={handleSelectWorkflowView}
            onShowAllWorkflows={handleShowAllWorkflows}
            onResetWorkflowView={handleResetWorkflowView}
            onSaveWorkflowView={handleSaveWorkflowView}
            onUpdateWorkflowView={handleUpdateWorkflowView}
            onSetDefaultWorkflowView={handleSetDefaultWorkflowView}
            onSetPinnedWorkflowView={handleSetPinnedWorkflowView}
            onDeleteWorkflowView={handleDeleteWorkflowView}
            onRenameWorkflowView={handleRenameWorkflowView}
            onDeleteDAGs={handleDeleteDAGs}
            canEditDAG={canWriteDAG}
            canPinDAG={canWriteDAG}
            onSetDAGPinned={handleSetDAGPinned}
            resultCount={data.pagination.totalRecords}
            isRequestFiltered={
              !!requestFilters.searchText ||
              requestFilters.searchLabels.length > 0 ||
              requestFilters.activeOnly
            }
            onSetDAGsPinned={handleSetDAGsPinned}
          />
          <div className="mt-3 flex flex-col items-center gap-2">
            {loadMoreError && (
              <div className="text-sm text-error">{loadMoreError}</div>
            )}
            {hasMore ? (
              <>
                <div ref={loadMoreSentinelRef} className="h-4 w-full" />
                {isLoadingMore ? (
                  <div className="text-sm text-muted-foreground">
                    <I18nText text={'Loading more workflows...'} />
                  </div>
                ) : (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void handleLoadMore()}
                  >
                    {loadMoreError ? (
                      <I18nText text={'Retry loading more'} />
                    ) : (
                      <I18nText text={'Load more workflows'} />
                    )}
                  </Button>
                )}
              </>
            ) : dagFiles.length > 0 && !inDesktop ? (
              <div className="text-sm text-muted-foreground">
                <I18nText text={'All workflows are displayed.'} />
              </div>
            ) : null}
          </div>
        </>
      ) : error ? (
        <LoadErrorState
          title={ts("Couldn't load workflows")}
          error={error}
          onRetry={() => void mutate()}
        />
      ) : (
        <PageLoading />
      )}
    </>
  );

  if (!inDesktop) {
    return (
      <div className="flex min-h-full flex-col">
        <DAGListHeader onRefresh={refreshList} />
        {list}
      </div>
    );
  }
  return (
    <div className="flex h-full flex-col">
      <Title>
        <I18nText text={'Workflows'} />
      </Title>
      <PageControls>
        <div
          ref={setToolbar}
          className="flex min-w-0 flex-1 items-center gap-2"
        />
        <RefreshButton onRefresh={refreshList} />
        <CreateDAGButton />
      </PageControls>
      <div className="flex min-h-0 flex-1 flex-col overflow-auto">{list}</div>
    </div>
  );
}

function DAGs() {
  return (
    <PeekHost>
      <DAGsContent />
    </PeekHost>
  );
}

export default DAGs;
