// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  IdentitySetupErrorCode,
  type components,
} from '@/api/v1/schema';

/** The settings of an identity, by the names the API gives them. */
export type IdentityTarget = components['schemas']['ConnectionIdentity'];

const IDENTITY_PROVIDERS: ReadonlySet<ConnectionProviderName> = new Set([
  ConnectionProviderName.aws,
  ConnectionProviderName.gcp,
  ConnectionProviderName.azure,
  ConnectionProviderName.vault,
  ConnectionProviderName.oidc,
]);

/** Whether connections of provider hold an identity, and no secret. */
export function isIdentityProvider(provider: ConnectionProviderName): boolean {
  return IDENTITY_PROVIDERS.has(provider);
}

/**
 * How a form and a page name one setting. The texts are keys of the static
 * messages, except example, which is the same in every language.
 */
type SettingText = { label: string; hint?: string; example?: string };

const SETTING_TEXTS: Record<keyof IdentityTarget, SettingText> = {
  roleArn: {
    label: 'Role ARN',
    hint: 'The setup creates it if it does not exist.',
    example: 'arn:aws:iam::111122223333:role/dagu-etl',
  },
  region: {
    label: 'Region',
    hint: 'The default region for steps.',
    example: 'us-east-1',
  },
  poolProvider: {
    label: 'Pool provider',
    hint: 'Use the project number, not the ID. The setup creates it if it does not exist.',
    example:
      'projects/123456789012/locations/global/workloadIdentityPools/dagu/providers/dagu',
  },
  serviceAccount: {
    label: 'Service account',
    hint: 'Leave empty to give the pool’s principal access directly.',
    example: 'loader@example-project.iam.gserviceaccount.com',
  },
  project: {
    label: 'Project ID',
    hint: 'The default project for steps.',
    example: 'example-project',
  },
  tenantId: {
    label: 'Tenant',
    hint: 'Tenant ID or domain name.',
    example: 'contoso.onmicrosoft.com',
  },
  clientId: {
    label: 'Client ID',
    hint: 'Of an app registration or a managed identity.',
    example: '00000000-0000-0000-0000-000000000000',
  },
  authorityHost: {
    label: 'Authority host',
    hint: 'Only for national clouds.',
    example: 'https://login.microsoftonline.us',
  },
  address: {
    label: 'Vault address',
    example: 'https://vault.example.com:8200',
  },
  role: {
    label: 'Vault role',
    hint: 'The setup creates it if it does not exist.',
    example: 'dagu-etl',
  },
  mount: { label: 'Auth mount', hint: 'Path of the JWT auth method.' },
  vaultNamespace: {
    label: 'Vault namespace',
    example: 'admin',
  },
  caCert: {
    label: 'CA certificate file',
    hint: 'Path on the host that runs the step.',
    example: '/etc/ssl/vault-ca.pem',
  },
  scope: { label: 'Scope' },
  audience: {
    label: 'Audience',
    hint: 'Must match what the provider expects.',
    example: 'https://service.example.com',
  },
};

/** How to name the setting name, which a newer server may have added. */
export function settingText(name: string): SettingText {
  return SETTING_TEXTS[name as keyof IdentityTarget] ?? { label: name };
}

/** The names of all settings, in the order that a page lists them. */
export const SETTING_NAMES = Object.keys(
  SETTING_TEXTS
) as (keyof IdentityTarget)[];

/** What each scope trusts, as keys of the static messages. */
const SCOPE_TEXTS: Record<
  ConnectionIdentityScope,
  { label: string; hint: string }
> = {
  [ConnectionIdentityScope.dag]: {
    label: 'One DAG',
    hint: 'Each DAG needs its own setup.',
  },
  [ConnectionIdentityScope.namespace]: {
    label: 'One namespace',
    hint: 'Trusts every DAG in the namespace, or in the workspace if namespaces are off.',
  },
  [ConnectionIdentityScope.server]: {
    label: 'The whole server',
    hint: 'Trusts every DAG on this server.',
  },
};

/** The name of scope, which a newer server may have added. */
export function scopeLabel(scope: ConnectionIdentityScope): string {
  return SCOPE_TEXTS[scope]?.label ?? scope;
}

/** What a provider trusts with scope, as a key of the static messages. */
export function scopeHint(scope: ConnectionIdentityScope): string {
  return SCOPE_TEXTS[scope].hint;
}

/**
 * Whom a trust really covers, as a key of the static messages. A server and
 * its workers are one trust domain, so a trust on a sub does not separate the
 * DAG authors on one server.
 */
export const TRUST_BOUNDARY_TEXT =
  'Anyone who can write DAGs on this server can use this identity. To separate teams, use separate servers.';

/** Why there is no setup, as keys of the static messages. */
export const SETUP_ERROR_TEXTS: Record<IdentitySetupErrorCode, string> = {
  [IdentitySetupErrorCode.not_connected]:
    'This server is not connected to Dagu Cloud. An admin can connect it with a free license.',
  [IdentitySetupErrorCode.no_key]:
    'This server has no signing key yet. Ask a manager or an admin to open this page.',
};

/** The scope of the tokens for target, which a provider's default completes. */
export function scopeOf(
  provider: ConnectionProviderName,
  target: IdentityTarget
): ConnectionIdentityScope {
  return (
    target.scope ??
    (provider === ConnectionProviderName.azure
      ? ConnectionIdentityScope.namespace
      : ConnectionIdentityScope.dag)
  );
}
