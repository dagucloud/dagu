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

/** The request that creates the connection name with draft's settings. */
export function identityRequest(
  name: string,
  draft: IdentityDraft
): CreateConnectionRequest | null {
  if (!draft.provider) return null;
  const settings = Object.entries(draft.settings)
    .map(([key, value]) => [key, value.trim()] as const)
    .filter(([, value]) => value !== '');
  return {
    name,
    provider: draft.provider as unknown as CreateConnectionRequestProvider,
    services: [],
    identity: Object.fromEntries(settings) as IdentityTarget,
  };
}
