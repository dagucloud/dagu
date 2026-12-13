// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps } from '@rjsf/utils';
import { useEffect, useRef } from 'react';
import {
  ConnectionStatus,
  PathsModelChoicesGetParametersQueryConsumer as Consumer,
  type components,
} from '@/api/v1/schema';
import {
  CONNECTION_PROPERTY,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { LOCAL_NODE } from '@/pages/connections/shared';
import { findReferenceTokens } from '../../references/tokens';
import { useObjectData } from './ObjectTemplate';

type ModelChoices = components['schemas']['ModelChoiceListResponse'];
export type ModelChoice = components['schemas']['ModelChoice'];
export type CatalogModel = components['schemas']['ModelChoiceModel'];

/** The actions whose `with` has a Model section (Spec 093 Step Forms). */
const MODEL_ACTIONS = ['chat.completion', 'agent.run', 'harness.run'] as const;
export type ModelAction = (typeof MODEL_ACTIONS)[number];

export function isModelAction(action: string): action is ModelAction {
  return (MODEL_ACTIONS as readonly string[]).includes(action);
}

/** The `ui:options` key that names the action of a field of the section. */
export const MODEL_ACTION_OPTION = 'modelAction';
/**
 * The `ui:options` key of the uiSchema that a field of the section renders
 * with while the step takes no model connection.
 */
export const PLAIN_OPTION = 'plain';

export const PROVIDER_PROPERTY = 'provider';
export const MODEL_PROPERTY = 'model';
export const EFFORT_PROPERTY = 'effort';

/** The keys of a chat.completion step on the old keys that a connection replaces. */
export const OLD_CHAT_KEYS = [PROVIDER_PROPERTY, 'base_url', 'api_key_name'];

const CLI_CONSUMERS: readonly string[] = [
  Consumer.claude,
  Consumer.codex,
  Consumer.opencode,
  Consumer.pi,
];

/**
 * The consumer of a step of action: chat.completion, or the CLI that
 * provider names when an adapter serves it. Null for another provider, a
 * reference, or none.
 */
export function stepConsumer(
  action: ModelAction,
  provider: unknown
): Consumer | null {
  if (action === 'chat.completion') {
    return Consumer.chat_completion;
  }
  const name = typeof provider === 'string' ? provider.trim() : '';
  return CLI_CONSUMERS.includes(name) ? (name as Consumer) : null;
}

/**
 * The model choices of a step. `plain` while the editor has no list of
 * connections, names no DAG, or the step has no consumer, and when the
 * read failed: the fields then take text, as without choices.
 */
export type ModelChoicesState =
  | { state: 'plain' }
  | { state: 'loading' }
  | { state: 'ready'; choices: ModelChoices };

const PLAIN: ModelChoicesState = { state: 'plain' };
const LOADING: ModelChoicesState = { state: 'loading' };

/**
 * Reads the model choices of the editor's DAG for consumer once per
 * session. With refresh, it reads them again when the list of connections
 * changes, as after an add or a key rotation; one field of a step does so.
 */
function useModelChoices(
  connections: EditorConnections,
  consumer: Consumer | null,
  refresh: boolean
): ModelChoicesState {
  const ready = connections.state === 'ready' ? connections : null;
  const dag = ready?.dag ?? '';
  const enabled = dag !== '' && consumer !== null;
  const { data, error, mutate } = useQuery(
    '/model-choices',
    whenEnabled(enabled, {
      params: {
        query: { dag, consumer: consumer!, remoteNode: LOCAL_NODE },
      },
    }),
    { ...PREFETCH_OPTIONS, shouldRetryOnError: false }
  );
  const listKey = (ready?.list ?? [])
    .map((c) => `${c.name}:${c.status}:${c.updatedAt}`)
    .join('\n');
  const seen = useRef(listKey);
  useEffect(() => {
    if (seen.current === listKey) {
      return;
    }
    seen.current = listKey;
    if (refresh && enabled) {
      void mutate();
    }
  }, [enabled, listKey, mutate, refresh]);
  if (!enabled) {
    return PLAIN;
  }
  if (data) {
    return { state: 'ready', choices: data };
  }
  return error ? PLAIN : LOADING;
}

/**
 * What a step takes with no `connection` (Spec 093 Keys): the DAG's
 * `llm.connection`, the CLI's own sign-in, or the provider keys of a chat
 * step. `required` for an agent.run step that cannot use the inherited
 * connection, or has none.
 */
export type Fallback =
  | { kind: 'llm'; name: string }
  | { kind: 'sign-in' }
  | { kind: 'provider' }
  | { kind: 'required' };

/** A step of the section as its fields read it. */
export interface ModelStep {
  action: ModelAction;
  consumer: Consumer | null;
  choices: ModelChoicesState;
  fallback: Fallback;
  /** The model connection that the step takes, its own or the DAG's; empty for none. */
  connection: string;
  /** The choice of that connection, when the choices list it. */
  choice?: ModelChoice;
  /** The step's model as text: empty when it has none or a model list. */
  model: string;
  /** The DAG's `llm.model`, when the step takes it in place of its own. */
  inheritedModel: string;
  effort: string;
}

function textOf(value: unknown): string {
  return typeof value === 'string' || typeof value === 'number'
    ? String(value)
    : '';
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function fallbackOf(
  action: ModelAction,
  values: Record<string, unknown>,
  choices: ModelChoicesState
): Fallback {
  const llm =
    choices.state === 'ready' ? (choices.choices.llmConnection ?? '') : '';
  switch (action) {
    case 'harness.run':
      return { kind: 'sign-in' };
    case 'chat.completion':
      // A model list and the old keys come before llm.connection.
      return values[PROVIDER_PROPERTY] !== undefined ||
        Array.isArray(values[MODEL_PROPERTY]) ||
        !llm
        ? { kind: 'provider' }
        : { kind: 'llm', name: llm };
    case 'agent.run': {
      const usable =
        choices.state === 'ready' &&
        choices.choices.connections.some(
          (choice) => choice.name === llm && !choice.disabledReason
        );
      return usable ? { kind: 'llm', name: llm } : { kind: 'required' };
    }
  }
}

/**
 * The step of action whose `with` is values, with the choices of its
 * consumer.
 */
export function modelStepOf(
  action: ModelAction,
  values: Record<string, unknown>,
  choices: ModelChoicesState,
  consumer: Consumer | null
): ModelStep {
  const fallback = fallbackOf(action, values, choices);
  const own = textOf(values[CONNECTION_PROPERTY]);
  const connection = own || (fallback.kind === 'llm' ? fallback.name : '');
  const ready = choices.state === 'ready' ? choices.choices : null;
  const model = textOf(values[MODEL_PROPERTY]);
  return {
    action,
    consumer,
    choices,
    fallback,
    connection,
    choice: ready?.connections.find((choice) => choice.name === connection),
    model,
    inheritedModel:
      ready &&
      values[MODEL_PROPERTY] === undefined &&
      connection !== '' &&
      connection === ready.llmConnection
        ? (ready.llmModel ?? '')
        : '',
    effort: textOf(values[EFFORT_PROPERTY]),
  };
}

/**
 * The step of an rjsf field of the Model section, or null for a field
 * outside it. refresh reads the choices again when the connections change.
 */
export function useModelStep(
  props: FieldProps,
  connections: EditorConnections,
  refresh = false
): ModelStep | null {
  const data = useObjectData();
  const option = getUiOptions(props.uiSchema)[MODEL_ACTION_OPTION];
  const action =
    typeof option === 'string' && isModelAction(option) ? option : null;
  const values = isRecord(data) ? data : {};
  const consumer = action
    ? stepConsumer(action, values[PROVIDER_PROPERTY])
    : null;
  const choices = useModelChoices(connections, consumer, refresh);
  return action ? modelStepOf(action, values, choices, consumer) : null;
}

/** The choice of the step's connection, when the step can use it. */
export function usableChoice(step: ModelStep): ModelChoice | undefined {
  return step.choice && !step.choice.disabledReason ? step.choice : undefined;
}

/** The catalog entry of the step's model, own or inherited. */
export function catalogModel(step: ModelStep): CatalogModel | undefined {
  const id = step.model || step.inheritedModel;
  return usableChoice(step)?.models.find((model) => model.id === id);
}

/** The effort levels that the step's CLI and model accept, from the lowest. */
export function effortLevels(step: ModelStep): string[] {
  if (step.choices.state !== 'ready') {
    return [];
  }
  return catalogModel(step)?.efforts ?? step.choices.choices.efforts;
}

/** A warning of a field, as a message of the catalogs and its values. */
export interface FieldWarning {
  text: string;
  values: Record<string, string>;
}

function isLiteral(text: string): boolean {
  return text !== '' && findReferenceTokens(text).length === 0;
}

function distance(a: string, b: string): number {
  let row = Array.from({ length: b.length + 1 }, (_, i) => i);
  for (let i = 1; i <= a.length; i++) {
    const next = [i];
    for (let j = 1; j <= b.length; j++) {
      next[j] = Math.min(
        row[j]! + 1,
        next[j - 1]! + 1,
        row[j - 1]! + (a[i - 1] === b[j - 1] ? 0 : 1)
      );
    }
    row = next;
  }
  return row[b.length]!;
}

/** The ID of ids closest to id, the first of a tie. */
export function closestId(id: string, ids: string[]): string {
  const needle = id.toLowerCase();
  let best = '';
  let bestDistance = Infinity;
  for (const candidate of ids) {
    const d = distance(needle, candidate.toLowerCase());
    if (d < bestDistance) {
      best = candidate;
      bestDistance = d;
    }
  }
  return best;
}

/**
 * The warnings of the step's own model, which block neither a save nor a
 * run: a model that `allowed_models` lacks, and one that a complete
 * catalog lacks, with its closest ID. A reference gets none.
 */
export function modelWarnings(step: ModelStep): FieldWarning[] {
  const choice = usableChoice(step);
  const { model } = step;
  if (!choice || !isLiteral(model)) {
    return [];
  }
  const warnings: FieldWarning[] = [];
  const values = { model, connection: choice.name };
  if (
    choice.allowedModels.length > 0 &&
    !choice.allowedModels.includes(model)
  ) {
    warnings.push({
      text: '{connection} does not allow the model {model}.',
      values,
    });
  }
  const ids = choice.models.map((entry) => entry.id);
  if (ids.length > 0 && !choice.truncated && !ids.includes(model)) {
    warnings.push({
      text: '{model} is not a model of {connection}. Did you mean {closest}?',
      values: { ...values, closest: closestId(model, ids) },
    });
  }
  return warnings;
}

/**
 * The warning of an effort level that the step's CLI accepts and its
 * model's catalog entry lacks. A level that the CLI does not accept is an
 * error of validation.
 */
export function effortWarnings(step: ModelStep): FieldWarning[] {
  const entry = catalogModel(step);
  const { effort } = step;
  if (
    !entry ||
    step.choices.state !== 'ready' ||
    !isLiteral(effort) ||
    !(step.choices.choices.efforts as string[]).includes(effort) ||
    (entry.efforts as string[]).includes(effort)
  ) {
    return [];
  }
  return [
    {
      text: '{model} has no effort level {effort} on {connection}.',
      values: { model: entry.id, effort, connection: step.connection },
    },
  ];
}

/** The warning of a connection whose key the provider rejected. */
export function connectionWarnings(
  step: ModelStep,
  connections: EditorConnections
): FieldWarning[] {
  const listed =
    connections.state === 'ready'
      ? connections.list.find((c) => c.name === step.connection)
      : undefined;
  return listed?.status === ConnectionStatus.needs_reconnect
    ? [
        {
          text: 'The provider rejected the key of {connection}. A manager can rotate it on the Connections page.',
          values: { connection: step.connection },
        },
      ]
    : [];
}
