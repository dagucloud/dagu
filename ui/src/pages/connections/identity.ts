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
 * The value of field that is in force with target: its own, or the default, in
 * which a name in angle brackets stands for the value of that setting.
 */
function valueInForce(
  target: IdentityTarget,
  field: IdentityField
): string | undefined {
  const own = (name: string) => target[name as keyof IdentityTarget];
  return (
    own(field.name) ??
    field.default?.replace(/<(\w+)>/g, (_, name: string) => own(name) ?? '')
  );
}

/**
 * Whether a provider that trusts before must be set up again for after. fields
 * are the provider's settings, whose defaults stand for those that are absent.
 */
export function needsNewTrust(
  before: IdentityTarget,
  after: IdentityTarget,
  fields: IdentityField[]
): boolean {
  return fields.some((field) => {
    if (STEP_SETTINGS.has(field.name)) return false;
    // The setup grants a role on the project only without a service account.
    if (field.name === 'project' && after.serviceAccount) return false;
    return valueInForce(before, field) !== valueInForce(after, field);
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
