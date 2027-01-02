// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { getUiOptions, type FieldProps } from '@rjsf/utils';
import { useMemo, useRef } from 'react';
import type { Middleware } from 'swr';
import { ConnectionStatus, type components } from '@/api/v1/schema';
import {
  CONNECTION_PROPERTY,
  type EditorConnections,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { useCliProviders } from '@/hooks/useCliProviders';
import { type CliProvider, findCliProvider } from '@/lib/cliProviders';
import { LOCAL_NODE } from '@/pages/connections/shared';
import type { ModelDefaults } from '../../contracts';
import { findReferenceTokens } from '../../references/tokens';
import type { InspectorFormContext } from './index';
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

/** The consumer of the model choices of a chat.completion step. */
const CHAT_COMPLETION_CONSUMER = 'chat.completion';

/**
 * The built-in CLI of clis that an agent step of action runs, as the loader
 * resolves its provider: the step's own, or for a harness.run step without
 * one, the provider of the DAG's `harness` block. A custom harness of that
 * name runs in place of a built-in CLI in both actions. Undefined for
 * chat.completion, a custom harness, a reference, no provider, and while
 * clis is unknown.
 */
export function stepCli(
  action: ModelAction,
  provider: unknown,
  clis: readonly CliProvider[] | undefined,
  defaults?: ModelDefaults
): CliProvider | undefined {
  if (action === 'chat.completion') {
    return undefined;
  }
  const own = typeof provider === 'string' ? provider.trim() : '';
  const name =
    own ||
    (action === 'harness.run'
      ? (defaults?.harness?.provider?.trim() ?? '')
      : '');
  if (defaults?.harnesses?.includes(name)) {
    return undefined;
  }
  return findCliProvider(clis, name);
}

/**
 * The consumer of a step of action: chat.completion, or the CLI of clis
 * with a model adapter that the step runs (stepCli). Null for another CLI,
 * a custom harness, a reference, or none, and while clis is unknown.
 */
export function stepConsumer(
  action: ModelAction,
  provider: unknown,
  clis: readonly CliProvider[] | undefined,
  defaults?: ModelDefaults
): string | null {
  if (action === 'chat.completion') {
    return CHAT_COMPLETION_CONSUMER;
  }
  const cli = stepCli(action, provider, clis, defaults);
  return cli && cli.protocols.length > 0 ? cli.name : null;
}

/**
 * The model choices of a step. `plain` while the editor has no list of
 * connections, names no DAG, or the step has no consumer: the fields then
 * take text. `failed` when the read failed, which retry reads again.
 * `fresh` is false for the choices read before the latest change of the
 * list or the saved DAG, which stay shown while they are read again.
 */
export type ModelChoicesState =
  | { state: 'plain' }
  | { state: 'loading' }
  | { state: 'failed'; retry(): Promise<unknown> }
  | { state: 'ready'; choices: ModelChoices; fresh: boolean };

const PLAIN: ModelChoicesState = { state: 'plain' };
const LOADING: ModelChoicesState = { state: 'loading' };

/**
 * Adds revision to the SWR key of a read, so that a read of another
 * revision has its own entry. The request stays as it is.
 */
function keyedBy(revision: number): Middleware {
  return (useSWRNext) => (key, fetcher, config) =>
    useSWRNext(Array.isArray(key) ? [...key, revision] : key, fetcher, config);
}

/**
 * Reads the model choices of the editor's DAG for consumer, once for each
 * consumer and revision of the editor's connections. The choices of an
 * earlier revision stay shown, not fresh, while the new ones load.
 */
function useModelChoices(
  connections: EditorConnections,
  consumer: string | null
): ModelChoicesState {
  const dag = connections.state === 'ready' ? (connections.dag ?? '') : '';
  const revision =
    connections.state === 'ready' ? (connections.choicesRevision ?? 0) : 0;
  const enabled = dag !== '' && consumer !== null;
  const use = useMemo(() => [keyedBy(revision)], [revision]);
  const { data, error, mutate } = useQuery(
    '/model-choices',
    whenEnabled(enabled, {
      params: {
        query: { dag, consumer: consumer!, remoteNode: LOCAL_NODE },
      },
    }),
    { ...PREFETCH_OPTIONS, shouldRetryOnError: false, use }
  );
  const key = `${dag}\n${consumer}`;
  const last = useRef<{ key: string; choices: ModelChoices } | null>(null);
  if (data) {
    last.current = { key, choices: data };
  }
  if (!enabled) {
    return PLAIN;
  }
  if (error && !data) {
    return { state: 'failed', retry: () => mutate() };
  }
  if (data) {
    return { state: 'ready', choices: data, fresh: true };
  }
  return last.current?.key === key
    ? { state: 'ready', choices: last.current.choices, fresh: false }
    : LOADING;
}

/**
 * What a step takes with no `connection` (Spec 093 Keys): the inherited
 * connection, the `llm.connection` of the DAG or the namespace, or the
 * `connection` of the DAG's `harness` block for a harness.run step; the
 * CLI's own sign-in; or the provider keys of a chat step. `required` for an
 * agent.run step that cannot use the inherited connection, or has none and
 * cannot run its CLI on the own sign-in.
 */
export type Fallback =
  | { kind: 'llm'; name: string }
  | { kind: 'sign-in' }
  | { kind: 'provider' }
  | { kind: 'required' };

/** A step of the section as its fields read it. */
export interface ModelStep {
  action: ModelAction;
  consumer: string | null;
  choices: ModelChoicesState;
  fallback: Fallback;
  /** The model connection that the step takes, its own or the DAG's; empty for none. */
  connection: string;
  /** The choice of that connection, when the choices list it. */
  choice?: ModelChoice;
  /** The step's model as text: empty when it has none or a model list. */
  model: string;
  /** The inherited model, when the step takes it in place of its own. */
  inheritedModel: string;
  effort: string;
  /** Whether a chat step has a model list, whose entries name their connections. */
  modelList: boolean;
}

function textOf(value: unknown): string {
  return typeof value === 'string' || typeof value === 'number'
    ? String(value)
    : '';
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** An inherited connection and its single model. */
interface Inherited {
  connection: string;
  model: string;
}

/**
 * The `llm` default of a step: the draft's `llm` block when it names a
 * connection, or sets a provider or a model list, which replace one of the
 * base config; otherwise the saved DAG's, as the choices give it.
 */
function llmDefaultOf(
  choices: ModelChoicesState,
  defaults: ModelDefaults | undefined
): Inherited {
  const draft = defaults?.llm;
  if (draft?.connection) {
    return { connection: draft.connection, model: draft.model ?? '' };
  }
  if (draft?.replacesConnection || choices.state !== 'ready') {
    return { connection: '', model: '' };
  }
  return {
    connection: choices.choices.llmConnection ?? '',
    model: choices.choices.llmModel ?? '',
  };
}

/**
 * The connection and model that a step of action inherits: for a
 * harness.run step, those of the draft's `harness` block; for another, the
 * `llm` default.
 */
function inheritedOf(
  action: ModelAction,
  choices: ModelChoicesState,
  defaults: ModelDefaults | undefined
): Inherited {
  if (action !== 'harness.run') {
    return llmDefaultOf(choices, defaults);
  }
  return {
    connection: defaults?.harness?.connection ?? '',
    model: defaults?.harness?.model ?? '',
  };
}

function fallbackOf(
  action: ModelAction,
  values: Record<string, unknown>,
  choices: ModelChoicesState,
  llm: string,
  agentRunSignIn: boolean
): Fallback {
  switch (action) {
    case 'harness.run':
      return llm ? { kind: 'llm', name: llm } : { kind: 'sign-in' };
    case 'chat.completion':
      // A model list and the old keys come before llm.connection.
      return values[PROVIDER_PROPERTY] !== undefined ||
        Array.isArray(values[MODEL_PROPERTY]) ||
        !llm
        ? { kind: 'provider' }
        : { kind: 'llm', name: llm };
    case 'agent.run': {
      if (choices.state !== 'ready') {
        return { kind: 'required' };
      }
      if (!llm) {
        return { kind: agentRunSignIn ? 'sign-in' : 'required' };
      }
      const usable = choices.choices.connections.some(
        (choice) => choice.name === llm && !choice.disabledReason
      );
      return usable ? { kind: 'llm', name: llm } : { kind: 'required' };
    }
  }
}

/**
 * The step of action whose `with` is values, with the choices of its
 * consumer and the DAG-level keys of the draft. agentRunSignIn tells whether
 * an agent.run step can run its CLI on the own sign-in.
 */
export function modelStepOf(
  action: ModelAction,
  values: Record<string, unknown>,
  choices: ModelChoicesState,
  consumer: string | null,
  defaults: ModelDefaults | undefined,
  agentRunSignIn: boolean
): ModelStep {
  const llm = inheritedOf(action, choices, defaults);
  const fallback = fallbackOf(
    action,
    values,
    choices,
    llm.connection,
    agentRunSignIn
  );
  const own = textOf(values[CONNECTION_PROPERTY]);
  const connection = own || (fallback.kind === 'llm' ? fallback.name : '');
  const ready = choices.state === 'ready' ? choices.choices : null;
  return {
    action,
    consumer,
    choices,
    fallback,
    connection,
    choice: ready?.connections.find((choice) => choice.name === connection),
    model: textOf(values[MODEL_PROPERTY]),
    inheritedModel:
      values[MODEL_PROPERTY] === undefined &&
      connection !== '' &&
      connection === llm.connection
        ? llm.model
        : '',
    effort: textOf(values[EFFORT_PROPERTY]),
    modelList: Array.isArray(values[MODEL_PROPERTY]),
  };
}

/**
 * The step of an rjsf field of the Model section, or null for a field
 * outside it.
 */
export function useModelStep(
  props: FieldProps,
  connections: EditorConnections
): ModelStep | null {
  const data = useObjectData();
  const option = getUiOptions(props.uiSchema)[MODEL_ACTION_OPTION];
  const action =
    typeof option === 'string' && isModelAction(option) ? option : null;
  const context = props.registry.formContext as
    | Partial<InspectorFormContext>
    | undefined;
  const defaults = context?.modelDefaults;
  const values = isRecord(data) ? data : {};
  const provider = values[PROVIDER_PROPERTY];
  const clis = useCliProviders();
  const consumer = action
    ? stepConsumer(action, provider, clis, defaults)
    : null;
  const choices = useModelChoices(connections, consumer);
  if (!action) {
    return null;
  }
  const agentRunSignIn =
    !context?.sandboxed &&
    Boolean(stepCli(action, provider, clis, defaults)?.agentRunSignIn);
  return modelStepOf(
    action,
    values,
    choices,
    consumer,
    defaults,
    agentRunSignIn
  );
}

/** The choice of the step's connection, when the step can use it. */
export function usableChoice(step: ModelStep): ModelChoice | undefined {
  return step.choice && !step.choice.disabledReason ? step.choice : undefined;
}

/** The model that the step takes: its own, or the DAG's `llm.model`. */
function effectiveModel(step: ModelStep): string {
  return step.model || step.inheritedModel;
}

/** The catalog entry of the step's model, own or inherited. */
export function catalogModel(step: ModelStep): CatalogModel | undefined {
  const id = effectiveModel(step);
  return usableChoice(step)?.models.find((model) => model.id === id);
}

/** The model aliases of the step's CLI. */
export function modelAliases(step: ModelStep): string[] {
  return step.choices.state === 'ready' ? step.choices.choices.aliases : [];
}

/**
 * The effort levels that the step's CLI and model accept, from the lowest:
 * those that the CLI accepts on the protocol of the step's connection, or on
 * any of its protocols while the step cannot use the connection.
 */
export function effortLevels(step: ModelStep): string[] {
  if (step.choices.state !== 'ready') {
    return [];
  }
  return (
    catalogModel(step)?.efforts ??
    usableChoice(step)?.efforts ??
    step.choices.choices.efforts
  );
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
 * The warnings of the step's model, own or inherited, which block neither
 * a save nor a run: a model that `allowed_models` lacks, and one that the
 * catalog lacks, with its closest ID. A reference, an alias of the CLI,
 * and a truncated catalog get none.
 */
export function modelWarnings(step: ModelStep): FieldWarning[] {
  const choice = usableChoice(step);
  const model = effectiveModel(step);
  if (
    !choice ||
    !isLiteral(model) ||
    choice.truncated ||
    modelAliases(step).includes(model)
  ) {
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
  if (ids.length > 0 && !ids.includes(model)) {
    warnings.push({
      text: '{model} is not a model of {connection}. Did you mean {closest}?',
      values: { ...values, closest: closestId(model, ids) },
    });
  }
  return warnings;
}

/**
 * The warning of an effort level that the step's CLI accepts on the
 * protocol of its connection and its model's catalog entry lacks. A level
 * that the CLI does not accept there is an issue of validation.
 */
export function effortWarnings(step: ModelStep): FieldWarning[] {
  const choice = usableChoice(step);
  const entry = catalogModel(step);
  const { effort } = step;
  if (
    !choice ||
    !entry ||
    !isLiteral(effort) ||
    !(choice.efforts as string[]).includes(effort) ||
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
