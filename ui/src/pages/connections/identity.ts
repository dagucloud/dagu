// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionIdentityScope,
  type ConnectionProviderName,
  type CreateConnectionRequestProvider,
  type components,
} from '@/api/v1/schema';
import type { IdentityTarget } from '@/features/identities/settings';

type CreateConnectionRequest = components['schemas']['CreateConnectionRequest'];
type IdentityField = components['schemas']['ConnectionIdentityField'];

/** The identity wizard's settings, by the names the API gives them. */
export type IdentityDraft = {
  provider: ConnectionProviderName | null;
  settings: Record<string, string>;
};

export const EMPTY_IDENTITY_DRAFT: IdentityDraft = {
  provider: null,
  settings: {},
};

/** The scope of draft, or the provider's default until the person picks. */
export function draftScope(
  draft: IdentityDraft,
  fields: IdentityField[]
): ConnectionIdentityScope {
  return (draft.settings.scope ||
    fields.find((field) => field.name === 'scope')?.default ||
    ConnectionIdentityScope.dag) as ConnectionIdentityScope;
}

/** Whether draft gives every setting that its provider requires. */
export function identityDraftReady(
  draft: IdentityDraft,
  fields: IdentityField[]
): boolean {
  return (
    draft.provider !== null &&
    fields.length > 0 &&
    fields.every(
      (field) => !field.required || !!draft.settings[field.name]?.trim()
    )
  );
}

/** The settings that draft gives. One left empty is absent. */
export function draftSettings(draft: IdentityDraft): IdentityTarget {
  const settings = Object.entries(draft.settings)
    .map(([key, value]) => [key, value.trim()] as const)
    .filter(([, value]) => value !== '');
  return Object.fromEntries(settings) as IdentityTarget;
}

/** The settings that are in no token and in no setup. */
const STEP_SETTINGS: ReadonlySet<string> = new Set<keyof IdentityTarget>([
  'region',
  'authorityHost',
  'caCert',
]);

/**
 * Whether a provider that trusts before must be set up again for after. fields
 * are the provider's settings, whose defaults stand for those that are absent.
 */
export function needsNewTrust(
  before: IdentityTarget,
  after: IdentityTarget,
  fields: IdentityField[]
): boolean {
  return fields.some(({ name, default: unset }) => {
    if (STEP_SETTINGS.has(name)) return false;
    // The setup grants a role on the project only without a service account.
    if (name === 'project' && after.serviceAccount) return false;
    const key = name as keyof IdentityTarget;
    return (before[key] ?? unset) !== (after[key] ?? unset);
  });
}

/** The request that creates the connection name with draft's settings. */
export function identityRequest(
  name: string,
  draft: IdentityDraft
): CreateConnectionRequest | null {
  if (!draft.provider) return null;
  return {
    name,
    provider: draft.provider as unknown as CreateConnectionRequestProvider,
    services: [],
    identity: draftSettings(draft),
  };
}
