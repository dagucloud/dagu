// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  IdentityIssuerSource,
  IdentitySetupErrorCode,
  IdentitySetupNoteCode,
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
    hint: 'The IAM role to assume. The setup creates it, so it need not exist yet.',
    example: 'arn:aws:iam::111122223333:role/dagu-etl',
  },
  region: {
    label: 'Region',
    hint: 'The region that tools work in.',
    example: 'us-east-1',
  },
  poolProvider: {
    label: 'Pool provider',
    hint: 'The resource name of a workload identity pool’s provider, with the number of its project. The setup creates it, so it need not exist yet.',
    example:
      'projects/123456789012/locations/global/workloadIdentityPools/dagu/providers/dagu',
  },
  serviceAccount: {
    label: 'Service account',
    hint: 'The service account to impersonate. Leave it empty to grant access to the pool’s principal.',
    example: 'loader@example-project.iam.gserviceaccount.com',
  },
  project: {
    label: 'Project ID',
    hint: 'The project that tools work in.',
    example: 'example-project',
  },
  tenantId: {
    label: 'Tenant',
    hint: 'The ID or a domain name of the Microsoft Entra ID tenant.',
    example: 'contoso.onmicrosoft.com',
  },
  clientId: {
    label: 'Client ID',
    hint: 'The client ID of an app registration or a managed identity.',
    example: '00000000-0000-0000-0000-000000000000',
  },
  authorityHost: {
    label: 'Authority host',
    hint: 'Only for a national cloud: the URL of its sign-in endpoint.',
    example: 'https://login.microsoftonline.us',
  },
  address: {
    label: 'Vault address',
    example: 'https://vault.example.com:8200',
  },
  role: {
    label: 'Vault role',
    hint: 'The role of the JWT auth method. The setup creates it, so it need not exist yet.',
    example: 'dagu-etl',
  },
  mount: { label: 'Auth mount', hint: 'The path of the JWT auth method.' },
  vaultNamespace: {
    label: 'Vault namespace',
    hint: 'The Vault namespace of the auth method.',
    example: 'admin',
  },
  caCert: {
    label: 'CA certificate file',
    hint: 'The path of the certificate that signed Vault’s, on the host that runs the step.',
    example: '/etc/ssl/vault-ca.pem',
  },
  scope: { label: 'Scope' },
  audience: {
    label: 'Audience',
    hint: 'Whom the tokens are for, which the provider checks.',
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
    hint: 'The provider trusts each DAG by the path of its file, so each one needs a setup.',
  },
  [ConnectionIdentityScope.namespace]: {
    label: 'One namespace',
    hint: 'The provider trusts every DAG of the namespace, or of the workspace while namespaces are off.',
  },
  [ConnectionIdentityScope.server]: {
    label: 'The whole server',
    hint: 'The provider trusts every DAG of this server.',
  },
};

/** The providers whose role trusts a single sub, and so one DAG of a scope. */
const ONE_SUB_PER_ROLE: ReadonlySet<ConnectionProviderName> = new Set([
  ConnectionProviderName.aws,
  ConnectionProviderName.vault,
]);

/** The name of scope, which a newer server may have added. */
export function scopeLabel(scope: ConnectionIdentityScope): string {
  return SCOPE_TEXTS[scope]?.label ?? scope;
}

/** What provider trusts with scope, as a key of the static messages. */
export function scopeHint(
  provider: ConnectionProviderName | null | undefined,
  scope: ConnectionIdentityScope
): string {
  if (
    scope === ConnectionIdentityScope.dag &&
    provider &&
    ONE_SUB_PER_ROLE.has(provider)
  ) {
    return 'The role trusts one DAG, by the path of its file. For several DAGs, use the scope “One namespace”, or a connection with a role of its own for each DAG.';
  }
  return SCOPE_TEXTS[scope].hint;
}

/**
 * Whom a trust really covers, as a key of the static messages. It holds for
 * every setup while the server runs steps on its own host.
 */
export const TRUST_BOUNDARY_TEXT =
  'While steps run on the host of the Dagu server, DAG authors can mint a token with any sub. A condition on one DAG or one namespace binds them only when every run goes to workers.';

/** Why there is no setup, as keys of the static messages. */
export const SETUP_ERROR_TEXTS: Record<IdentitySetupErrorCode, string> = {
  [IdentitySetupErrorCode.no_key]:
    'This server has no signing key yet, and the setup for this provider must hold it. Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup.',
};

/** What to know of a sub, as keys of the static messages. */
export const SETUP_NOTE_TEXTS: Record<IdentitySetupNoteCode, string> = {
  [IdentitySetupNoteCode.inline_subject]:
    'The sub holds only the name of this DAG, since its file is outside the DAG directory. Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. For a sub that names the file, keep the file itself in the DAG directory, not a link to it.',
};

/** Who publishes the server's keys, as keys of the static messages. */
export const ISSUER_SOURCE_TEXTS: Record<IdentityIssuerSource, string> = {
  [IdentityIssuerSource.cloud]: 'Dagu Cloud publishes the keys of this server.',
  [IdentityIssuerSource.server]:
    'This server publishes its keys at its public URL, which AWS and Azure must reach.',
  [IdentityIssuerSource.static]:
    'An admin publishes the keys: dagu identity export writes the files to put there.',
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
