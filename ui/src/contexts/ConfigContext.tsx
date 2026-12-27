import { createContext, useContext } from 'react';
import type { components } from '../api/v1/schema';

export type PathsConfig = {
  dagsDir: string;
  logDir: string;
  suspendFlagsDir: string;
  adminLogsDir: string;
  baseConfig: string;
  wikiDir?: string;
  /** @deprecated Use wikiDir. */
  docsDir?: string;
  dagRunsDir: string;
  queueDir: string;
  procDir: string;
  serviceRegistryDir: string;
  configFileUsed: string;
  gitSyncDir: string;
  auditLogsDir: string;
};

export type AuthMode = 'none' | 'basic' | 'builtin';

/**
 * How Dagu was installed. desktop, apt, dnf, and managed-copy come from an
 * install-owner marker and leave updates to its owner.
 */
type InstallMethod =
  | 'unknown'
  | 'binary'
  | 'homebrew'
  | 'snap'
  | 'container'
  | 'go install'
  | 'desktop'
  | 'apt'
  | 'dnf'
  | 'managed-copy';

export type LicenseStatus = {
  valid: boolean;
  plan: string;
  expiry: string;
  features: string[];
  gracePeriod: boolean;
  graceEndsAt?: string;
  community: boolean;
  source: string;
  warningCode: string;
  error?: string;
  // Identity fields are absent when the server predates them.
  serverName?: string;
  reportedName?: string;
  licenseId?: string;
  workspace?: string;
  connectedVia?: components['schemas']['LicenseStatusResponse']['connectedVia'];
  serverId?: string;
  lastCheckIn?: string;
  consoleUrl?: string;
};

export type WorkspaceResponse = components['schemas']['WorkspaceResponse'];

export type Config = {
  apiURL: string;
  basePath: string;
  title: string;
  navbarColor: string;
  tz: string;
  tzOffsetInSec: number | undefined;
  version: string;
  maxDashboardPageLimit: number;
  remoteNodes: string;
  initialWorkspaces: WorkspaceResponse[];
  authMode: AuthMode;
  setupRequired: boolean;
  oidcEnabled: boolean;
  oidcButtonLabel: string;
  proxyEnabled: boolean;
  proxyButtonLabel: string;
  /** Whether the web terminal opens a shell on the host of the server. */
  terminalEnabled: boolean;
  /**
   * Whether that shell, on at the server, is closed to this page because the
   * page came through the tunnel without tunnel.allow_terminal.
   */
  tunnelBlocksTerminal?: boolean;
  gitSyncEnabled: boolean;
  /** Whether the server's experimental_connections switch is on. */
  connectionsEnabled?: boolean;
  /** Whether the server's experimental_namespaces switch is on. */
  namespacesEnabled?: boolean;
  /**
   * Whether Dagu can start a sandbox on the host of this server, where the
   * terminal of a sandbox opens. False where nothing that the host adds
   * helps, as on Windows.
   */
  sandboxSupported?: boolean;
  updateAvailable: boolean;
  latestVersion: string;
  upgradeCommand: string;
  installMethod: InstallMethod;
  restartRequired: boolean;
  restartCommand: string;
  restartStopsRuns: boolean;
  restartCanKeepRuns: boolean;
  webUpgradeAvailable: boolean;
  permissions: {
    writeDags: boolean;
    runDags: boolean;
  };
  license: LicenseStatus;
  paths: PathsConfig;
};

export const ConfigContext = createContext<Config>(null!);

/**
 * Access the application configuration from the nearest ConfigContext provider.
 *
 * @returns The Config object containing API URL, paths, permissions, and feature flags.
 */
export function useConfig(): Config {
  return useContext(ConfigContext);
}
