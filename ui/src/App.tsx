// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronDown, ChevronUp, Maximize2, X } from 'lucide-react';
import React from 'react';
import { createPortal } from 'react-dom';
import {
  BrowserRouter,
  Navigate,
  Route,
  Routes,
  useLocation,
} from 'react-router-dom';
import { SWRConfig, mutate as globalMutate } from 'swr';

import { LicenseFeaturePrompt } from '@/components/LicenseFeaturePrompt';
import { hasActiveLicense, type LicensedFeature } from '@/lib/license';
import { preloadedLazy } from '@/lib/preloadedLazy';

import { ProtectedRoute } from './components/ProtectedRoute';
import { QueryFeedback } from './components/QueryFeedback';
import { ErrorModalProvider } from '@/components/ui/error-modal';
import { ToastProvider } from '@/components/ui/simple-toast';
import { WorkspaceLoading } from '@/features/workflow-workspace/WorkspaceLoading';
import { useDAGDetailsQuery } from '@/features/dags/hooks/useDAGDetailsQuery';
import { useDAGSpecQuery } from '@/features/dags/components/dag-editor/useDAGSpecQuery';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { PREFETCH_OPTIONS } from '@/hooks/queryUtils';
import RunProgressStack from '@/features/dags/components/dag-execution/RunProgressStack';
import LegacyRunRedirect from './pages/dag-runs/LegacyRunRedirect';
import { LogTabs } from './pages/event-logs/LogTabs';
import { AppBarContext } from './contexts/AppBarContext';
import {
  NamespaceProvider,
  useNamespaces,
  useRequestNamespace,
} from './contexts/NamespaceContext';
import { NamespaceLinkGate } from './components/namespace/NamespaceLinkGate';
import { NamespaceLinkSync } from './components/namespace/NamespaceLinkSync';
import { RemoteNodeLinkGate } from './components/RemoteNodeLinkGate';
import {
  AuthProvider,
  useCanAccessGitSync,
  useCanManageAPIKeys,
  useIsAdmin,
} from './contexts/AuthContext';
import { Config, ConfigContext, useConfig } from './contexts/ConfigContext';
import { useHasFeature, useLicense } from './hooks/useLicense';
import { SchemaProvider } from './contexts/SchemaContext';
import { SearchStateProvider } from './contexts/SearchStateContext';
import {
  UserPreferencesProvider,
  useResolvedTheme,
} from './contexts/UserPreference';
import Layout from './layouts/Layout';
import fetchJson from './lib/fetchJson';
import { fetchWithTimeout, shouldRetryQueryError } from './lib/requestTimeout';
import { useClient } from './hooks/api';
import { useNamespaceState } from './hooks/useNamespaceState';
import { LicenseProvider } from './components/LicenseProvider';
import { addAuthSessionListener, getAuthToken } from './lib/authSession';
import { isDesktopSession } from './lib/desktopSession';
import {
  getStoredWorkspaceSelection,
  persistWorkspaceSelection,
  sanitizeWorkspaceName,
  sanitizeWorkspaceSelection,
  WorkspaceKind,
  workspaceNameForSelection,
  type WorkspaceSelection,
} from './lib/workspace';
import { UserRole } from './api/v1/schema';
import LoginPage from './pages/login';
import SetupPage from './pages/setup';
import { PageLoading } from '@/components/PageStates';
import { I18nProvider, useI18n } from '@/i18n/I18nProvider';
import { IconButton } from '@/components/ui/icon-button';
import { LayoutChromeContext } from '@/contexts/LayoutChromeContext';
import {
  OverlayResizeHandle,
  useOverlayWidth,
} from '@/features/peek/OverlayResizeHandle';
import { useOpenPage } from '@/features/dag-runs/lib/useOpenPage';
import { overlayStepOfKey } from '@/features/peek/overlayKeys';
import { peekPageURL, type PeekTarget } from '@/features/peek/peekParams';
import {
  useWorkflowOverlay,
  WorkflowOverlayProvider,
} from '@/features/peek/WorkflowOverlay';
import { escFree } from '@/features/workflow-workspace/canvas/escFree';
import { useOverlayExit } from '@/features/peek/useOverlayExit';
import { cn } from '@/lib/utils';
import { translateStatic } from '@/i18n/translateStatic';
import { I18nText } from '@/i18n/I18nText';

const AdministrationPage = React.lazy(() => import('./pages/administration'));
const APIKeysPage = React.lazy(() => import('./pages/api-keys'));
const ServiceAccountsPage = React.lazy(
  () => import('./pages/service-accounts')
);
const ServiceAccountPage = React.lazy(
  () => import('./pages/service-accounts/ServiceAccountPage')
);
const APIDocsPage = React.lazy(() => import('./pages/api-docs'));
const ArtifactsPage = React.lazy(() => import('./pages/artifacts'));
const AuditLogsPage = React.lazy(() => import('./pages/audit-logs'));
const BaseConfigPage = React.lazy(() => import('./pages/base-config'));
const CalendarsPage = React.lazy(() => import('./pages/calendars'));
const CalendarPage = React.lazy(() => import('./pages/calendars/calendar'));
const DAGRuns = React.lazy(() => import('./pages/dag-runs'));
const DAGs = React.lazy(() => import('./pages/dags'));
// The workflow page opens from most pages: its code preloads while the
// browser is idle (see preloadWhenIdle), and once loaded it renders at once.
const workflowPage = preloadedLazy(() => import('./pages/dags/dag'));
const loadWorkflowPage = workflowPage.preload;
const DAGDetails = workflowPage.Component;
const WikiPage = React.lazy(() => import('./pages/wiki'));
const EventLogsPage = React.lazy(() => import('./pages/event-logs'));
const GitSyncPage = React.lazy(() => import('./pages/git-sync'));
const HomePage = React.lazy(() => import('./pages/home'));
const IncidentPoliciesPage = React.lazy(
  () => import('./pages/incident-policies')
);
const IncidentProvidersPage = React.lazy(
  () => import('./pages/incident-providers')
);
const IncidentsPage = React.lazy(() => import('./pages/incidents'));
const IntegrationsPage = React.lazy(() => import('./pages/integrations'));
const ConnectionsPage = React.lazy(() => import('./pages/connections'));
const ConnectionPage = React.lazy(
  () => import('./pages/connections/ConnectionPage')
);
const NotFoundPage = React.lazy(() => import('./pages/not-found'));
const NotificationChannelsPage = React.lazy(
  () => import('./pages/notification-channels')
);
const NotificationRulesPage = React.lazy(
  () => import('./pages/notification-rules')
);
const NodesPage = React.lazy(() => import('./pages/nodes'));
const NotificationsPage = React.lazy(() => import('./pages/notifications'));
const OverviewPage = React.lazy(() => import('./pages/overview'));
const ViewPage = React.lazy(() => import('./pages/views'));
const ProfilesPage = React.lazy(() => import('./pages/profiles'));
const NamespacesPage = React.lazy(() => import('./pages/namespaces'));
const MigrationReportPage = React.lazy(
  () => import('./pages/namespaces/migration-report')
);
const LibraryPage = React.lazy(() => import('./pages/library'));
const LibraryDAGPage = React.lazy(() => import('./pages/library/dag'));
const SkillsPage = React.lazy(() => import('./pages/skills'));
const SkillPage = React.lazy(() => import('./pages/skills/skill'));
const SandboxesPage = React.lazy(() => import('./pages/sandboxes'));
const SandboxPage = React.lazy(() => import('./pages/sandboxes/sandbox'));
const Queues = React.lazy(() => import('./pages/queues'));
const QueueDetailsPage = React.lazy(() => import('./pages/queues/queue'));
const BackfillPage = React.lazy(() => import('./pages/backfills/backfill'));
const Search = React.lazy(() => import('./pages/search'));
const SettingsPage = React.lazy(() => import('./pages/settings'));
const SystemStatus = React.lazy(() => import('./pages/system-status'));
const WorkerScreens = React.lazy(() => import('./pages/worker-screens'));
const TerminalPage = React.lazy(() => import('./pages/terminal'));
const UsersPage = React.lazy(() => import('./pages/users'));
const WebhooksPage = React.lazy(() => import('./pages/webhooks'));

type Props = {
  config: Config;
};

const REMOTE_NODE_STORAGE_KEY = 'dagu-selected-remote-node';
// A desktop session offers no remote node; the browser does (Spec 110).
const DESKTOP_REMOTE_NODES = ['local'];
const STATIC_PAGE_TITLES = new Set([
  'API Docs',
  'API Keys',
  'Artifacts',
  'Audit Logs',
  'Base Config',
  'Calendars',
  'Cockpit',
  'Events',
  'Executions',
  'Git Sync',
  'Incident Connections',
  'Incident Routing',
  'Incidents',
  'License',
  'Nodes',
  'Notification Channels',
  'Notification Rules',
  'Notifications',
  'Profiles & Secrets',
  'Queue',
  'Queues',
  'Remote Nodes',
  'Search',
  'Service Accounts',
  'System Status',
  'Terminal',
  'Timeline',
  'User Management',
  'Webhooks',
  'Wiki',
  'Workers',
  'Workflows',
]);
// While namespaces are on, the namespace takes the place of the workspace: no
// workspace is offered or filtered by.
const NO_WORKSPACES: Config['initialWorkspaces'] = [];
const ALL_WORKSPACES: WorkspaceSelection = { kind: WorkspaceKind.all };
const WORKSPACE_SENSITIVE_TARGET_PATH_PREFIXES = [
  '/dags/{fileName}',
  '/dag-runs/{name}/{dagRunId}',
] as const;

function LegacyWikiRouteRedirect() {
  const location = useLocation();
  const suffix = location.pathname.replace(/^\/docs/, '');
  return (
    <Navigate to={`/wiki${suffix}${location.search}${location.hash}`} replace />
  );
}

/** Sends a page of releases with projects to its namespaces page. */
function LegacyNamespacesRouteRedirect() {
  const location = useLocation();
  const suffix = location.pathname.replace(/^\/projects/i, '');
  return (
    <Navigate
      to={`/namespaces${suffix}${location.search}${location.hash}`}
      replace
    />
  );
}

/**
 * Sends a page that became a section of Settings there, keeping the query
 * and, unless the section is named, the hash.
 */
function SettingsRedirect({ section }: { section?: string }) {
  const location = useLocation();
  const hash = section ? `#${section}` : location.hash;
  return <Navigate to={`/settings${location.search}${hash}`} replace />;
}

function isWorkspaceSensitiveTargetPath(path: unknown): boolean {
  return (
    typeof path === 'string' &&
    WORKSPACE_SENSITIVE_TARGET_PATH_PREFIXES.some((prefix) =>
      path.startsWith(prefix)
    )
  );
}

function isWorkspaceScopedSWRKey(key: unknown): boolean {
  if (!Array.isArray(key) || key.length < 3) {
    return false;
  }

  if (isWorkspaceSensitiveTargetPath(key[1])) {
    return true;
  }

  const init = key[2];
  if (!init || typeof init !== 'object') {
    return false;
  }

  const query = (init as { params?: { query?: Record<string, unknown> } })
    .params?.query;
  return !!query && Object.prototype.hasOwnProperty.call(query, 'workspace');
}

function parseRemoteNodes(remoteNodesConfig: string): string[] {
  const nodes = remoteNodesConfig
    .split(',')
    .filter(Boolean)
    .map((node) => node.trim());
  if (!nodes.includes('local')) {
    nodes.unshift('local');
  }
  return nodes;
}

function getStoredRemoteNode(validNodes: string[]): string {
  const storedNode = localStorage.getItem(REMOTE_NODE_STORAGE_KEY);
  if (storedNode && validNodes.includes(storedNode)) {
    return storedNode;
  }
  return 'local';
}

// Helper to wrap admin-only elements
function AdminElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement {
  return (
    <ProtectedRoute requiredRole={UserRole.admin}>{children}</ProtectedRoute>
  );
}

/**
 * Guards the pages that manage namespaces: admins only, and only while the
 * selected node serves namespaces.
 */
function NamespacesAdminElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement {
  const { enabled } = useNamespaces();
  if (!enabled) return <NotFoundPage />;
  return <AdminElement>{children}</AdminElement>;
}

/** Guards the pages that exist only while the selected node serves namespaces. */
function NamespacesOnElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement {
  const { enabled } = useNamespaces();
  if (!enabled) return <NotFoundPage />;
  return children;
}

function GitSyncElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement | null {
  const { enabled: namespacesOn, loaded } = useNamespaces();
  const canAccess = useCanAccessGitSync();
  // The role in the selected namespace decides once the list answers.
  if (namespacesOn && !loaded) return null;
  if (!canAccess) return <Navigate to="/" replace />;
  return children;
}

/**
 * Adds the remote nodes kept on the server to the node selector, which
 * otherwise offers those of the server configuration. Only an admin can
 * list them, so nothing is read for anyone else.
 */
function RemoteNodeNames(): null {
  const config = useConfig();
  const isAdmin = useIsAdmin();
  const { setRemoteNodes } = React.useContext(AppBarContext);

  React.useEffect(() => {
    if (!isAdmin || isDesktopSession()) {
      return;
    }

    const fetchRemoteNodeNames = async () => {
      try {
        const token = getAuthToken();
        const headers: Record<string, string> = { Accept: 'application/json' };
        if (token) {
          headers['Authorization'] = `Bearer ${token}`;
        }
        const response = await fetchWithTimeout(
          `${config.apiURL}/remote-nodes?remoteNode=local`,
          { headers }
        );
        if (!response.ok) return;
        const data = await response.json();
        const nodes: { name: string }[] = data.remoteNodes || [];
        if (nodes.length > 0) {
          const names = [
            'local',
            ...nodes.map((n: { name: string }) => n.name),
          ];
          setRemoteNodes([...new Set(names)]);
        }
      } catch {
        // Silently fall back to template-provided nodes
      }
    };
    fetchRemoteNodeNames();
  }, [config.apiURL, isAdmin, setRemoteNodes]);

  return null;
}

/**
 * Guards the API keys and service accounts pages: admins, and while namespaces
 * are on, managers of a namespace, who manage the keys and accounts limited to
 * the namespaces they manage.
 */
function APIKeysElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement | null {
  const { enabled: namespacesOn, loaded } = useNamespaces();
  const canManage = useCanManageAPIKeys();
  if (canManage) return children;
  // The roles in namespaces decide once the list answers.
  if (namespacesOn && !loaded) return null;
  return <Navigate to="/" replace />;
}

type RoleElementProps = {
  children: React.ReactElement;
  /** Whether the page works on one namespace; see ProtectedRoute. */
  namespaceScoped?: boolean;
};

function ManagerElement({
  children,
  namespaceScoped,
}: RoleElementProps): React.ReactElement {
  return (
    <ProtectedRoute
      requiredRole={UserRole.manager}
      namespaceScoped={namespaceScoped}
    >
      {children}
    </ProtectedRoute>
  );
}

function DeveloperElement({
  children,
  namespaceScoped,
}: RoleElementProps): React.ReactElement {
  return (
    <ProtectedRoute
      requiredRole={UserRole.developer}
      namespaceScoped={namespaceScoped}
    >
      {children}
    </ProtectedRoute>
  );
}

/**
 * Guards the notification channels page. Channels serve every namespace, so
 * while namespaces are on only admins change them.
 */
function NotificationChannelsElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement {
  const { enabled } = useNamespaces();
  return (
    <ProtectedRoute
      requiredRole={enabled ? UserRole.admin : UserRole.developer}
    >
      {children}
    </ProtectedRoute>
  );
}

/**
 * Guards the worker screens page. It shows this server's workers, whose
 * screens show the runs of every namespace, so while this server serves
 * namespaces only admins open it.
 */
function WorkerScreensElement({
  children,
}: {
  children: React.ReactElement;
}): React.ReactElement {
  const { namespacesEnabled } = useConfig();
  return (
    <ProtectedRoute
      requiredRole={namespacesEnabled ? UserRole.admin : UserRole.developer}
    >
      {children}
    </ProtectedRoute>
  );
}

function LicensedRoute({
  feature,
  children,
}: {
  feature: LicensedFeature;
  children: React.ReactElement;
}): React.ReactElement {
  const hasFeature = useHasFeature(feature);
  if (hasFeature) return children;
  return <LicenseFeaturePrompt feature={feature} headingLevel={1} />;
}

function ActiveLicenseDeveloperElement({
  children,
  namespaceScoped,
}: RoleElementProps): React.ReactElement {
  const license = useLicense();
  const licensed = hasActiveLicense(license);
  return (
    <DeveloperElement namespaceScoped={namespaceScoped}>
      {licensed ? (
        children
      ) : (
        <LicenseFeaturePrompt feature="incidents" headingLevel={1} />
      )}
    </DeveloperElement>
  );
}

type LazyRouteErrorBoundaryProps = {
  children: React.ReactNode;
};

type LazyRouteErrorBoundaryState = {
  hasError: boolean;
};

class LazyRouteErrorBoundary extends React.Component<
  LazyRouteErrorBoundaryProps,
  LazyRouteErrorBoundaryState
> {
  state: LazyRouteErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): LazyRouteErrorBoundaryState {
    return { hasError: true };
  }

  render(): React.ReactNode {
    if (this.state.hasError) {
      return (
        <div
          role="alert"
          className="flex h-full flex-col items-center justify-center gap-4 p-8 text-center"
        >
          <h2 className="text-xl font-semibold">
            <I18nText text={'Unable to load this page'} />
          </h2>
          <p className="max-w-md text-sm text-muted-foreground">
            <I18nText
              text={
                'The page may have changed since this tab was opened. Reload to use the latest version.'
              }
            />
          </p>
          <button
            type="button"
            className="rounded-md bg-primary-fill px-4 py-2 text-sm font-medium text-primary-foreground"
            onClick={() => window.location.reload()}
          >
            <I18nText text={'Reload'} />
          </button>
        </div>
      );
    }

    return this.props.children;
  }
}

/**
 * The fallback while a page chunk loads. A workflow page gets its own loading
 * frame, so that the bar is in place from the first paint.
 */
function RouteFallback(): React.ReactElement {
  const { pathname } = useLocation();
  const workflow = /^\/dags\/([^/]+)/.exec(pathname);
  if (workflow) {
    let name = workflow[1]!;
    try {
      name = decodeURIComponent(name);
    } catch {
      // A name that is not valid text stays as it is.
    }
    return <WorkspaceLoading fileName={name} />;
  }
  return <PageLoading />;
}

// How long the preload waits for an idle moment before it runs anyway.
const IDLE_PRELOAD_TIMEOUT_MS = 5000;

/**
 * Loads the code of the workflow page, its canvas included, once the browser
 * is idle, so that opening a workflow does not wait for it. Returns a cancel
 * function.
 */
function preloadWhenIdle(): () => void {
  const preload = () => {
    void loadWorkflowPage().catch(() => {
      // A failed preload is retried by the page when it opens.
    });
  };
  if (typeof window.requestIdleCallback === 'function') {
    const id = window.requestIdleCallback(preload, {
      timeout: IDLE_PRELOAD_TIMEOUT_MS,
    });
    return () => window.cancelIdleCallback(id);
  }
  const id = window.setTimeout(preload, IDLE_PRELOAD_TIMEOUT_MS);
  return () => window.clearTimeout(id);
}

function LazyRoutes({
  children,
}: {
  children: React.ReactNode;
}): React.ReactElement {
  // While a workflow page shows over the page, the page keeps its location
  // and takes no input. The routes always get a location: with one, they
  // render under a provider of their own, and a switch between none and one
  // would mount the page again and lose its state.
  const overlay = useWorkflowOverlay();
  const location = useLocation();
  const shown = overlay?.background ?? location;
  // A page of another namespace mounts anew, so that no state of the page
  // shown before, such as an edit, applies to it.
  const namespace = useRequestNamespace();
  // The page below renders again only for its own location: a change of the
  // overlay over it would render the whole page for nothing.
  const routes = React.useMemo(
    () => (
      <Routes key={namespace} location={shown}>
        {children}
      </Routes>
    ),
    [namespace, shown, children]
  );
  return (
    <LazyRouteErrorBoundary>
      <React.Suspense fallback={<RouteFallback />}>
        <div className="contents" inert={overlay?.isOpen || undefined}>
          <RemoteNodeLinkGate>
            <NamespaceLinkGate location={shown}>{routes}</NamespaceLinkGate>
          </RemoteNodeLinkGate>
        </div>
      </React.Suspense>
    </LazyRouteErrorBoundary>
  );
}

/**
 * Asks for the details and the spec of the workflow of a row, with the keys
 * that the workflow page reads, so that the page mounts on their answers.
 */
function usePrefetchWorkflow(target: PeekTarget | null): void {
  const remoteNode = useRemoteNode();
  const fileName = target?.dag ?? '';
  const enabled = fileName !== '';
  useDAGDetailsQuery(fileName, remoteNode, PREFETCH_OPTIONS, enabled);
  useDAGSpecQuery(fileName, remoteNode, PREFETCH_OPTIONS, enabled);
}

/**
 * A row that a step of the overlay can show: its workflow is read ahead,
 * so that the step shows it at once instead of the loading frame.
 */
function PrefetchWorkflow({ target }: { target: PeekTarget }): null {
  usePrefetchWorkflow(target);
  return null;
}

/**
 * The overlay from the click until the URL names the workflow. It reads
 * the workflow meanwhile.
 */
function OverlayLoading({
  target,
}: {
  target: PeekTarget | null;
}): React.ReactElement {
  const remoteNode = useRemoteNode();
  const fileName = target?.dag ?? '';
  usePrefetchWorkflow(target);
  // The frame of the page that the URL is about to name.
  return (
    <WorkspaceLoading
      fileName={fileName}
      url={target ? peekPageURL(target, remoteNode) : undefined}
    />
  );
}

/** Keeps the title of the tab as the page below set it. */
function keepTitle(): void {
  return;
}

/**
 * The workflow page over the page that opened it, as a sheet from the
 * right. The backdrop, the close button and an Esc that the workflow page
 * leaves go back to the page below; the expand button keeps the workflow
 * page as the page.
 */
function WorkflowOverlayHost(): React.ReactElement | null {
  const overlay = useWorkflowOverlay();
  const { ts } = useI18n();
  // The page below keeps the title of the tab: a title from the workflow
  // page made that page set its own again, and both rendered each time.
  const appBar = React.useContext(AppBarContext);
  const overlayAppBar = React.useMemo(
    () => ({ ...appBar, setTitle: keepTitle }),
    [appBar]
  );
  const location = useLocation();
  const namespace = useRequestNamespace();
  const openPage = useOpenPage();
  const panelRef = React.useRef<HTMLElement>(null);
  const overlayWidth = useOverlayWidth();
  const isOpen = overlay?.isOpen ?? false;
  // The workflow page and the page below, as they were while open: the
  // panel shows that page while it slides out, and slides out only for a
  // return to the page below.
  const below = overlay?.background ?? null;
  const [shown, setShown] = React.useState<{
    panel: typeof location;
    below: typeof location;
  } | null>(null);
  if (isOpen && below && (shown?.panel !== location || shown.below !== below)) {
    setShown({ panel: location, below });
  }
  const closing = useOverlayExit(
    isOpen,
    shown !== null &&
      location.pathname === shown.below.pathname &&
      location.search === shown.below.search
  );
  const close = overlay?.close;
  const step = overlay?.step;
  React.useEffect(() => {
    if (!isOpen || !close || !step) return;
    // The window hears a key after the handlers of the workflow page. Up and
    // Down step through the rows of the page below, as the list does.
    const onKeyDown = (event: KeyboardEvent) => {
      if (escFree(event)) {
        close();
        return;
      }
      const delta = overlayStepOfKey(event);
      if (delta === null) return;
      event.preventDefault();
      step(delta);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isOpen, close, step]);
  if (!overlay || !shown || (!isOpen && !closing)) return null;
  // The panel slides in from the right and back out, over a light dim of the
  // page below. A closing panel takes no input and leaves the a11y tree.
  return createPortal(
    <div
      className={cn('fixed inset-0 z-40', closing && 'pointer-events-none')}
      aria-hidden={closing || undefined}
      inert={closing || undefined}
    >
      <div
        aria-hidden="true"
        className={cn(
          'absolute inset-0 bg-black/20 transition-opacity duration-200 ease-out starting:opacity-0 motion-reduce:transition-none',
          closing && 'opacity-0'
        )}
        onClick={overlay.close}
      />
      {/* A panel inset from the window, so that the dimmed page below shows
          around it: a layer over the page, not a new page. */}
      <section
        role="dialog"
        aria-modal="true"
        aria-label={ts('Workflow')}
        ref={panelRef}
        // The width that the user set applies from md: a narrow window shows
        // the panel at full width.
        style={
          overlayWidth.width === null
            ? undefined
            : ({
                '--overlay-width': `${overlayWidth.width}px`,
              } as React.CSSProperties)
        }
        className={cn(
          'absolute inset-0 flex min-w-0 flex-col bg-background shadow-lg transition-[translate,opacity] duration-200 ease-out starting:translate-x-full starting:opacity-0 motion-reduce:transition-none md:inset-y-3 md:left-auto md:right-3 md:w-[var(--overlay-width,min(76rem,calc(100vw-18rem)))] md:max-w-[calc(100vw-6rem)] md:rounded-xl md:border md:border-border',
          closing && 'translate-x-full opacity-0'
        )}
      >
        <OverlayResizeHandle
          width={() => panelRef.current?.getBoundingClientRect().width ?? 0}
          onResize={overlayWidth.set}
          onReset={overlayWidth.reset}
        />
        <div className="flex h-8 shrink-0 items-center justify-end gap-1 border-b border-border px-2">
          <IconButton
            icon={ChevronUp}
            size="sm"
            label={ts('Previous')}
            shortcut="↑"
            disabled={!overlay.canStep(-1)}
            onClick={() => overlay.step(-1)}
          />
          <IconButton
            icon={ChevronDown}
            size="sm"
            label={ts('Next')}
            shortcut="↓"
            disabled={!overlay.canStep(1)}
            onClick={() => overlay.step(1)}
          />
          <span className="mx-0.5 h-4 w-px bg-border" aria-hidden="true" />
          <IconButton
            icon={Maximize2}
            size="sm"
            label={ts('Open workflow')}
            description={ts('Cmd/Ctrl+Click for new tab')}
            onClick={(event) => {
              // The URL is the workflow page: a new tab opens it alone.
              if (event.metaKey || event.ctrlKey) {
                openPage(`${location.pathname}${location.search}`, event);
                return;
              }
              overlay.expand();
            }}
          />
          <IconButton
            icon={X}
            size="sm"
            label={ts('Close')}
            onClick={overlay.close}
          />
        </div>
        {isOpen &&
          overlay.neighbours.map((row) => (
            <PrefetchWorkflow
              key={`${row.dag}\u0000${row.run ?? ''}`}
              target={row}
            />
          ))}
        <div className="relative flex min-h-0 flex-1 flex-col overflow-hidden md:rounded-b-xl">
          {/* The frame and the title of the page below stay as they are. */}
          <AppBarContext.Provider value={overlayAppBar}>
            <LayoutChromeContext.Provider value={null}>
              <LazyRouteErrorBoundary>
                <React.Suspense fallback={<RouteFallback />}>
                  <NamespaceLinkGate location={isOpen ? location : shown.panel}>
                    <Routes
                      key={namespace}
                      location={isOpen ? location : shown.panel}
                    >
                      <Route
                        path="/dags/:fileName/:tab"
                        element={<DAGDetails />}
                      />
                      <Route path="/dags/:fileName/" element={<DAGDetails />} />
                      {/* From the click until the URL names the workflow. */}
                      <Route
                        path="*"
                        element={<OverlayLoading target={overlay.target} />}
                      />
                    </Routes>
                  </NamespaceLinkGate>
                </React.Suspense>
              </LazyRouteErrorBoundary>
            </LayoutChromeContext.Provider>
          </AppBarContext.Provider>
        </div>
      </section>
    </div>,
    document.body
  );
}

function AppInner({ config: initialConfig }: Props): React.ReactElement {
  const client = useClient();
  const { locale } = useI18n();
  const [config, setConfig] = React.useState(initialConfig);
  const initialWorkspacesRef = React.useRef(initialConfig.initialWorkspaces);
  const updateConfig = React.useCallback((patch: Partial<Config>) => {
    setConfig((prev) => ({ ...prev, ...patch }));
  }, []);

  const [title, setTitle] = React.useState<string>('');
  const theme = useResolvedTheme();

  const desktopSession = isDesktopSession();
  const [remoteNodes, setRemoteNodes] = React.useState<string[]>(() =>
    parseRemoteNodes(config.remoteNodes)
  );
  const selectableRemoteNodes = desktopSession
    ? DESKTOP_REMOTE_NODES
    : remoteNodes;

  const [selectedRemoteNode, setSelectedRemoteNode] = React.useState<string>(
    () => getStoredRemoteNode(selectableRemoteNodes)
  );
  const [workspaces, setWorkspaces] = React.useState(
    () => config.initialWorkspaces ?? []
  );
  const [workspacesLoaded, setWorkspacesLoaded] = React.useState(false);
  const [workspaceError, setWorkspaceError] = React.useState<Error | null>(
    null
  );
  const [workspaceSelection, setWorkspaceSelection] =
    React.useState<WorkspaceSelection>(() => getStoredWorkspaceSelection());
  const [authToken, setAuthToken] = React.useState<string | null>(() =>
    getAuthToken()
  );
  const selectedWorkspaceName = workspaceNameForSelection(workspaceSelection);
  const canFetchAuthenticatedResources =
    config.authMode !== 'builtin' || desktopSession || authToken !== null;
  const namespaceState = useNamespaceState({
    enabled: !!config.namespacesEnabled,
    remoteNode: selectedRemoteNode,
    canFetch: canFetchAuthenticatedResources,
  });
  const namespacesOn = namespaceState.enabled;
  const handleSelectWorkspace = React.useCallback(
    (selection: WorkspaceSelection) => {
      const sanitized = sanitizeWorkspaceSelection(selection);
      setWorkspaceSelection(sanitized);
      persistWorkspaceSelection(sanitized);

      // Revalidate active workspace-scoped queries without blanking unrelated
      // cache entries, such as system status or worker lists.
      void globalMutate(isWorkspaceScopedSWRKey);
    },
    []
  );
  const workspaceFetchSeqRef = React.useRef(0);

  const applyWorkspaces = React.useCallback(
    (next: Config['initialWorkspaces']) => {
      const sorted = [...next].sort((a, b) => a.name.localeCompare(b.name));
      setWorkspaces(sorted);
      updateConfig({ initialWorkspaces: sorted });
    },
    [updateConfig]
  );

  const handleSelectRemoteNode = React.useCallback(
    (node: string) => {
      const validNode = selectableRemoteNodes.includes(node) ? node : 'local';
      setSelectedRemoteNode(validNode);
      localStorage.setItem(REMOTE_NODE_STORAGE_KEY, validNode);

      // Retain node-specific license status while other resource queries refresh.
      globalMutate(
        (key) => !Array.isArray(key) || key[1] !== '/license/status',
        undefined,
        { revalidate: false }
      );
      setWorkspacesLoaded(false);
    },
    [selectableRemoteNodes]
  );

  const fetchWorkspaces = React.useCallback(async () => {
    if (!canFetchAuthenticatedResources) {
      setWorkspaceError(null);
      applyWorkspaces(initialWorkspacesRef.current ?? []);
      setWorkspacesLoaded(true);
      return;
    }

    const requestSeq = workspaceFetchSeqRef.current + 1;
    workspaceFetchSeqRef.current = requestSeq;
    setWorkspaceError(null);
    try {
      const response = await client.GET('/workspaces', {
        params: { query: { remoteNode: selectedRemoteNode } },
      });
      if (workspaceFetchSeqRef.current !== requestSeq) {
        return;
      }
      if (response.error) {
        throw new Error(response.error.message || 'Failed to load workspaces');
      }
      applyWorkspaces(response.data?.workspaces || []);
    } catch (error) {
      if (workspaceFetchSeqRef.current !== requestSeq) {
        return;
      }
      const nextError =
        error instanceof Error ? error : new Error('Failed to load workspaces');
      setWorkspaceError(nextError);
      if (selectedRemoteNode === 'local') {
        applyWorkspaces(initialWorkspacesRef.current ?? []);
      }
    } finally {
      if (workspaceFetchSeqRef.current === requestSeq) {
        setWorkspacesLoaded(true);
      }
    }
  }, [
    applyWorkspaces,
    canFetchAuthenticatedResources,
    client,
    selectedRemoteNode,
  ]);

  const handleCreateWorkspace = React.useCallback(
    async (name: string) => {
      const sanitized = sanitizeWorkspaceName(name);
      if (!sanitized) return;
      setWorkspaceError(null);
      const response = await client.POST('/workspaces', {
        params: { query: { remoteNode: selectedRemoteNode } },
        body: { name: sanitized },
      });
      if (response.error || !response.data) {
        const nextError = new Error(
          response.error?.message || 'Failed to create workspace'
        );
        setWorkspaceError(nextError);
        throw nextError;
      }
      applyWorkspaces([
        ...workspaces.filter((workspace) => workspace.id !== response.data.id),
        response.data,
      ]);
      handleSelectWorkspace({
        kind: WorkspaceKind.workspace,
        workspace: response.data.name,
      });
    },
    [
      applyWorkspaces,
      client,
      handleSelectWorkspace,
      selectedRemoteNode,
      workspaces,
    ]
  );

  const handleDeleteWorkspace = React.useCallback(
    async (id: string) => {
      setWorkspaceError(null);
      const response = await client.DELETE('/workspaces/{workspaceId}', {
        params: {
          path: { workspaceId: id },
          query: { remoteNode: selectedRemoteNode },
        },
      });
      if (response.error) {
        const nextError = new Error(
          response.error.message || 'Failed to delete workspace'
        );
        setWorkspaceError(nextError);
        throw nextError;
      }
      applyWorkspaces(workspaces.filter((workspace) => workspace.id !== id));
      const deletedSelected = workspaces.some(
        (workspace) =>
          workspace.id === id && workspace.name === selectedWorkspaceName
      );
      if (deletedSelected) {
        handleSelectWorkspace({ kind: WorkspaceKind.all });
      }
    },
    [
      applyWorkspaces,
      client,
      handleSelectWorkspace,
      selectedRemoteNode,
      selectedWorkspaceName,
      workspaces,
    ]
  );

  React.useEffect(() => {
    const unsubscribe = addAuthSessionListener((change) => {
      setAuthToken(change.token);
    });
    // An external login can store its token before this effect subscribes.
    setAuthToken(getAuthToken());
    return unsubscribe;
  }, []);

  React.useEffect(() => {
    if (!selectableRemoteNodes.includes(selectedRemoteNode)) {
      handleSelectRemoteNode('local');
    }
  }, [selectableRemoteNodes, selectedRemoteNode, handleSelectRemoteNode]);

  React.useEffect(() => {
    if (namespacesOn) return;
    void fetchWorkspaces();
  }, [fetchWorkspaces, namespacesOn]);

  React.useEffect(() => {
    if (
      !namespacesOn &&
      workspacesLoaded &&
      workspaceSelection.kind === WorkspaceKind.workspace &&
      !workspaces.some((workspace) => workspace.name === selectedWorkspaceName)
    ) {
      handleSelectWorkspace({ kind: WorkspaceKind.all });
    }
  }, [
    handleSelectWorkspace,
    namespacesOn,
    selectedWorkspaceName,
    workspaceSelection.kind,
    workspaces,
    workspacesLoaded,
  ]);

  React.useEffect(() => {
    if (!canFetchAuthenticatedResources) return;
    return preloadWhenIdle();
  }, [canFetchAuthenticatedResources]);

  React.useEffect(() => {
    document.documentElement.classList.toggle('dark', theme === 'dark');
    document.documentElement.style.colorScheme = theme;
    document.documentElement.style.backgroundColor = 'var(--background)';
  }, [theme]);

  React.useEffect(() => {
    const base = config.title || 'Dagu';
    const localizedTitle = STATIC_PAGE_TITLES.has(title)
      ? translateStatic(locale, title)
      : title;
    document.title = localizedTitle ? `${localizedTitle} - ${base}` : base;
  }, [title, config.title, locale]);

  return (
    <SWRConfig
      value={{
        fetcher: fetchJson,
        onError: console.error,
        shouldRetryOnError: shouldRetryQueryError,
        revalidateOnFocus: false,
        revalidateOnReconnect: false,
      }}
    >
      <AppBarContext.Provider
        value={{
          title,
          setTitle,
          remoteNodes: selectableRemoteNodes,
          setRemoteNodes,
          selectedRemoteNode,
          selectRemoteNode: handleSelectRemoteNode,
          workspaces: namespacesOn ? NO_WORKSPACES : workspaces,
          workspaceError,
          workspaceSelection: namespacesOn
            ? ALL_WORKSPACES
            : workspaceSelection,
          selectWorkspace: handleSelectWorkspace,
          createWorkspace: handleCreateWorkspace,
          deleteWorkspace: handleDeleteWorkspace,
        }}
      >
        <NamespaceProvider value={namespaceState}>
          <ConfigContext.Provider value={config}>
            <LicenseProvider
              enabled={canFetchAuthenticatedResources}
              remoteNode={selectedRemoteNode}
              initialLicense={initialConfig.license}
            >
              <AuthProvider>
                <RemoteNodeNames />
                <SearchStateProvider>
                  <SchemaProvider>
                    <ErrorModalProvider>
                      <ToastProvider>
                        <QueryFeedback>
                          <BrowserRouter basename={config.basePath}>
                            <Routes>
                              <Route path="/login" element={<LoginPage />} />
                              <Route path="/setup" element={<SetupPage />} />
                              <Route
                                path="/*"
                                element={
                                  <ProtectedRoute>
                                    <WorkflowOverlayProvider>
                                      <Layout navbarColor={config.navbarColor}>
                                        <LazyRoutes>
                                          <Route
                                            path="/"
                                            element={<OverviewPage />}
                                          />
                                          <Route
                                            path="/dashboard"
                                            element={
                                              <OverviewPage initialTab="timeline" />
                                            }
                                          />
                                          <Route
                                            path="/cockpit"
                                            element={
                                              <OverviewPage initialTab="cockpit" />
                                            }
                                          />
                                          <Route
                                            path="/views/:viewId"
                                            element={<ViewPage />}
                                          />
                                          <Route
                                            path="/home"
                                            element={<HomePage />}
                                          />
                                          <Route
                                            path="/api-docs"
                                            element={<APIDocsPage />}
                                          />
                                          <Route
                                            path="/integrations"
                                            element={<IntegrationsPage />}
                                          />
                                          {config.connectionsEnabled && (
                                            <>
                                              <Route
                                                path="/connections"
                                                element={<ConnectionsPage />}
                                              />
                                              <Route
                                                path="/connections/:name"
                                                element={<ConnectionPage />}
                                              />
                                            </>
                                          )}
                                          <Route
                                            path="/notifications"
                                            element={
                                              <DeveloperElement namespaceScoped>
                                                <NotificationsPage />
                                              </DeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/notification-rules"
                                            element={
                                              <DeveloperElement namespaceScoped>
                                                <NotificationRulesPage />
                                              </DeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/notification-channels"
                                            element={
                                              <NotificationChannelsElement>
                                                <NotificationChannelsPage />
                                              </NotificationChannelsElement>
                                            }
                                          />
                                          <Route
                                            path="/incidents"
                                            element={
                                              <ActiveLicenseDeveloperElement>
                                                <IncidentsPage />
                                              </ActiveLicenseDeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/incident-providers"
                                            element={
                                              <ActiveLicenseDeveloperElement>
                                                <IncidentProvidersPage />
                                              </ActiveLicenseDeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/incident-policies"
                                            element={
                                              <ActiveLicenseDeveloperElement
                                                namespaceScoped
                                              >
                                                <IncidentPoliciesPage />
                                              </ActiveLicenseDeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/dags/"
                                            element={<DAGs />}
                                          />
                                          <Route
                                            path="/dags/:fileName/:tab"
                                            element={<DAGDetails />}
                                          />
                                          <Route
                                            path="/dags/:fileName/"
                                            element={<DAGDetails />}
                                          />
                                          <Route
                                            path="/search/"
                                            element={<Search />}
                                          />
                                          <Route
                                            path="/wiki/*"
                                            element={<WikiPage />}
                                          />
                                          <Route
                                            path="/docs/*"
                                            element={
                                              <LegacyWikiRouteRedirect />
                                            }
                                          />
                                          <Route
                                            path="/queues"
                                            element={<Queues />}
                                          />
                                          <Route
                                            path="/queues/:name"
                                            element={<QueueDetailsPage />}
                                          />
                                          <Route
                                            path="/backfills/:backfillId"
                                            element={<BackfillPage />}
                                          />
                                          <Route
                                            path="/dag-runs"
                                            element={<DAGRuns />}
                                          />
                                          <Route
                                            path="/library"
                                            element={
                                              <NamespacesOnElement>
                                                <LibraryPage />
                                              </NamespacesOnElement>
                                            }
                                          />
                                          <Route
                                            path="/library/:fileName"
                                            element={
                                              <NamespacesOnElement>
                                                <LibraryDAGPage />
                                              </NamespacesOnElement>
                                            }
                                          />
                                          <Route
                                            path="/skills"
                                            element={<SkillsPage />}
                                          />
                                          {config.sandboxEnabled && (
                                            <Route
                                              path="/sandboxes"
                                              element={<SandboxesPage />}
                                            />
                                          )}
                                          {config.sandboxEnabled && (
                                            <Route
                                              path="/sandboxes/:name"
                                              element={<SandboxPage />}
                                            />
                                          )}
                                          <Route
                                            path="/skills/:name"
                                            element={<SkillPage />}
                                          />
                                          <Route
                                            path="/artifacts"
                                            element={<ArtifactsPage />}
                                          />
                                          <Route
                                            path="/dag-runs/:name/:dagRunId"
                                            element={<LegacyRunRedirect />}
                                          />
                                          <Route
                                            path="/system-status"
                                            element={
                                              <DeveloperElement>
                                                <SystemStatus />
                                              </DeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/screens"
                                            element={
                                              <WorkerScreensElement>
                                                <WorkerScreens />
                                              </WorkerScreensElement>
                                            }
                                          />
                                          <Route
                                            path="/base-config"
                                            element={
                                              <DeveloperElement namespaceScoped>
                                                <BaseConfigPage />
                                              </DeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/calendars"
                                            element={<CalendarsPage />}
                                          />
                                          <Route
                                            path="/nodes"
                                            element={<NodesPage />}
                                          />
                                          <Route
                                            path="/calendars/:name"
                                            element={<CalendarPage />}
                                          />
                                          <Route
                                            path="/users"
                                            element={
                                              <AdminElement>
                                                <UsersPage />
                                              </AdminElement>
                                            }
                                          />
                                          <Route
                                            path="/administration"
                                            element={
                                              <AdminElement>
                                                <AdministrationPage />
                                              </AdminElement>
                                            }
                                          />
                                          <Route
                                            path="/namespaces"
                                            element={
                                              <NamespacesAdminElement>
                                                <NamespacesPage />
                                              </NamespacesAdminElement>
                                            }
                                          />
                                          <Route
                                            path="/namespaces/migration-report"
                                            element={
                                              <NamespacesAdminElement>
                                                <MigrationReportPage />
                                              </NamespacesAdminElement>
                                            }
                                          />
                                          <Route
                                            path="/projects/*"
                                            element={
                                              <LegacyNamespacesRouteRedirect />
                                            }
                                          />
                                          <Route
                                            path="/remote-nodes"
                                            element={
                                              <SettingsRedirect section="remote-nodes" />
                                            }
                                          />
                                          <Route
                                            path="/api-keys"
                                            element={
                                              <APIKeysElement>
                                                <APIKeysPage />
                                              </APIKeysElement>
                                            }
                                          />
                                          <Route
                                            path="/service-accounts"
                                            element={
                                              <APIKeysElement>
                                                <ServiceAccountsPage />
                                              </APIKeysElement>
                                            }
                                          />
                                          <Route
                                            path="/service-accounts/:serviceAccountId"
                                            element={
                                              <APIKeysElement>
                                                <ServiceAccountPage />
                                              </APIKeysElement>
                                            }
                                          />
                                          <Route
                                            path="/webhooks"
                                            element={
                                              <DeveloperElement namespaceScoped>
                                                <WebhooksPage />
                                              </DeveloperElement>
                                            }
                                          />
                                          <Route
                                            path="/secrets"
                                            element={
                                              <Navigate
                                                to="/profiles#secret-refs"
                                                replace
                                              />
                                            }
                                          />
                                          <Route
                                            path="/profiles"
                                            element={
                                              <ManagerElement namespaceScoped>
                                                <ProfilesPage />
                                              </ManagerElement>
                                            }
                                          />
                                          <Route
                                            path="/terminal"
                                            element={
                                              <AdminElement>
                                                <TerminalPage />
                                              </AdminElement>
                                            }
                                          />
                                          <Route
                                            path="/event-logs"
                                            element={
                                              <ManagerElement>
                                                <LogTabs>
                                                  <EventLogsPage />
                                                </LogTabs>
                                              </ManagerElement>
                                            }
                                          />
                                          <Route
                                            path="/audit-logs"
                                            element={
                                              <ManagerElement>
                                                <LogTabs>
                                                  <LicensedRoute feature="audit">
                                                    <AuditLogsPage />
                                                  </LicensedRoute>
                                                </LogTabs>
                                              </ManagerElement>
                                            }
                                          />
                                          <Route
                                            path="/settings"
                                            element={
                                              <AdminElement>
                                                <SettingsPage
                                                  key={selectedRemoteNode}
                                                />
                                              </AdminElement>
                                            }
                                          />
                                          <Route
                                            path="/license"
                                            element={<SettingsRedirect />}
                                          />
                                          <Route
                                            path="/git-sync"
                                            element={
                                              <GitSyncElement>
                                                <GitSyncPage />
                                              </GitSyncElement>
                                            }
                                          />
                                          <Route
                                            path="*"
                                            element={<NotFoundPage />}
                                          />
                                        </LazyRoutes>
                                        <WorkflowOverlayHost />
                                      </Layout>
                                    </WorkflowOverlayProvider>
                                  </ProtectedRoute>
                                }
                              />
                            </Routes>
                            <NamespaceLinkSync />
                            <RunProgressStack />
                          </BrowserRouter>
                        </QueryFeedback>
                      </ToastProvider>
                    </ErrorModalProvider>
                  </SchemaProvider>
                </SearchStateProvider>
              </AuthProvider>
            </LicenseProvider>
          </ConfigContext.Provider>
        </NamespaceProvider>
      </AppBarContext.Provider>
    </SWRConfig>
  );
}

function App({ config }: Props): React.ReactElement {
  return (
    <UserPreferencesProvider>
      <I18nProvider>
        <AppInner config={config} />
      </I18nProvider>
    </UserPreferencesProvider>
  );
}

export default App;
