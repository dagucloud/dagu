// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  createContext,
  useContext,
  useState,
  useEffect,
  useCallback,
  ReactNode,
} from 'react';
import { mutate as globalMutate } from 'swr';
import { AppBarContext } from './AppBarContext';
import { useConfig } from './ConfigContext';
import { DEFAULT_PROJECT_NAME } from '@/lib/project';
import { useProjectRole, useProjects } from './ProjectContext';
import { components, UserRole } from '@/api/v1/schema';
import { sseManager } from '@/hooks/SSEManager';
import {
  TOKEN_KEY,
  addAuthSessionListener,
  clearAuthSession,
  getAuthToken,
  scheduleAuthSessionExpiry,
  setAuthSession,
} from '@/lib/authSession';
import { getSessionHeaders } from '@/lib/authHeaders';
import { isDesktopSession, pinDesktopGeneration } from '@/lib/desktopSession';
import {
  effectiveWorkspaceRole,
  normalizeAccess,
  roleAtLeast,
  workspaceRoleTarget,
} from '@/lib/workspaceAccess';

export type { UserRole } from '@/api/v1/schema';

type User = components['schemas']['User'];

type SetupResult = {
  token: string;
  expiresAt?: string;
  user: User;
};

type AuthContextType = {
  user: User | null;
  token: string | null;
  isAuthenticated: boolean;
  isLoading: boolean;
  setupRequired: boolean;
  login: (username: string, password: string) => Promise<void>;
  setup: (username: string, password: string) => Promise<SetupResult>;
  logout: () => void;
  refreshUser: () => Promise<void>;
  completeSetup: (result: SetupResult) => void;
};

const AuthContext = createContext<AuthContextType | null>(null);

export { TOKEN_KEY };

export function AuthProvider({ children }: { children: ReactNode }) {
  const config = useConfig();
  const [user, setUser] = useState<User | null>(null);
  const [token, setToken] = useState<string | null>(() => getAuthToken());
  const [isLoading, setIsLoading] = useState(true);
  const [setupRequired, setSetupRequired] = useState(config.setupRequired);

  const clearLocalSession = useCallback(() => {
    setToken(null);
    setUser(null);
    sseManager.disposeAll();
    void globalMutate(() => true, undefined, { revalidate: false });
  }, []);

  const logout = useCallback(() => {
    clearAuthSession('logout');
    clearLocalSession();
  }, [clearLocalSession]);

  const refreshUser = useCallback(async () => {
    const storedToken = getAuthToken();
    // A desktop session acts as the desktop user without a token.
    if (!storedToken && !isDesktopSession()) {
      clearLocalSession();
      setIsLoading(false);
      return;
    }

    try {
      const response = await fetch(`${config.apiURL}/auth/me`, {
        headers: getSessionHeaders(),
      });
      pinDesktopGeneration(response);

      if (response.ok) {
        const data = await response.json();
        setUser(data.user);
        setToken(storedToken);
      } else if (response.status === 401 || response.status === 403) {
        clearAuthSession('unauthorized');
        clearLocalSession();
      } else {
        console.warn(
          'Failed to refresh authenticated user',
          response.status,
          response.statusText
        );
      }
    } catch (error) {
      console.warn('Failed to refresh authenticated user', error);
    } finally {
      setIsLoading(false);
    }
  }, [clearLocalSession, config.apiURL]);

  const login = useCallback(
    async (username: string, password: string) => {
      const response = await fetch(`${config.apiURL}/auth/login`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({ username, password }),
      });

      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        throw new Error(data.message || 'Login failed');
      }

      const data = await response.json();
      setAuthSession(data.token, data.expiresAt, 'login');
      setToken(data.token);
      setUser(data.user);
    },
    [config.apiURL]
  );

  const setup = useCallback(
    async (username: string, password: string): Promise<SetupResult> => {
      const response = await fetch(
        `${config.apiURL}/auth/setup?remoteNode=local`,
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ username, password }),
        }
      );

      if (!response.ok) {
        const data = await response.json().catch(() => ({}));
        const err = new Error(data.message || 'Setup failed');
        Object.assign(err, { status: response.status });
        throw err;
      }

      const data = await response.json();
      return { token: data.token, expiresAt: data.expiresAt, user: data.user };
    },
    [config.apiURL]
  );

  const completeSetup = useCallback((result: SetupResult) => {
    setAuthSession(result.token, result.expiresAt, 'setup');
    setToken(result.token);
    setUser(result.user);
    setSetupRequired(false);
  }, []);

  useEffect(() => {
    return addAuthSessionListener((change) => {
      if (change.token) {
        setToken(change.token);
        setIsLoading(true);
        void refreshUser();
        return;
      }
      clearLocalSession();
      setIsLoading(false);
    });
  }, [clearLocalSession, refreshUser]);

  useEffect(() => {
    if (!token) {
      return;
    }
    return scheduleAuthSessionExpiry();
  }, [token]);

  useEffect(() => {
    if (config.authMode === 'builtin') {
      refreshUser();
    } else {
      setIsLoading(false);
    }
  }, [config.authMode, refreshUser]);

  return (
    <AuthContext.Provider
      value={{
        user,
        token,
        isAuthenticated: !!user,
        isLoading,
        setupRequired,
        login,
        setup,
        completeSetup,
        logout,
        refreshUser,
      }}
    >
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth() {
  const context = useContext(AuthContext);
  if (!context) {
    throw new Error('useAuth must be used within an AuthProvider');
  }
  return context;
}

export function useIsAdmin(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  return user?.role === UserRole.admin;
}

/**
 * Whether the user can open the API keys page: an admin, or while projects
 * are on, a manager of a project, who manages the keys limited to the
 * projects they manage.
 */
export function useCanManageAPIKeys(): boolean {
  const isAdmin = useIsAdmin();
  const { enabled, projects } = useProjects();
  return (
    isAdmin ||
    (enabled && projects.some((project) => project.role === UserRole.manager))
  );
}

/**
 * Like useIsAdmin, but false outside an AuthProvider instead of an error. A
 * hint that only an administrator can act on uses it, so that a form that a
 * host renders with no sign-in still works.
 */
export function useIsAdminIfSignedIn(): boolean {
  const context = useContext(AuthContext);
  const config = useConfig();
  if (!context) return false;
  if (config.authMode !== 'builtin') return true;
  return context.user?.role === UserRole.admin;
}

/**
 * The user's role for what the server keeps per project, such as nodes and
 * webhooks: while projects are on, the role in the project of the page.
 */
function useScopedRole(): UserRole | null {
  const { user } = useAuth();
  const projectRole = useProjectRole();
  return projectRole !== undefined ? projectRole : (user?.role ?? null);
}

/** Whether the user can test node connections, which takes the operator role. */
export function useCanTestNodes(): boolean {
  const role = useScopedRole();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  return roleAtLeast(role, UserRole.operator);
}

/** Whether the user can change inventories, which takes the developer role. */
export function useCanEditInventories(): boolean {
  const role = useScopedRole();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  return roleAtLeast(role, UserRole.developer);
}

/** Whether the user can trust node host keys, which takes the developer role. */
export function useCanTrustNodeHostKeys(): boolean {
  const role = useScopedRole();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  return roleAtLeast(role, UserRole.developer);
}

/**
 * The user's role for the DAGs and runs of a workspace: while projects are
 * on, the role in the project of the page, whatever the workspace.
 */
function useWorkspaceRole(): (
  user: User | null,
  workspace: string
) => UserRole | null {
  const projectRole = useProjectRole();
  return useCallback(
    (user: User | null, workspace: string) =>
      projectRole !== undefined
        ? projectRole
        : effectiveWorkspaceRole(user, workspace),
    [projectRole]
  );
}

export function useCanWrite(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const appBarContext = useContext(AppBarContext);
  const roleIn = useWorkspaceRole();
  const workspace = workspaceRoleTarget(appBarContext.workspaceSelection);
  if (!config.permissions.writeDags) return false;
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(roleIn(user, workspace), UserRole.developer);
}

/**
 * Whether the user can change calendar files. A calendar serves DAGs in
 * every workspace, so the user's global role decides.
 */
export function useCanWriteCalendars(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (!config.permissions.writeDags) return false;
  if (config.authMode !== 'builtin') return true;
  return roleAtLeast(user?.role ?? null, UserRole.developer);
}

export function useCanWriteForWorkspace(workspace?: string | null): boolean {
  return useWorkspaceWriteCheck()(workspace);
}

/**
 * Returns a check for whether the current user can write in a workspace, for
 * lists whose items belong to different workspaces.
 */
export function useWorkspaceWriteCheck(): (
  workspace?: string | null
) => boolean {
  const { user } = useAuth();
  const config = useConfig();
  const roleIn = useWorkspaceRole();
  const { authMode } = config;
  const { writeDags } = config.permissions;
  return useCallback(
    (workspace?: string | null) => {
      if (!writeDags) return false;
      if (authMode !== 'builtin') return true;
      if (!user) return false;
      return roleAtLeast(roleIn(user, workspace ?? ''), UserRole.developer);
    },
    [authMode, roleIn, user, writeDags]
  );
}

/**
 * Whether the user can change the settings of a workspace that are not DAG
 * definitions, such as its profile defaults. The role in the workspace
 * decides; the write_dags permission does not apply.
 */
export function useCanWriteWorkspaceSettings(
  workspace?: string | null
): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const roleIn = useWorkspaceRole();
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(roleIn(user, workspace ?? ''), UserRole.developer);
}

/**
 * Whether the user can change saved views of a workspace: while projects are
 * on, the role in the project of the page decides, as views belong to it. As
 * on the server, a view saved for a workspace in the default project, where
 * migration keeps such views, takes the role that workspace gives.
 */
export function useCanManageViews(workspace?: string | null): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const roleIn = useWorkspaceRole();
  const { project } = useProjects();
  if (config.authMode !== 'builtin') return config.permissions.writeDags;
  if (!user) return false;
  const role =
    workspace && project === DEFAULT_PROJECT_NAME
      ? effectiveWorkspaceRole(user, workspace)
      : roleIn(user, workspace ?? '');
  return roleAtLeast(role, UserRole.developer);
}

/**
 * Whether the user can read git sync: while projects are on, with any role
 * in the selected project; otherwise with access to every workspace.
 */
export function useCanAccessGitSync(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const projectRole = useProjectRole();
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  if (projectRole !== undefined) return projectRole !== null;
  return normalizeAccess(user.workspaceAccess).all;
}

/**
 * Whether the user can pull and push: while projects are on, as a developer
 * in the selected project; otherwise as a developer with access to every
 * workspace.
 */
export function useCanWriteGitSync(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const projectRole = useProjectRole();
  if (!config.permissions.writeDags) return false;
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  if (projectRole !== undefined) {
    return roleAtLeast(projectRole, UserRole.developer);
  }
  return (
    normalizeAccess(user.workspaceAccess).all &&
    roleAtLeast(user.role, UserRole.developer)
  );
}

export function useCanExecute(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const appBarContext = useContext(AppBarContext);
  const roleIn = useWorkspaceRole();
  const workspace = workspaceRoleTarget(appBarContext.workspaceSelection);
  if (!config.permissions.runDags) return false;
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(roleIn(user, workspace), UserRole.operator);
}

export function useCanExecuteForWorkspace(workspace?: string | null): boolean {
  return useWorkspaceExecuteCheck()(workspace);
}

/**
 * Returns a check for whether the current user can run DAGs in a workspace,
 * for lists whose items belong to different workspaces.
 */
export function useWorkspaceExecuteCheck(): (
  workspace?: string | null
) => boolean {
  const { user } = useAuth();
  const config = useConfig();
  const roleIn = useWorkspaceRole();
  const { authMode } = config;
  const { runDags } = config.permissions;
  return useCallback(
    (workspace?: string | null) => {
      if (!runDags) return false;
      if (authMode !== 'builtin') return true;
      if (!user) return false;
      return roleAtLeast(roleIn(user, workspace ?? ''), UserRole.operator);
    },
    [authMode, roleIn, runDags, user]
  );
}

export function useCanAccessSystemStatus(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(user.role, UserRole.developer);
}

export function useCanManageWebhooks(): boolean {
  const role = useScopedRole();
  const config = useConfig();
  // Webhooks require the builtin auth service (webhook token store).
  if (config.authMode !== 'builtin') return false;
  return roleAtLeast(role, UserRole.developer);
}

/**
 * Reports whether this server delivers to local command channels. They run
 * shell commands on the server, so they need DAGs to be writable and runnable.
 */
export function useCommandChannelsEnabled(): boolean {
  const { permissions } = useConfig();
  return permissions.writeDags && permissions.runDags;
}

/**
 * Reports whether the current user may add, change, or test local command
 * channels on this server.
 */
export function useCanManageCommandChannels(): boolean {
  const isAdmin = useIsAdmin();
  const enabled = useCommandChannelsEnabled();
  return isAdmin && enabled;
}

// A server-wide developer role, whatever the workspace grants.
function useIsServerDeveloper(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (config.authMode !== 'builtin') return config.permissions.writeDags;
  return roleAtLeast(user?.role ?? null, UserRole.developer);
}

/**
 * Reports whether the current user may manage notification channels and
 * rules, which takes a server-wide developer role whatever the workspace
 * grants.
 */
export function useCanManageNotifications(): boolean {
  return useIsServerDeveloper();
}

/**
 * Reports whether the current user may create, change and delete skills.
 * They are files of the server, so the role is server-wide too.
 */
export function useCanManageSkills(): boolean {
  return useIsServerDeveloper();
}

/**
 * Reports whether the current user may open the notification channels page
 * and change or test a channel. While projects are on, channels serve every
 * project and only admins change them.
 */
export function useCanChangeNotificationChannels(): boolean {
  const canManage = useCanManageNotifications();
  const isAdmin = useIsAdmin();
  const { enabled } = useProjects();
  return enabled ? isAdmin : canManage;
}

export function useCanViewAuditLogs(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(user.role, UserRole.manager);
}

function secretScopeRoleTarget(scope?: string | null): string {
  if (!scope || scope === 'global') return '';
  return scope;
}

export function useCanManageSecrets(scope?: string | null): boolean {
  const { user } = useAuth();
  const config = useConfig();
  const appBarContext = useContext(AppBarContext);
  const roleIn = useWorkspaceRole();
  const workspace =
    scope === undefined
      ? workspaceRoleTarget(appBarContext.workspaceSelection)
      : secretScopeRoleTarget(scope);
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(roleIn(user, workspace), UserRole.manager);
}

export function useCanManageProfiles(): boolean {
  return useCanManageSecrets('global');
}

export function useCanViewEventLogs(): boolean {
  const { user } = useAuth();
  const config = useConfig();
  if (config.authMode !== 'builtin') return true;
  if (!user) return false;
  return roleAtLeast(user.role, UserRole.manager);
}

export function hasRole(userRole: UserRole, requiredRole: UserRole): boolean {
  return roleAtLeast(userRole, requiredRole);
}
