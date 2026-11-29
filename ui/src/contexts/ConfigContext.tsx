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
  terminalEnabled: boolean;
  gitSyncEnabled: boolean;
  /** Whether the server's experimental_connections switch is on. */
  connectionsEnabled?: boolean;
  updateAvailable: boolean;
  latestVersion: string;
  upgradeCommand: string;
  /** How Dagu was installed, such as binary, homebrew, or container. */
  installMethod: string;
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
