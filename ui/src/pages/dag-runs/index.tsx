// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Layers, List, ListFilter, Search } from 'lucide-react';
import React from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import dayjs from '@/lib/dayjs';
import {
  PathsDagRunsGetParametersQueryBackfill,
  RunBackfillFilter,
  Status,
  ViewSpecType,
  type components,
} from '../../api/v1/schema';
import { HeldContent } from '@/components/HeldContent';
import { PageControls } from '@/components/PageControls';
import { AutocompleteInput } from '@/components/ui/autocomplete-input';
import { Button } from '@/components/ui/button';
import { DateRangePicker } from '@/components/ui/date-range-picker';
import { Input } from '@/components/ui/input';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { LabelCombobox } from '@/components/ui/label-combobox';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { AppBarContext } from '../../contexts/AppBarContext';
import { useCanManageViews } from '../../contexts/AuthContext';
import { useFullBleed } from '../../contexts/LayoutChromeContext';
import { useConfig } from '../../contexts/ConfigContext';
import { useSearchState } from '../../contexts/SearchStateContext';
import { useUserPreferences } from '../../contexts/UserPreference';
import DAGRunBatchActions from '../../features/dag-runs/components/common/DAGRunBatchActions';
import DAGRunGroupedView from '../../features/dag-runs/components/dag-run-list/DAGRunGroupedView';
import DAGRunTable from '../../features/dag-runs/components/dag-run-list/DAGRunTable';
import { ServiceDAGStrip } from '../../features/service-dags/components/ServiceDAGStrip';
import { useServiceDAGs } from '../../features/service-dags/hooks/useServiceDAGs';
import ActivityBars from '../../features/dags/components/dag-list/ActivityBars';
import ServiceActivityStrip from '../../features/dags/components/dag-list/ServiceActivityStrip';
import { useDAGListActivity } from '../../features/dags/hooks/useDAGListActivity';
import { usePaginatedDAGRuns } from '../../features/dag-runs/hooks/dagRunPagination';
import {
  asBackfillFilter,
  buildRunViewSpec,
  dagRunsFilterSetFromView,
  type DAGRunsFilterSet,
  type DAGRunsFilterView,
} from '../../features/dag-runs/lib/runViews';
import { ViewSelector } from '../../features/views/ViewSelector';
import { BackfillRunsFilter } from '../../features/backfills/components/BackfillRunsFilter';
import { useViews, type View } from '../../hooks/useViews';
import { useQuery } from '../../hooks/api';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { useHeldList } from '../../hooks/useHeldList';
import { legacyRunPageRedirectURL } from '../../features/dag-runs/lib/dagRunUrls';
import { useBulkDAGRunSelection } from '../../features/dag-runs/hooks/useBulkDAGRunSelection';
import { PeekHost } from '../../features/peek/PeekHost';
import { withoutPeek } from '../../features/peek/peekParams';
import { WindowFilterBar } from '../../layouts/WindowToolbar';
import { isDesktopSession } from '../../lib/desktopSession';
import { cn } from '../../lib/utils';
import { COMPACT_LABELS, FILLS_PAGE } from '../../lib/windowStyles';
import { withoutWorkspaceLabels } from '../../lib/workspace';
import StatusChip from '@/components/ui/status-chip';
import Title from '@/components/ui/title';
import { I18nText } from '@/i18n/I18nText';
import { useI18n } from '@/i18n/I18nProvider';
import { LoadErrorState } from '@/components/PageStates';
import { BackfillRunsScope } from '@/features/backfills/components/BackfillRunsScope';
import { I18nProps } from '@/i18n/I18nProps';
import { statusLabelText } from '@/lib/status-utils';

type DAGRunsFilters = DAGRunsFilterSet;
type ServiceDAG = components['schemas']['ServiceDAG'];
type DAGListActivity = components['schemas']['DAGListActivity'];

/**
 * The strip of the run history of a service DAG, as in the Workflows list: a
 * placeholder until its activity arrives, and none on a node that gives no
 * activity or for an activity without buckets.
 */
function serviceDAGActivity(
  activity: ReadonlyMap<string, DAGListActivity> | undefined,
  fileName: string
): React.ReactNode {
  if (!activity) {
    return null;
  }
  const read = activity.get(fileName);
  if (!read) {
    return <ActivityBars activity={undefined} fluid />;
  }
  return read.buckets ? (
    <ServiceActivityStrip activity={read} fileName={fileName} fluid />
  ) : null;
}

const ALL_RUNS_VIEW_PARAM = 'all';

/** The run list's backfill parameter for each backfill filter. */
const BACKFILL_QUERY: Record<
  RunBackfillFilter,
  PathsDagRunsGetParametersQueryBackfill | undefined
> = {
  [RunBackfillFilter.all]: undefined,
  [RunBackfillFilter.exclude]: PathsDagRunsGetParametersQueryBackfill.exclude,
  [RunBackfillFilter.only]: PathsDagRunsGetParametersQueryBackfill.only,
};

const RUN_FILTER_QUERY_KEYS = [
  'name',
  'dagRunId',
  'status',
  'backfill',
  'labels',
  'tags',
  'fromDate',
  'toDate',
  'dateMode',
  'preset',
  'specificValue',
  'specificPeriod',
  'view',
] as const;

const areLabelsEqual = (a: string[], b: string[]): boolean => {
  if (a.length !== b.length) return false;
  const sortedA = [...a].sort();
  const sortedB = [...b].sort();
  return sortedA.every((label, i) => label === sortedB[i]);
};

const STATUS_CONFIG: Record<Status, string> = {
  [Status.NotStarted]: 'not_started',
  [Status.Running]: 'running',
  [Status.Failed]: 'failed',
  [Status.Aborted]: 'aborted',
  [Status.Success]: 'succeeded',
  [Status.Queued]: 'queued',
  [Status.PartialSuccess]: 'partially_succeeded',
  [Status.Waiting]: 'waiting',
  [Status.Rejected]: 'rejected',
};

function StatusSelectDisplay({ status }: { status: string }): React.ReactNode {
  if (status === 'all') {
    return <I18nText text="All Statuses" />;
  }

  const statusNum = parseInt(status) as Status;
  const label = STATUS_CONFIG[statusNum];
  if (label) {
    return <I18nText text={statusLabelText(label)} />;
  }

  return null;
}

const areFiltersEqual = (a: DAGRunsFilters, b: DAGRunsFilters): boolean =>
  a.searchText === b.searchText &&
  a.dagRunId === b.dagRunId &&
  a.status === b.status &&
  a.backfill === b.backfill &&
  areLabelsEqual(a.labels, b.labels) &&
  a.fromDate === b.fromDate &&
  a.toDate === b.toDate &&
  a.dateRangeMode === b.dateRangeMode &&
  a.datePreset === b.datePreset &&
  a.specificPeriod === b.specificPeriod &&
  a.specificValue === b.specificValue;

const cloneFilters = (filters: DAGRunsFilters): DAGRunsFilters => ({
  ...filters,
  labels: [...filters.labels],
});

function dagRunsFilterViewFromView(view: View): DAGRunsFilterView {
  return {
    id: view.id,
    name: view.name,
    pinned: view.pinned ?? false,
    filters: dagRunsFilterSetFromView(view),
  };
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

const NAME_SUGGESTION_DEBOUNCE_MS = 300;
const NAME_SUGGESTION_LIMIT = 50;

function DAGRuns() {
  const { ts } = useI18n();
  const location = useLocation();
  const navigate = useNavigate();
  const appBarContext = React.useContext(AppBarContext);
  const config = useConfig();
  const { preferences, updatePreference } = useUserPreferences();
  // The desktop window has one toolbar over a list that fills the page.
  const inDesktop = isDesktopSession();
  const [moreFiltersOpen, setMoreFiltersOpen] = React.useState(false);
  useFullBleed(inDesktop);
  const searchState = useSearchState();
  const remoteKey = appBarContext.selectedRemoteNode || 'local';
  const searchStateScope = JSON.stringify({ remoteNode: remoteKey });
  const canManageRunViews = useCanManageViews();
  const {
    views: sharedRunViews,
    isLoading: runViewsLoading,
    createView,
    updateView,
    deleteView,
  } = useViews(ViewSpecType.run);
  const runViews = React.useMemo(
    () => sharedRunViews.map(dagRunsFilterViewFromView),
    [sharedRunViews]
  );
  const defaultRunViewId = sharedRunViews.find((view) => view.isDefault)?.id;
  const [activeRunViewId, setActiveRunViewId] = React.useState<string | null>(
    null
  );
  // Names the open view as soon as it opens, before the next render.
  const activeRunViewIdRef = React.useRef<string | null>(null);
  const activateRunView = React.useCallback((viewId: string | null) => {
    activeRunViewIdRef.current = viewId;
    setActiveRunViewId(viewId);
  }, []);
  const [runViewError, setRunViewError] = React.useState<string | null>(null);

  // Extract short datetime format from URL if present
  const parseDateFromUrl = React.useCallback(
    (dateParam: string | null): string | undefined => {
      if (!dateParam) return undefined;

      if (/^\d+$/.test(dateParam)) {
        const timestamp = Number(dateParam);
        if (!Number.isNaN(timestamp)) {
          const parsed =
            config.tzOffsetInSec !== undefined
              ? dayjs.unix(timestamp).utcOffset(config.tzOffsetInSec / 60)
              : dayjs.unix(timestamp);
          return parsed.format('YYYY-MM-DDTHH:mm');
        }
      }

      const match = dateParam.match(/^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2})/);
      if (match) {
        return match[1];
      }

      // If the value already looks like a datetime-local string, normalize length
      if (dateParam.includes('T') && dateParam.length >= 16) {
        return dateParam.slice(0, 16);
      }

      return undefined;
    },
    [config.tzOffsetInSec]
  );
  // Convert datetime to unix timestamp (seconds) for API calls
  const formatDateForApi = (
    dateString: string | undefined
  ): number | undefined => {
    if (!dateString) return undefined;

    // Add seconds if they're missing (datetime-local inputs only have HH:mm)
    const dateWithSeconds =
      dateString.split(':').length < 3 ? `${dateString}:00` : dateString;

    // Interpret the wall clock in the configured timezone, never in the
    // browser's, then convert to the Unix timestamp.
    if (config.tzOffsetInSec !== undefined) {
      return dayjs(dateWithSeconds)
        .utcOffset(config.tzOffsetInSec / 60, true)
        .unix();
    } else {
      return dayjs(dateWithSeconds).unix();
    }
  };

  // Default "From" date to the start of current day in the configured timezone
  const getDefaultFromDate = React.useCallback((): string => {
    const now = dayjs();
    // Apply timezone offset and set to beginning of day (00:00)
    const startOfDay =
      config.tzOffsetInSec !== undefined
        ? now.utcOffset(config.tzOffsetInSec / 60).startOf('day')
        : now.startOf('day');
    // Format for datetime-local input (YYYY-MM-DDTHH:mm)
    return startOfDay.format('YYYY-MM-DDTHH:mm');
  }, [config.tzOffsetInSec]);

  const defaultFilters = React.useMemo<DAGRunsFilters>(
    () => ({
      searchText: '',
      dagRunId: '',
      status: 'all',
      backfill: RunBackfillFilter.all,
      labels: [],
      fromDate: getDefaultFromDate(),
      toDate: undefined,
      dateRangeMode: 'preset',
      datePreset: 'today',
      specificPeriod: 'date',
      specificValue: dayjs().format('YYYY-MM-DD'),
    }),
    [getDefaultFromDate]
  );

  // State for search input, dagRun ID, status, labels, and date ranges
  const [searchText, setSearchText] = React.useState(defaultFilters.searchText);
  const [dagRunId, setDagRunId] = React.useState(defaultFilters.dagRunId);
  const [status, setStatus] = React.useState<string>(defaultFilters.status);
  const [backfillFilter, setBackfillFilter] = React.useState(
    defaultFilters.backfill
  );
  const [selectedLabels, setSelectedLabels] = React.useState<string[]>(
    defaultFilters.labels
  );
  const [fromDate, setFromDate] = React.useState<string | undefined>(
    defaultFilters.fromDate
  );
  const [toDate, setToDate] = React.useState<string | undefined>(
    defaultFilters.toDate
  );

  // State for API parameters - these will be formatted with timezone
  const [apiSearchText, setAPISearchText] = React.useState(
    defaultFilters.searchText
  );
  const [apiDagRunId, setApiDagRunId] = React.useState(defaultFilters.dagRunId);
  const [apiStatus, setApiStatus] = React.useState(defaultFilters.status);
  const [apiBackfill, setApiBackfill] = React.useState(defaultFilters.backfill);
  const [apiLabels, setApiLabels] = React.useState<string[]>(
    defaultFilters.labels
  );
  const [apiFromDate, setApiFromDate] = React.useState<string | undefined>(
    defaultFilters.fromDate
  );
  const [apiToDate, setApiToDate] = React.useState<string | undefined>(
    defaultFilters.toDate
  );

  // Links from before the run page replaced the side panel carry the run in
  // ?selectedRunName and ?selectedRunId; they open the run on its workflow page.
  React.useEffect(() => {
    const params = new URLSearchParams(location.search);
    const name = params.get('selectedRunName');
    const dagRunId = params.get('selectedRunId');
    if (!name || !dagRunId) {
      return;
    }
    const tab = params.get('selectedRunTab');
    const legacy = new URLSearchParams(tab ? { tab } : undefined);
    navigate(legacyRunPageRedirectURL(name, dagRunId, legacy, remoteKey), {
      replace: true,
    });
  }, [location.search, navigate, remoteKey]);
  const loadMoreSentinelRef = React.useRef<HTMLDivElement>(null);
  const autoLoadPendingRef = React.useRef(false);

  // View mode comes from user preferences (local storage)
  const viewMode = preferences.dagRunsViewMode;

  // Date range mode: 'preset', 'specific', or 'custom'
  const [dateRangeMode, setDateRangeMode] = React.useState<
    'preset' | 'specific' | 'custom'
  >(defaultFilters.dateRangeMode);
  const [datePreset, setDatePreset] = React.useState<string>(
    defaultFilters.datePreset
  );
  const [specificPeriod, setSpecificPeriod] = React.useState<
    'date' | 'month' | 'year'
  >(defaultFilters.specificPeriod);
  const [specificValue, setSpecificValue] = React.useState<string>(
    defaultFilters.specificValue
  );

  const currentFilters = React.useMemo<DAGRunsFilters>(
    () => ({
      searchText,
      dagRunId,
      status,
      backfill: backfillFilter,
      labels: selectedLabels,
      fromDate,
      toDate,
      dateRangeMode,
      datePreset,
      specificPeriod,
      specificValue,
    }),
    [
      searchText,
      dagRunId,
      status,
      backfillFilter,
      selectedLabels,
      fromDate,
      toDate,
      dateRangeMode,
      datePreset,
      specificPeriod,
      specificValue,
    ]
  );

  const currentFiltersRef = React.useRef(currentFilters);
  React.useEffect(() => {
    currentFiltersRef.current = currentFilters;
  }, [currentFilters]);

  const lastPersistedFiltersRef = React.useRef<DAGRunsFilters | null>(null);
  // The session keeps the filters of the page without a view. A view has its
  // own, which would otherwise come back as the filters of the plain page.
  const persistFilters = React.useCallback(
    (filters: DAGRunsFilters) => {
      if (activeRunViewIdRef.current !== null) {
        return;
      }
      lastPersistedFiltersRef.current = filters;
      searchState.writeState('dagRuns', searchStateScope, filters);
    },
    [searchState, searchStateScope]
  );

  const getPresetDates = React.useCallback(
    (preset: string): { from: string; to?: string } => {
      const now = dayjs();
      const startOfDay =
        config.tzOffsetInSec !== undefined
          ? now.utcOffset(config.tzOffsetInSec / 60).startOf('day')
          : now.startOf('day');

      switch (preset) {
        case 'today':
          return { from: startOfDay.format('YYYY-MM-DDTHH:mm') };
        case 'yesterday':
          return {
            from: startOfDay.subtract(1, 'day').format('YYYY-MM-DDTHH:mm'),
            to: startOfDay.format('YYYY-MM-DDTHH:mm'),
          };
        case 'last7days':
          return {
            from: startOfDay.subtract(7, 'day').format('YYYY-MM-DDTHH:mm'),
          };
        case 'last30days':
          return {
            from: startOfDay.subtract(30, 'day').format('YYYY-MM-DDTHH:mm'),
          };
        case 'thisWeek':
          return {
            from: startOfDay.startOf('week').format('YYYY-MM-DDTHH:mm'),
          };
        case 'thisMonth':
          return {
            from: startOfDay.startOf('month').format('YYYY-MM-DDTHH:mm'),
          };
        default:
          return { from: startOfDay.format('YYYY-MM-DDTHH:mm') };
      }
    },
    [config.tzOffsetInSec]
  );

  const getSpecificPeriodDates = React.useCallback(
    (
      period: 'date' | 'month' | 'year',
      value: string
    ): { from: string; to?: string } => {
      switch (period) {
        case 'date': {
          const date = dayjs(value);
          return {
            from: date.startOf('day').format('YYYY-MM-DDTHH:mm'),
            to: date.startOf('day').add(1, 'day').format('YYYY-MM-DDTHH:mm'),
          };
        }
        case 'month': {
          const date = dayjs(value);
          return {
            from: date.startOf('month').format('YYYY-MM-DDTHH:mm'),
            to: date
              .startOf('month')
              .add(1, 'month')
              .format('YYYY-MM-DDTHH:mm'),
          };
        }
        case 'year': {
          const date = dayjs(value);
          return {
            from: date.startOf('year').format('YYYY-MM-DDTHH:mm'),
            to: date.startOf('year').add(1, 'year').format('YYYY-MM-DDTHH:mm'),
          };
        }
      }
    },
    []
  );

  // Saved run views store relative date filters (preset or specific value);
  // resolve them to concrete dates whenever the view is applied or compared.
  const resolveRunViewFilters = React.useCallback(
    (filters: DAGRunsFilterSet): DAGRunsFilterSet => {
      if (filters.dateRangeMode === 'preset') {
        const dates = getPresetDates(filters.datePreset);
        return { ...filters, fromDate: dates.from, toDate: dates.to };
      }
      if (filters.dateRangeMode === 'specific') {
        const dates = getSpecificPeriodDates(
          filters.specificPeriod,
          filters.specificValue
        );
        return { ...filters, fromDate: dates.from, toDate: dates.to };
      }
      return {
        ...filters,
        fromDate: filters.fromDate ?? defaultFilters.fromDate,
      };
    },
    [defaultFilters, getPresetDates, getSpecificPeriodDates]
  );

  const previousRunScopeRef = React.useRef(searchStateScope);
  // A peek opens and closes without touching the filters, typed or not.
  const filterSearch = withoutPeek(location.search);

  React.useEffect(() => {
    if (runViewsLoading) {
      return;
    }

    // URL parameters belong to the previous node when the scope has just
    // changed; drop them and start from the destination's default view (or
    // All runs), so another node's filters cannot leak in. The ref
    // is only advanced once the cleanup actually runs, so a scope change
    // during view loading is still honored once loading completes.
    const scopeChanged = previousRunScopeRef.current !== searchStateScope;
    if (scopeChanged) {
      previousRunScopeRef.current = searchStateScope;
      setRunViewError(null);
      const clean = new URLSearchParams();
      clean.set('view', defaultRunViewId ?? ALL_RUNS_VIEW_PARAM);
      navigate(
        { pathname: location.pathname, search: `?${clean.toString()}` },
        { replace: true }
      );
      return;
    }

    const params = new URLSearchParams(filterSearch);
    const stored = searchState.readState<DAGRunsFilters>(
      'dagRuns',
      searchStateScope
    );

    const urlFilters: Partial<DAGRunsFilters> = {};
    let hasUrlFilters = false;

    if (params.has('name')) {
      urlFilters.searchText = params.get('name') ?? '';
      hasUrlFilters = true;
    }

    if (params.has('dagRunId')) {
      urlFilters.dagRunId = params.get('dagRunId') ?? '';
      hasUrlFilters = true;
    }

    if (params.has('status')) {
      urlFilters.status = params.get('status') || 'all';
      hasUrlFilters = true;
    }

    if (params.has('backfill')) {
      urlFilters.backfill = asBackfillFilter(params.get('backfill'));
      hasUrlFilters = true;
    }

    if (params.has('labels') || params.has('tags')) {
      const labelsParam = params.get('labels') ?? params.get('tags') ?? '';
      urlFilters.labels = labelsParam
        ? labelsParam
            .split(',')
            .map((t) => t.trim().toLowerCase())
            .filter((t) => t !== '')
            .filter((t) => withoutWorkspaceLabels([t]).length > 0)
        : [];
      hasUrlFilters = true;
    }

    const dateModeParam = params.get('dateMode');
    if (
      dateModeParam === 'preset' ||
      dateModeParam === 'specific' ||
      dateModeParam === 'custom'
    ) {
      urlFilters.dateRangeMode = dateModeParam;
      hasUrlFilters = true;
    }

    // Concrete dates are only meaningful for a custom range; preset and
    // specific modes keep their relative parameters and derive dates fresh.
    // Legacy URLs may carry concrete dates without a dateMode at all — no
    // relative preset can reproduce them, so they are honored as a custom
    // range.
    const usesConcreteDates =
      dateModeParam === 'custom' || dateModeParam === null;
    if (usesConcreteDates && params.has('fromDate')) {
      urlFilters.fromDate = parseDateFromUrl(params.get('fromDate'));
      hasUrlFilters = true;
    }

    if (usesConcreteDates && params.has('toDate')) {
      urlFilters.toDate = parseDateFromUrl(params.get('toDate'));
      hasUrlFilters = true;
    }

    // A URL that carries concrete dates without a dateMode represents a
    // custom range: keep that mode so a later search does not re-derive the
    // historical dates from a relative preset.
    if (
      dateModeParam === null &&
      (params.has('fromDate') || params.has('toDate'))
    ) {
      urlFilters.dateRangeMode = 'custom';
      hasUrlFilters = true;
    }

    if (params.has('preset')) {
      urlFilters.datePreset = params.get('preset') || 'today';
      hasUrlFilters = true;
    }

    const specificPeriodParam = params.get('specificPeriod');
    if (
      specificPeriodParam === 'date' ||
      specificPeriodParam === 'month' ||
      specificPeriodParam === 'year'
    ) {
      urlFilters.specificPeriod = specificPeriodParam;
      hasUrlFilters = true;
    }

    if (params.has('specificValue')) {
      urlFilters.specificValue =
        params.get('specificValue') || defaultFilters.specificValue;
      hasUrlFilters = true;
    }

    let base: DAGRunsFilters = {
      ...defaultFilters,
      ...(stored ?? {}),
    };
    let nextActiveRunViewId: string | null = null;
    const requestedViewId = params.get('view');
    const requestedView =
      requestedViewId === ALL_RUNS_VIEW_PARAM
        ? undefined
        : runViews.find((view) => view.id === requestedViewId);
    const defaultView =
      runViews.find((view) => view.id === defaultRunViewId) ?? undefined;

    if (requestedViewId === ALL_RUNS_VIEW_PARAM) {
      base = cloneFilters(defaultFilters);
    } else if (requestedView) {
      base = resolveRunViewFilters(requestedView.filters);
      nextActiveRunViewId = requestedView.id;
    } else if (!hasUrlFilters && defaultView) {
      base = resolveRunViewFilters(defaultView.filters);
      nextActiveRunViewId = defaultView.id;
    }

    const next = hasUrlFilters ? { ...base, ...urlFilters } : base;
    // Preset and specific modes define their range relative to "now", so they
    // are derived on every restore, wherever the filters came from: the
    // concrete dates a saved view or this session carries were computed when
    // the mode was last picked and may be days old. Legacy URLs carrying
    // concrete dates resolve to a custom range and keep those dates.
    const resolved =
      next.dateRangeMode === 'preset' || next.dateRangeMode === 'specific'
        ? resolveRunViewFilters(next)
        : next;
    const current = currentFiltersRef.current;

    activateRunView(nextActiveRunViewId);
    persistFilters(resolved);

    if (current && areFiltersEqual(current, resolved)) {
      return;
    }

    setSearchText(resolved.searchText);
    setDagRunId(resolved.dagRunId);
    setStatus(resolved.status);
    setBackfillFilter(asBackfillFilter(resolved.backfill));
    setSelectedLabels(resolved.labels);
    setFromDate(resolved.fromDate);
    setToDate(resolved.toDate);
    setDateRangeMode(resolved.dateRangeMode);
    setDatePreset(resolved.datePreset);
    setSpecificPeriod(resolved.specificPeriod);
    setSpecificValue(resolved.specificValue);

    setAPISearchText(resolved.searchText);
    setApiDagRunId(resolved.dagRunId);
    setApiStatus(resolved.status);
    setApiBackfill(asBackfillFilter(resolved.backfill));
    setApiLabels(resolved.labels);
    setApiFromDate(resolved.fromDate);
    setApiToDate(resolved.toDate);
  }, [
    activateRunView,
    defaultFilters,
    defaultRunViewId,
    filterSearch,
    navigate,
    parseDateFromUrl,
    persistFilters,
    resolveRunViewFilters,
    runViews,
    runViewsLoading,
    searchState,
    searchStateScope,
  ]);

  React.useEffect(() => {
    // Persistence must wait for the URL/view restoration to complete:
    // writing the initial default filters before stored state is restored
    // would clobber the session's filters.
    if (runViewsLoading) {
      return;
    }
    const persisted = lastPersistedFiltersRef.current;
    if (persisted && areFiltersEqual(persisted, currentFilters)) {
      return;
    }
    persistFilters(currentFilters);
  }, [currentFilters, persistFilters, runViewsLoading]);

  React.useEffect(() => {
    appBarContext.setTitle('Executions');
  }, [appBarContext]);

  // Fetch available labels for the filter dropdown
  const { data: labelsData } = useQuery(
    '/dags/labels',
    {
      params: {
        query: {
          remoteNode: appBarContext.selectedRemoteNode || 'local',
        },
      },
    },
    {
      revalidateOnFocus: false,
      revalidateIfStale: false,
    }
  );
  const availableLabels = React.useMemo(
    () => withoutWorkspaceLabels(labelsData?.labels ?? []),
    [labelsData?.labels]
  );

  // Match DAG names server-side to feed the name filter autocomplete, so DAGs
  // without loaded runs are suggested too.
  const debouncedSearchText = useDebouncedValue(
    searchText,
    NAME_SUGGESTION_DEBOUNCE_MS
  );
  const dagNameQuery = debouncedSearchText.trim();
  const { data: dagListData } = useQuery(
    '/dags',
    dagNameQuery
      ? {
          params: {
            query: {
              remoteNode: appBarContext.selectedRemoteNode || 'local',
              name: dagNameQuery,
              perPage: NAME_SUGGESTION_LIMIT,
            },
          },
        }
      : null,
    {
      revalidateOnFocus: false,
      revalidateIfStale: false,
    }
  );

  // A link from a backfill lists its runs, from the backfill's start on.
  const backfillId = React.useMemo(
    () => new URLSearchParams(location.search).get('backfillId') ?? '',
    [location.search]
  );
  // The node of the backfill, as its page links to its runs.
  const backfillNode = React.useMemo(
    () =>
      backfillId
        ? (new URLSearchParams(location.search).get('remoteNode') ?? '')
        : '',
    [backfillId, location.search]
  );
  const clearBackfill = React.useCallback(() => {
    const params = new URLSearchParams(location.search);
    params.delete('backfillId');
    const search = params.toString();
    navigate(
      { pathname: location.pathname, search: search ? `?${search}` : '' },
      { replace: true }
    );
  }, [location.pathname, location.search, navigate]);

  // A service DAG restarts without end, so its runs would fill an unfiltered
  // list. A search by name, run ID, status or labels shows them.
  const hideServiceDAGRuns =
    !apiSearchText &&
    !apiDagRunId &&
    apiStatus === 'all' &&
    apiLabels.length === 0 &&
    !backfillId;
  // Each service DAG has a card instead. One read gives the run history of
  // all the cards, as in the Workflows list: no request for each card.
  const { serviceDAGs } = useServiceDAGs({ enabled: hideServiceDAGRuns });
  const serviceFileNames = React.useMemo(
    () => serviceDAGs.map((dag) => dag.fileName),
    [serviceDAGs]
  );
  const serviceActivity = useDAGListActivity(
    serviceFileNames,
    remoteKey,
    hideServiceDAGRuns && serviceFileNames.length > 0
  );
  const renderServiceActivity = React.useCallback(
    (dag: ServiceDAG) => serviceDAGActivity(serviceActivity, dag.fileName),
    [serviceActivity]
  );
  const dagRunQuery = React.useMemo(
    () =>
      // A backfill's runs are a list of their own: the filters and views of
      // the page do not narrow them, and the server lists them from the
      // backfill's start on.
      backfillId
        ? {
            remoteNode:
              backfillNode || appBarContext.selectedRemoteNode || 'local',
            backfillId,
            limit: 100,
          }
        : {
            remoteNode: appBarContext.selectedRemoteNode || 'local',
            name: apiSearchText || undefined,
            dagRunId: apiDagRunId || undefined,
            status: apiStatus !== 'all' ? [parseInt(apiStatus)] : undefined,
            backfill: BACKFILL_QUERY[apiBackfill],
            labels: apiLabels.length > 0 ? apiLabels.join(',') : undefined,
            fromDate: formatDateForApi(apiFromDate),
            toDate: formatDateForApi(apiToDate),
            limit: 100,
            excludeServiceDAGRuns: hideServiceDAGRuns ? true : undefined,
          },
    [
      backfillId,
      backfillNode,
      hideServiceDAGRuns,
      apiDagRunId,
      apiFromDate,
      apiSearchText,
      apiStatus,
      apiBackfill,
      apiLabels,
      apiToDate,
      appBarContext.selectedRemoteNode,
    ]
  );
  const {
    dagRuns,
    error: dagRunsError,
    isInitialLoading,
    isLoadingMore,
    loadMoreError,
    hasMore,
    refresh: refreshDagRuns,
    loadMore: handleLoadMore,
  } = usePaginatedDAGRuns({
    query: dagRunQuery,
  });

  const scrollerRef = React.useRef<HTMLDivElement>(null);
  const { shown, held } = useHeldList(
    {
      dagRuns,
      error: dagRunsError,
      hasMore,
      isLoading: isInitialLoading,
      remoteNode: appBarContext.selectedRemoteNode || 'local',
    },
    !isInitialLoading,
    scrollerRef
  );

  // DAG name suggestions combine name matches with names of runs already
  // loaded, so runs whose DAG is no longer listed are still suggested.
  const dagNameSuggestions = React.useMemo(() => {
    const names = new Set<string>();
    for (const item of dagListData?.dags ?? []) {
      if (item.dag.name) {
        names.add(item.dag.name);
      }
    }
    for (const run of dagRuns) {
      if (run.name) {
        names.add(run.name);
      }
    }
    return [...names];
  }, [dagListData?.dags, dagRuns]);

  const dagRunIdSuggestions = React.useMemo(() => {
    const ids = new Set<string>();
    for (const run of dagRuns) {
      if (run.dagRunId) {
        ids.add(run.dagRunId);
      }
    }
    return [...ids];
  }, [dagRuns]);

  React.useEffect(() => {
    if (!isLoadingMore) {
      autoLoadPendingRef.current = false;
    }
  }, [isLoadingMore]);
  const canAutoLoadMore = supportsIntersectionObserver();
  useAutoLoadMore(
    loadMoreSentinelRef,
    canAutoLoadMore && hasMore && !isLoadingMore && !loadMoreError,
    () => {
      if (autoLoadPendingRef.current) {
        return;
      }
      autoLoadPendingRef.current = true;
      void handleLoadMore();
    }
  );
  const {
    clearSelection,
    replaceSelection,
    selectAllLoaded,
    selectedKeys,
    selectedRuns,
    toggleSelection,
  } = useBulkDAGRunSelection(dagRuns);

  const updateSearchParams = (updates: Record<string, string | undefined>) => {
    const params = new URLSearchParams(location.search);
    if (!('view' in updates) && activeRunViewId) {
      params.set('view', activeRunViewId);
    }
    if ('labels' in updates) {
      params.delete('tags');
    }
    for (const [key, value] of Object.entries(updates)) {
      // An explicit empty string overrides a saved view's value; only
      // undefined removes the parameter.
      if (value !== undefined) {
        params.set(key, value);
      } else {
        params.delete(key);
      }
    }
    const search = params.toString();
    navigate({
      pathname: location.pathname,
      search: search ? `?${search}` : '',
    });
  };

  const searchOverrideKey = (value: string): string | undefined =>
    activeRunViewId !== null ? value : value.length > 0 ? value : undefined;

  const handleSearch = (overrideStatus?: string) => {
    // Use override status if provided, otherwise use current status
    const statusToUse = overrideStatus !== undefined ? overrideStatus : status;

    // Update API state with values
    setAPISearchText(searchText);
    setApiDagRunId(dagRunId);
    setApiStatus(statusToUse);
    setApiBackfill(backfillFilter);
    setApiLabels(selectedLabels);
    setApiFromDate(fromDate);
    setApiToDate(toDate);

    updateSearchParams({
      name: searchOverrideKey(searchText),
      dagRunId: searchOverrideKey(dagRunId),
      status: statusToUse,
      backfill: backfillParam(backfillFilter),
      labels: searchOverrideKey(selectedLabels.join(',')),
      fromDate,
      toDate,
      dateMode: dateRangeMode,
      preset: dateRangeMode === 'preset' ? datePreset : undefined,
      specificValue: dateRangeMode === 'specific' ? specificValue : undefined,
      specificPeriod: dateRangeMode === 'specific' ? specificPeriod : undefined,
    });
  };

  const applyResolvedFilters = React.useCallback((filters: DAGRunsFilters) => {
    setSearchText(filters.searchText);
    setDagRunId(filters.dagRunId);
    setStatus(filters.status);
    setBackfillFilter(asBackfillFilter(filters.backfill));
    setSelectedLabels(filters.labels);
    setFromDate(filters.fromDate);
    setToDate(filters.toDate);
    setDateRangeMode(filters.dateRangeMode);
    setDatePreset(filters.datePreset);
    setSpecificPeriod(filters.specificPeriod);
    setSpecificValue(filters.specificValue);
    setAPISearchText(filters.searchText);
    setApiDagRunId(filters.dagRunId);
    setApiStatus(filters.status);
    setApiBackfill(asBackfillFilter(filters.backfill));
    setApiLabels(filters.labels);
    setApiFromDate(filters.fromDate);
    setApiToDate(filters.toDate);
  }, []);

  const applyRunView = React.useCallback(
    (view: DAGRunsFilterView) => {
      setRunViewError(null);
      const params = new URLSearchParams(location.search);
      const filters = resolveRunViewFilters(view.filters);
      // Apply the filters directly: when the resulting URL is unchanged
      // (for example resetting a view that was selected from the dropdown),
      // the restoration effect has no location change to react to.
      activateRunView(view.id);
      applyResolvedFilters(filters);
      for (const key of RUN_FILTER_QUERY_KEYS) {
        params.delete(key);
      }
      params.set('view', view.id);
      if (filters.searchText) {
        params.set('name', filters.searchText);
      }
      if (filters.dagRunId) {
        params.set('dagRunId', filters.dagRunId);
      }
      if (filters.status && filters.status !== 'all') {
        params.set('status', filters.status);
      }
      if (filters.backfill && filters.backfill !== RunBackfillFilter.all) {
        params.set('backfill', filters.backfill);
      }
      if (filters.labels.length > 0) {
        params.set('labels', filters.labels.join(','));
      }
      params.set('dateMode', filters.dateRangeMode);
      if (filters.dateRangeMode === 'preset') {
        params.set('preset', filters.datePreset);
      } else if (filters.dateRangeMode === 'specific') {
        params.set('specificValue', filters.specificValue);
        params.set('specificPeriod', filters.specificPeriod);
      } else {
        // Only a custom range persists concrete dates; preset and specific
        // modes derive them whenever the view is applied.
        if (filters.fromDate) {
          params.set('fromDate', filters.fromDate);
        }
        if (filters.toDate) {
          params.set('toDate', filters.toDate);
        }
      }
      const search = params.toString();
      navigate(
        { pathname: location.pathname, search: search ? `?${search}` : '' },
        { replace: true }
      );
    },
    [
      activateRunView,
      applyResolvedFilters,
      location.pathname,
      location.search,
      navigate,
      resolveRunViewFilters,
    ]
  );

  const handleSelectRunView = (viewId: string) => {
    const view = runViews.find((item) => item.id === viewId);
    if (view) {
      applyRunView(view);
    }
  };

  const handleShowAllRuns = () => {
    setRunViewError(null);
    // Same rationale as applyRunView: the target URL may already be active,
    // so restore the default filters directly.
    activateRunView(null);
    applyResolvedFilters(cloneFilters(defaultFilters));
    const params = new URLSearchParams(location.search);
    for (const key of RUN_FILTER_QUERY_KEYS) {
      params.delete(key);
    }
    params.set('view', ALL_RUNS_VIEW_PARAM);
    const search = params.toString();
    navigate(
      { pathname: location.pathname, search: search ? `?${search}` : '' },
      { replace: true }
    );
  };

  const handleResetRunView = () => {
    const view = runViews.find((item) => item.id === activeRunViewId);
    if (view) {
      applyRunView(view);
    }
  };

  const handleSaveRunView = async (
    name: string,
    makeDefault: boolean,
    pinned: boolean
  ): Promise<void> => {
    const filters = cloneFilters(currentFiltersRef.current);
    setRunViewError(null);
    try {
      const view = await createView(
        buildRunViewSpec(name, filters, makeDefault, pinned)
      );
      applyRunView(dagRunsFilterViewFromView(view));
    } catch (error) {
      setRunViewError(
        error instanceof Error ? error.message : 'Failed to save run view'
      );
      throw error;
    }
  };

  const handleUpdateRunView = async (): Promise<void> => {
    const view = sharedRunViews.find((item) => item.id === activeRunViewId);
    if (!view) {
      return;
    }
    const filters = cloneFilters(currentFiltersRef.current);
    setRunViewError(null);
    try {
      const updated = await updateView(
        view.id,
        buildRunViewSpec(
          view.name,
          filters,
          view.isDefault ?? false,
          view.pinned ?? false
        )
      );
      applyRunView(dagRunsFilterViewFromView(updated));
    } catch (error) {
      setRunViewError(
        error instanceof Error ? error.message : 'Failed to update run view'
      );
      throw error;
    }
  };

  const handleSetDefaultRunView = async (
    viewId: string | undefined
  ): Promise<void> => {
    const target = sharedRunViews.find(
      (view) => view.id === (viewId ?? defaultRunViewId)
    );
    if (!target) {
      return;
    }
    setRunViewError(null);
    try {
      await updateView(
        target.id,
        buildRunViewSpec(
          target.name,
          dagRunsFilterSetFromView(target),
          viewId !== undefined,
          target.pinned ?? false
        )
      );
    } catch (error) {
      setRunViewError(
        error instanceof Error
          ? error.message
          : 'Failed to update the default run view'
      );
      throw error;
    }
  };

  const handleSetPinnedRunView = async (
    viewId: string,
    pinned: boolean
  ): Promise<void> => {
    const target = sharedRunViews.find((view) => view.id === viewId);
    if (!target) {
      return;
    }
    setRunViewError(null);
    try {
      await updateView(
        target.id,
        buildRunViewSpec(
          target.name,
          dagRunsFilterSetFromView(target),
          target.isDefault ?? false,
          pinned
        )
      );
    } catch (error) {
      setRunViewError(
        error instanceof Error
          ? error.message
          : 'Failed to update the starred run view'
      );
      throw error;
    }
  };

  const handleRenameRunView = async (
    viewId: string,
    name: string
  ): Promise<void> => {
    const target = sharedRunViews.find((view) => view.id === viewId);
    if (!target) {
      return;
    }
    setRunViewError(null);
    try {
      await updateView(
        target.id,
        buildRunViewSpec(
          name,
          dagRunsFilterSetFromView(target),
          target.isDefault ?? false,
          target.pinned ?? false
        )
      );
    } catch (error) {
      setRunViewError(
        error instanceof Error ? error.message : 'Failed to rename run view'
      );
      throw error;
    }
  };

  const handleDeleteRunView = async (viewId: string): Promise<void> => {
    const deletingActiveView = viewId === activeRunViewId;
    setRunViewError(null);
    try {
      await deleteView(viewId);
      if (deletingActiveView) {
        handleShowAllRuns();
      }
    } catch (error) {
      setRunViewError(
        error instanceof Error ? error.message : 'Failed to delete run view'
      );
      throw error;
    }
  };

  // A backfill filter left at all leaves the parameter out, unless a view
  // is active, whose own value it overrides.
  const backfillParam = (value: RunBackfillFilter): string | undefined =>
    activeRunViewId !== null || value !== RunBackfillFilter.all
      ? value
      : undefined;

  const updateBackfill = (value: RunBackfillFilter) => {
    setBackfillFilter(value);
    setApiBackfill(value);
    updateSearchParams({ backfill: backfillParam(value) });
  };

  const handleStatusChange = (value: string) => {
    setStatus(value);
    // Automatically trigger search when status changes
    handleSearch(value);
  };

  const updateLabels = (newLabels: string[]) => {
    setSelectedLabels(newLabels);
    setApiLabels(newLabels);
    updateSearchParams({
      labels: searchOverrideKey(newLabels.join(',')),
    });
  };

  const handleViewModeChange = (value: string) => {
    const newViewMode = value as 'list' | 'grouped';
    updatePreference('dagRunsViewMode', newViewMode);
  };

  const handleDatePresetChange = (preset: string) => {
    setDatePreset(preset);
    const dates = getPresetDates(preset);
    setFromDate(dates.from);
    setToDate(dates.to);
    setApiFromDate(dates.from);
    setApiToDate(dates.to);
    updateSearchParams({
      preset,
      dateMode: 'preset',
      fromDate: dates.from,
      toDate: dates.to,
      specificValue: undefined,
      specificPeriod: undefined,
    });
  };

  const getInputTypeForPeriod = (period: 'date' | 'month' | 'year'): string => {
    switch (period) {
      case 'date':
        return 'date';
      case 'month':
        return 'month';
      case 'year':
        return 'number';
    }
  };

  const handleSpecificPeriodChange = (
    value: string,
    period?: 'date' | 'month' | 'year'
  ) => {
    setSpecificValue(value);
    const periodToUse = period || specificPeriod;
    const dates = getSpecificPeriodDates(periodToUse, value);
    setFromDate(dates.from);
    setToDate(dates.to);
    setApiFromDate(dates.from);
    setApiToDate(dates.to);
    updateSearchParams({
      specificValue: value,
      specificPeriod: periodToUse,
      dateMode: 'specific',
      fromDate: dates.from,
      toDate: dates.to,
    });
  };

  const handleDateRangeModeChange = (
    newMode: 'preset' | 'specific' | 'custom'
  ) => {
    setDateRangeMode(newMode);

    if (newMode === 'preset') {
      // Apply current preset
      const dates = getPresetDates(datePreset);
      setFromDate(dates.from);
      setToDate(dates.to);
      setApiFromDate(dates.from);
      setApiToDate(dates.to);
      updateSearchParams({
        dateMode: newMode,
        preset: datePreset,
        fromDate: dates.from,
        toDate: dates.to,
        specificValue: undefined,
        specificPeriod: undefined,
      });
    } else if (newMode === 'specific') {
      // Apply current specific period value
      const dates = getSpecificPeriodDates(specificPeriod, specificValue);
      setFromDate(dates.from);
      setToDate(dates.to);
      setApiFromDate(dates.from);
      setApiToDate(dates.to);
      updateSearchParams({
        dateMode: newMode,
        specificPeriod,
        specificValue,
        fromDate: dates.from,
        toDate: dates.to,
        preset: undefined,
      });
    } else {
      updateSearchParams({
        dateMode: newMode,
        preset: undefined,
        specificValue: undefined,
        specificPeriod: undefined,
      });
    }
  };

  // One menu of the desktop toolbar has the presets and the other ranges.
  const handleDateRangeChange = (value: string) => {
    if (value === 'specific' || value === 'custom') {
      handleDateRangeModeChange(value);
      return;
    }
    setDateRangeMode('preset');
    handleDatePresetChange(value);
  };

  // Format timezone offset for display
  const formatTimezoneOffset = (): string => {
    if (config.tzOffsetInSec === undefined) return '';

    // Convert seconds to hours and minutes
    const offsetInMinutes = config.tzOffsetInSec / 60;
    const hours = Math.floor(Math.abs(offsetInMinutes) / 60);
    const minutes = Math.abs(offsetInMinutes) % 60;

    // Format with sign and padding
    const sign = offsetInMinutes >= 0 ? '+' : '-';
    const formattedHours = hours.toString().padStart(2, '0');
    const formattedMinutes = minutes.toString().padStart(2, '0');

    return `(${sign}${formattedHours}:${formattedMinutes})`;
  };

  const tzLabel = formatTimezoneOffset();

  const activeRunView = runViews.find((view) => view.id === activeRunViewId);
  const isRunViewEdited = activeRunView
    ? !areFiltersEqual(
        resolveRunViewFilters(activeRunView.filters),
        currentFilters
      )
    : false;
  const isAllRunsView =
    activeRunViewId === null && areFiltersEqual(currentFilters, defaultFilters);

  // Filters in force that only the filter bar of the desktop window shows.
  const hasMoreFilters =
    dagRunId !== '' ||
    backfillFilter !== RunBackfillFilter.all ||
    selectedLabels.length > 0;

  const areRunFiltersSaved = runViews.some((view) =>
    areFiltersEqual(resolveRunViewFilters(view.filters), currentFilters)
  );

  const viewSelector = !backfillId && (
    <ViewSelector
      kind="run"
      views={runViews}
      activeViewId={activeRunViewId}
      defaultViewId={defaultRunViewId}
      isAllView={isAllRunsView}
      isActiveViewEdited={isRunViewEdited}
      canManageViews={canManageRunViews}
      error={runViewError}
      onSelectView={handleSelectRunView}
      onShowAll={handleShowAllRuns}
      onResetView={handleResetRunView}
      onSaveView={handleSaveRunView}
      onUpdateView={handleUpdateRunView}
      onSetDefault={handleSetDefaultRunView}
      onSetPinned={handleSetPinnedRunView}
      onDeleteView={handleDeleteRunView}
      onRenameView={handleRenameRunView}
      filtersAlreadySaved={areRunFiltersSaved}
      compact={inDesktop}
    />
  );
  const viewModeToggle = (
    <I18nProps>
      <ToggleGroup aria-label="View mode" className="h-9 p-0.5 desktop:h-7">
        <I18nProps>
          <ToggleButton
            value="list"
            groupValue={viewMode}
            onClick={() => handleViewModeChange('list')}
            position="first"
            aria-label="List view"
            className="h-8 px-3 desktop:h-6 desktop:px-2"
          >
            <List size={16} className="sm:mr-1.5 desktop:max-lg:mr-0" />
            <span className="hidden sm:inline desktop:max-lg:hidden">
              <I18nText text={'List'} />
            </span>
          </ToggleButton>
        </I18nProps>
        <I18nProps>
          <ToggleButton
            value="grouped"
            groupValue={viewMode}
            onClick={() => handleViewModeChange('grouped')}
            position="last"
            aria-label="Grouped view"
            className="h-8 px-3 desktop:h-6 desktop:px-2"
          >
            <Layers size={16} className="sm:mr-1.5 desktop:max-lg:mr-0" />
            <span className="hidden sm:inline desktop:max-lg:hidden">
              <I18nText text={'Grouped'} />
            </span>
          </ToggleButton>
        </I18nProps>
      </ToggleGroup>
    </I18nProps>
  );
  const nameFilter = (
    <I18nProps>
      <AutocompleteInput
        placeholder="Filter by workflow name..."
        value={searchText}
        onValueChange={setSearchText}
        onEnterPress={() => handleSearch()}
        suggestions={dagNameSuggestions}
        className={inDesktop ? 'pl-7' : 'w-[200px]'}
      />
    </I18nProps>
  );
  const runIdFilter = (
    <I18nProps>
      <AutocompleteInput
        placeholder="Filter by Run ID..."
        value={dagRunId}
        onValueChange={setDagRunId}
        onEnterPress={() => handleSearch()}
        suggestions={dagRunIdSuggestions}
        className="w-[180px]"
      />
    </I18nProps>
  );
  const statusFilter = (
    <Select value={status} onValueChange={handleStatusChange}>
      <I18nProps>
        <SelectTrigger
          aria-label="Status"
          className="w-[150px] desktop:w-[130px] desktop:min-w-20"
        >
          <I18nProps>
            <SelectValue placeholder="Status">
              <StatusSelectDisplay status={status} />
            </SelectValue>
          </I18nProps>
        </SelectTrigger>
      </I18nProps>
      <SelectContent>
        <SelectItem value="all">
          <div className="inline-flex items-center rounded-full border bg-muted border-border text-foreground py-0.5 px-2 text-xs font-medium">
            <I18nText text={'All Statuses'} />
          </div>
        </SelectItem>
        {Object.entries(STATUS_CONFIG).map(([statusValue, label]) => (
          <SelectItem key={statusValue} value={statusValue}>
            <StatusChip status={Number(statusValue) as Status} size="sm">
              {label}
            </StatusChip>
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
  const backfillRunsFilter = (
    <BackfillRunsFilter
      value={backfillFilter}
      onChange={updateBackfill}
      className="w-[170px]"
    />
  );
  const labelFilter = (
    <I18nProps>
      <LabelCombobox
        selectedLabels={selectedLabels}
        onLabelsChange={updateLabels}
        availableLabels={availableLabels}
        placeholder="Filter by labels..."
        className={
          inDesktop
            ? `w-[170px] ${COMPACT_LABELS}`
            : 'h-9 min-w-[170px] max-w-[220px]'
        }
      />
    </I18nProps>
  );
  const searchButton = (
    <Button onClick={() => handleSearch()} className="px-4 font-medium">
      <Search className="mr-1.5 h-4 w-4" />
      <I18nText text={'Search'} />
    </Button>
  );
  const datePresets = (
    <>
      <SelectItem value="today">
        <I18nText text={'Today'} />
      </SelectItem>
      <SelectItem value="yesterday">
        <I18nText text={'Yesterday'} />
      </SelectItem>
      <SelectItem value="last7days">
        <I18nText text={'Last 7 days'} />
      </SelectItem>
      <SelectItem value="last30days">
        <I18nText text={'Last 30 days'} />
      </SelectItem>
      <SelectItem value="thisWeek">
        <I18nText text={'This week'} />
      </SelectItem>
      <SelectItem value="thisMonth">
        <I18nText text={'This month'} />
      </SelectItem>
    </>
  );
  // The fields of a range that is not a preset.
  const dateFields =
    dateRangeMode === 'specific' ? (
      <>
        <Select
          value={specificPeriod}
          onValueChange={(v) => {
            const newPeriod = v as 'date' | 'month' | 'year';
            setSpecificPeriod(newPeriod);
            let newValue: string;
            const parsedDate = dayjs(specificValue);

            if (newPeriod === 'date') {
              newValue = parsedDate.isValid()
                ? parsedDate.format('YYYY-MM-DD')
                : dayjs().format('YYYY-MM-DD');
            } else if (newPeriod === 'month') {
              newValue = parsedDate.isValid()
                ? parsedDate.format('YYYY-MM')
                : dayjs().format('YYYY-MM');
            } else {
              newValue = parsedDate.isValid()
                ? parsedDate.format('YYYY')
                : dayjs().format('YYYY');
            }

            setSpecificValue(newValue);
            handleSpecificPeriodChange(newValue, newPeriod);
          }}
        >
          <I18nProps>
            <SelectTrigger aria-label="Specific period" className="w-[120px]">
              <SelectValue />
            </SelectTrigger>
          </I18nProps>
          <SelectContent>
            <SelectItem value="date">
              <I18nText text={'Date'} />
            </SelectItem>
            <SelectItem value="month">
              <I18nText text={'Month'} />
            </SelectItem>
            <SelectItem value="year">
              <I18nText text={'Year'} />
            </SelectItem>
          </SelectContent>
        </Select>
        <Input
          type={getInputTypeForPeriod(specificPeriod)}
          value={specificValue}
          onChange={(e) => handleSpecificPeriodChange(e.target.value)}
          placeholder={specificPeriod === 'year' ? 'YYYY' : undefined}
          min={specificPeriod === 'year' ? '2000' : undefined}
          max={specificPeriod === 'year' ? '2100' : undefined}
          className="h-9 w-[160px]"
        />
      </>
    ) : (
      <DateRangePicker
        fromDate={fromDate}
        toDate={toDate}
        onFromDateChange={setFromDate}
        onToDateChange={setToDate}
        onEnterPress={() => handleSearch()}
        fromLabel={`From ${tzLabel}`}
        toLabel={`To ${tzLabel}`}
        className="w-full md:w-auto"
      />
    );
  const selectionBar = (
    <DAGRunBatchActions
      selectedRuns={selectedRuns}
      loadedCount={dagRuns.length}
      onSelectAllLoaded={selectAllLoaded}
      onClearSelection={clearSelection}
      onReplaceSelection={replaceSelection}
      onActionComplete={refreshDagRuns}
    />
  );
  const list = (
    <>
      {!inDesktop && selectionBar}
      {/* A service DAG restarts without end, so its runs are not in this list.
            Each dag has a card that opens its latest runs instead. */}
      {hideServiceDAGRuns && (
        <ServiceDAGStrip
          expandable
          renderActivity={renderServiceActivity}
          className={inDesktop ? 'px-3 py-3' : 'px-0 pb-4'}
        />
      )}
      <HeldContent held={held}>
        {shown.error && shown.dagRuns.length === 0 && !shown.isLoading ? (
          <LoadErrorState
            title={ts("Couldn't load runs")}
            error={shown.error}
            onRetry={() => void refreshDagRuns()}
          />
        ) : viewMode === 'list' ? (
          <DAGRunTable
            dagRuns={shown.dagRuns}
            isLoading={shown.isLoading}
            selectedRunKeys={selectedKeys}
            onToggleBulkSelect={toggleSelection}
          />
        ) : (
          <DAGRunGroupedView
            dagRuns={shown.dagRuns}
            isLoading={shown.isLoading}
            selectedRunKeys={selectedKeys}
            onToggleBulkSelect={toggleSelection}
          />
        )}
        <div className="mt-3 flex flex-col items-center gap-2">
          {loadMoreError && (
            <div className="text-sm text-error">{loadMoreError}</div>
          )}
          {shown.hasMore ? (
            <>
              <div ref={loadMoreSentinelRef} className="h-4 w-full" />
              {isLoadingMore ? (
                <div className="text-sm text-muted-foreground">
                  <I18nText text={'Loading more runs...'} />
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
                    <I18nText text={'Load more'} />
                  )}
                </Button>
              )}
            </>
          ) : shown.dagRuns.length > 0 && !inDesktop ? (
            <div className="text-sm text-muted-foreground">
              <I18nText text={'All runs are displayed.'} />
            </div>
          ) : null}
        </div>
      </HeldContent>
    </>
  );

  if (inDesktop) {
    return (
      <div className="flex h-full flex-col">
        <Title>
          <I18nText text={'Executions'} />
        </Title>
        <PageControls>
          {viewSelector}
          <span className="flex-1" />
          {!backfillId && (
            <>
              <div className="relative w-[200px] min-w-16">
                <Search
                  aria-hidden="true"
                  className="pointer-events-none absolute left-2 top-1.5 z-10 size-4 text-muted-foreground"
                />
                {nameFilter}
              </div>
              {statusFilter}
              <Select
                value={dateRangeMode === 'preset' ? datePreset : dateRangeMode}
                onValueChange={handleDateRangeChange}
              >
                <I18nProps>
                  <SelectTrigger
                    aria-label="Date range"
                    className="w-[130px] min-w-20"
                  >
                    <SelectValue />
                  </SelectTrigger>
                </I18nProps>
                <SelectContent>
                  {datePresets}
                  <SelectSeparator />
                  <SelectItem value="specific">
                    <I18nText text={'Specific'} />
                  </SelectItem>
                  <SelectItem value="custom">
                    <I18nText text={'Custom range'} />
                  </SelectItem>
                </SelectContent>
              </Select>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className={cn(
                  'w-7',
                  moreFiltersOpen && 'bg-accent',
                  hasMoreFilters && 'text-primary'
                )}
                title={ts('Filters')}
                aria-label={ts('Filters')}
                aria-expanded={moreFiltersOpen}
                onClick={() => setMoreFiltersOpen(!moreFiltersOpen)}
              >
                <ListFilter />
              </Button>
            </>
          )}
          {viewModeToggle}
        </PageControls>
        {!backfillId && (moreFiltersOpen || dateRangeMode !== 'preset') && (
          <WindowFilterBar>
            {dateRangeMode !== 'preset' && dateFields}
            {moreFiltersOpen && (
              <>
                {runIdFilter}
                {backfillRunsFilter}
                {labelFilter}
              </>
            )}
            {(moreFiltersOpen || dateRangeMode === 'custom') && searchButton}
          </WindowFilterBar>
        )}
        <div
          ref={scrollerRef}
          className={cn(
            'flex min-h-0 flex-1 flex-col overflow-auto',
            FILLS_PAGE,
            // The time zone stands beside the name of its column.
            '[&_th]:px-2 [&_th>div]:inline [&_th>div+div]:ml-1'
          )}
        >
          {backfillId && (
            <div className="px-3 pt-3">
              <BackfillRunsScope
                backfillId={backfillId}
                onClear={clearBackfill}
              />
            </div>
          )}
          {list}
        </div>
        {selectionBar}
      </div>
    );
  }

  return (
    <div>
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
          <Title>
            <I18nText text={'Executions'} />
          </Title>
          {viewSelector}
        </div>
        {viewModeToggle}
      </div>
      <div>
        {backfillId ? (
          <BackfillRunsScope backfillId={backfillId} onClear={clearBackfill} />
        ) : (
          <div className="mb-2 space-y-2">
            <div className="flex flex-wrap items-center gap-2">
              {nameFilter}
              {runIdFilter}
              {statusFilter}
              {backfillRunsFilter}
              {labelFilter}
              {searchButton}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <I18nProps>
                <ToggleGroup aria-label="Date range mode" className="h-9 p-0.5">
                  <I18nProps>
                    <ToggleButton
                      value="preset"
                      groupValue={dateRangeMode}
                      onClick={() => handleDateRangeModeChange('preset')}
                      position="first"
                      aria-label="Quick select"
                      className="h-8 px-3"
                    >
                      <I18nText text={'Quick'} />
                    </ToggleButton>
                  </I18nProps>
                  <I18nProps>
                    <ToggleButton
                      value="specific"
                      groupValue={dateRangeMode}
                      onClick={() => handleDateRangeModeChange('specific')}
                      position="middle"
                      aria-label="Specific date/month/year"
                      className="h-8 px-3"
                    >
                      <I18nText text={'Specific'} />
                    </ToggleButton>
                  </I18nProps>
                  <I18nProps>
                    <ToggleButton
                      value="custom"
                      groupValue={dateRangeMode}
                      onClick={() => handleDateRangeModeChange('custom')}
                      position="last"
                      aria-label="Custom range"
                      className="h-8 px-3"
                    >
                      <I18nText text={'Custom'} />
                    </ToggleButton>
                  </I18nProps>
                </ToggleGroup>
              </I18nProps>
              {dateRangeMode === 'preset' ? (
                <Select
                  value={datePreset}
                  onValueChange={handleDatePresetChange}
                >
                  <I18nProps>
                    <SelectTrigger
                      aria-label="Date preset"
                      className="w-[180px]"
                    >
                      <I18nProps>
                        <SelectValue placeholder="Select period" />
                      </I18nProps>
                    </SelectTrigger>
                  </I18nProps>
                  <SelectContent>{datePresets}</SelectContent>
                </Select>
              ) : (
                dateFields
              )}
            </div>
          </div>
        )}
        {list}
      </div>
    </div>
  );
}

function DAGRunsPage() {
  return (
    <PeekHost>
      <DAGRuns />
    </PeekHost>
  );
}

export default DAGRunsPage;
