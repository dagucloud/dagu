// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  CreateConnectionRequestGrant,
  CreateConnectionRequestProvider,
  CreateOAuthAppRequestProvider,
  ModelAuth,
  ModelProtocolName,
  type components,
} from '@/api/v1/schema';

type Connection = components['schemas']['Connection'];
type ModelPreset = components['schemas']['ModelPreset'];
type CreateConnectionRequest = components['schemas']['CreateConnectionRequest'];
type CreateOAuthAppRequest = components['schemas']['CreateOAuthAppRequest'];
type ModelProtocolRequest = components['schemas']['ModelProtocolRequest'];
type ModelsUrlRequest = components['schemas']['ModelsUrlRequest'];
type ShareOAuthAppRequest = components['schemas']['ShareOAuthAppRequest'];

/** The preset that serves any provider and has no defaults. */
export const CUSTOM_PRESET = 'custom';

/**
 * The key choice of a new model API that creates a shared key, which an
 * admin's Share attaches to projects (Spec 093 "Shared Keys").
 */
export const SHARED_KEY = 'shared';

/**
 * How long the page waits for a Reload or a Test of a model connection:
 * the server's longest read, ai.models_timeout_sec at its maximum of 300
 * seconds and 5 seconds more for its waits and save (Spec 093 "Read"),
 * and a little more, so the server's answer reaches the page.
 */
export const MODEL_READ_TIMEOUT_MS = (300 + 5 + 5) * 1000;

/**
 * The protocols that each consumer of a model connection accepts, as Spec
 * 093 "Choosing the Protocol" lists them.
 */
const CONSUMER_PROTOCOLS: readonly [string, readonly ModelProtocolName[]][] = [
  [
    'chat.completion',
    [ModelProtocolName.anthropic_messages, ModelProtocolName.openai_chat],
  ],
  ['claude', [ModelProtocolName.anthropic_messages]],
  ['codex', [ModelProtocolName.openai_responses]],
  [
    'opencode',
    [ModelProtocolName.anthropic_messages, ModelProtocolName.openai_chat],
  ],
  [
    'pi',
    [
      ModelProtocolName.anthropic_messages,
      ModelProtocolName.openai_responses,
      ModelProtocolName.openai_chat,
    ],
  ],
];

/** The consumers that accept one of the connection's protocols. */
export function worksWith(connection: Connection): string[] {
  const served = Object.keys(connection.protocols ?? {});
  return CONSUMER_PROTOCOLS.filter(([, protocols]) =>
    protocols.some((protocol) => served.includes(protocol))
  ).map(([consumer]) => consumer);
}

/**
 * Whether the connection has a models URL, and so a catalog that Reload and
 * Test read: a custom connection's own, or its preset's, while the
 * connection still serves the protocol that the preset lists it under.
 * Undefined while the presets are unknown.
 */
export function hasModelsUrl(
  connection: Connection,
  presets: ModelPreset[] | undefined
): boolean | undefined {
  if (connection.preset === CUSTOM_PRESET) return !!connection.modelsUrl;
  if (!presets) return undefined;
  const row = presets
    .find((preset) => preset.name === connection.preset)
    ?.protocols.find((protocol) => protocol.hasModelsUrl);
  return !!row && !!connection.protocols?.[row.protocol];
}

/** One protocol of a new model connection as the form holds it. */
export type ModelProtocolDraft = {
  served: boolean;
  baseUrl: string;
  auth: ModelAuth;
};

/**
 * What the model wizard collects besides the connection's name. The key
 * is not part of it: the form reads it from its field only to send it.
 */
export type ModelDraft = {
  /** The preset ID, or empty until one is picked. */
  preset: string;
  protocols: Partial<Record<ModelProtocolName, ModelProtocolDraft>>;
  /** custom only: the models URL, or empty for none. */
  modelsUrl: string;
  modelsProtocol: ModelProtocolName | '';
  /**
   * api_key for the connection's own key, none for a local model, and
   * SHARED_KEY for a shared key.
   */
  grant:
    | CreateConnectionRequestGrant.api_key
    | CreateConnectionRequestGrant.none
    | typeof SHARED_KEY;
};

export const EMPTY_MODEL_DRAFT: ModelDraft = {
  preset: '',
  protocols: {},
  modelsUrl: '',
  modelsProtocol: '',
  grant: CreateConnectionRequestGrant.api_key,
};

/**
 * The draft that a pick of preset starts: each of its protocols served,
 * with its defaults. custom serves none until the person picks one.
 */
export function draftForPreset(preset: ModelPreset): ModelDraft {
  const custom = preset.name === CUSTOM_PRESET;
  return {
    ...EMPTY_MODEL_DRAFT,
    preset: preset.name,
    protocols: Object.fromEntries(
      preset.protocols.map((row) => [
        row.protocol,
        {
          served: !custom,
          baseUrl: row.baseUrl ?? '',
          auth: row.auth ?? ModelAuth.bearer,
        },
      ])
    ) as ModelDraft['protocols'],
  };
}

/** The protocols that the draft serves, in the preset's order. */
export function servedProtocols(
  draft: ModelDraft
): [ModelProtocolName, ModelProtocolDraft][] {
  return (
    Object.entries(draft.protocols) as [ModelProtocolName, ModelProtocolDraft][]
  ).filter(([, protocol]) => protocol.served);
}

/** Whether url is a base URL or models URL that names http. */
export function isPlainHttp(url: string): boolean {
  return /^http:\/\//i.test(url.trim());
}

/**
 * Whether draft is a connection the server would take, by the rules a form
 * can check; the server stays the judge. keyEntered tells whether the key
 * field holds a value.
 */
export function modelDraftReady(
  draft: ModelDraft,
  keyEntered: boolean
): boolean {
  const served = servedProtocols(draft);
  return (
    draft.preset !== '' &&
    served.length > 0 &&
    served.every(([, protocol]) => /^https?:\/\//i.test(protocol.baseUrl)) &&
    (draft.modelsUrl.trim() === '' ||
      served.some(([name]) => name === draft.modelsProtocol)) &&
    (draft.grant === CreateConnectionRequestGrant.none || keyEntered)
  );
}

/** The protocols and models URL that draft serves, as requests send them. */
function endpointRequest(draft: ModelDraft): {
  protocols: Record<string, ModelProtocolRequest>;
  modelsUrl?: ModelsUrlRequest;
} {
  const protocols: Record<string, ModelProtocolRequest> = {};
  for (const [protocol, entry] of servedProtocols(draft)) {
    protocols[protocol] = { baseUrl: entry.baseUrl.trim(), auth: entry.auth };
  }
  if (draft.modelsUrl.trim() === '' || draft.modelsProtocol === '') {
    return { protocols };
  }
  return {
    protocols,
    modelsUrl: { url: draft.modelsUrl.trim(), protocol: draft.modelsProtocol },
  };
}

/** The create request of a model connection named name. */
export function modelRequest(
  name: string,
  draft: ModelDraft,
  key: string
): CreateConnectionRequest {
  const request: CreateConnectionRequest = {
    name,
    provider: CreateConnectionRequestProvider.model,
    preset: draft.preset,
    grant:
      draft.grant === CreateConnectionRequestGrant.none
        ? CreateConnectionRequestGrant.none
        : CreateConnectionRequestGrant.api_key,
    ...endpointRequest(draft),
  };
  if (draft.grant === CreateConnectionRequestGrant.api_key) request.key = key;
  return request;
}

/** The create request of a shared key named name. */
export function sharedKeyRequest(
  name: string,
  draft: ModelDraft,
  key: string
): CreateOAuthAppRequest {
  return {
    name,
    provider: CreateOAuthAppRequestProvider.model,
    preset: draft.preset,
    key,
    ...endpointRequest(draft),
  };
}

/**
 * Where Share attaches a shared key: every project, now and later, or the
 * named projects, which are workspaces while projects are off.
 */
export type ShareTarget = { all: boolean; projects: string[] };

/** The share request of target, or null while it names nowhere. */
export function shareRequest(target: ShareTarget): ShareOAuthAppRequest | null {
  if (target.all) return { all: true };
  return target.projects.length > 0 ? { projects: target.projects } : null;
}
