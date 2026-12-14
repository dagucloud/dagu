// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CONNECTION_PROPERTY } from '@/features/dags/components/dag-editor/connectionSchema';
import type { ModelDefaults, StepView } from '../contracts';
import { aiActionOf } from '../inspector/sections/ai/sections';
import { MCP_SERVERS_PROPERTY } from '../inspector/sections/mcpServerEntries';
import {
  MODEL_PROPERTY,
  PROVIDER_PROPERTY,
  stepConsumer,
} from '../inspector/widgets/modelStep';
import type { AiStepFacts, StepModelFacts } from './types';

/** The keys of a chat step's `with` that are not keys of its `llm` block. */
const MESSAGE_KEYS = ['prompt', 'messages'];
const TOOL_KEYS = ['dags', 'tools', MCP_SERVERS_PROPERTY];

type Values = Record<string, unknown>;

function isRecord(value: unknown): value is Values {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

// True when a value names at least one entry: a non-empty list, a map with
// such a value, or a scalar other than false.
function names(value: unknown): boolean {
  if (Array.isArray(value)) return value.length > 0;
  if (isRecord(value)) return Object.values(value).some(names);
  return value !== undefined && value !== null && value !== false;
}

/** The model of an `llm` block: its single model, or its model list. */
function modelOf(llm: Values): StepModelFacts {
  const list = llm[MODEL_PROPERTY];
  const connection = text(llm[CONNECTION_PROPERTY]);
  if (!Array.isArray(list)) {
    return {
      name: text(list),
      via: connection || text(llm[PROVIDER_PROPERTY]),
      more: 0,
    };
  }
  const first: Values = isRecord(list[0]) ? list[0] : {};
  return {
    name: text(first.name),
    via: text(first[CONNECTION_PROPERTY]) || text(first[PROVIDER_PROPERTY]),
    more: Math.max(0, list.length - 1),
  };
}

/**
 * The `llm` block that a chat step runs with (Spec 093 Keys). A step with
 * no key besides its messages takes the whole block of the DAG. A step
 * with its own keys replaces that block; it takes only the DAG's
 * connection when it names no provider and no model list, and the DAG's
 * model when it names none and runs on that connection.
 */
function chatLlm(values: Values, dag: Values | undefined): Values {
  const own = Object.fromEntries(
    Object.entries(values).filter(([key]) => !MESSAGE_KEYS.includes(key))
  );
  if (Object.keys(own).length === 0) return dag ?? {};
  const inherits =
    !text(own[CONNECTION_PROPERTY]) &&
    !text(own[PROVIDER_PROPERTY]) &&
    !Array.isArray(own[MODEL_PROPERTY]);
  const connection = inherits
    ? text(dag?.[CONNECTION_PROPERTY])
    : text(own[CONNECTION_PROPERTY]);
  const sameConnection =
    connection !== '' && connection === text(dag?.[CONNECTION_PROPERTY]);
  return {
    ...own,
    [CONNECTION_PROPERTY]: connection,
    [MODEL_PROPERTY]:
      !text(own[MODEL_PROPERTY]) && sameConnection
        ? dag?.[MODEL_PROPERTY]
        : own[MODEL_PROPERTY],
  };
}

/**
 * The model of an agent step (Spec 093 Keys). A step with no `connection`
 * key takes the DAG's `llm.connection` when its provider is a CLI with an
 * adapter, and a step with no `model` key on that connection takes
 * `llm.model`.
 */
function agentModel(
  values: Values,
  defaults: ModelDefaults | undefined
): StepModelFacts {
  const provider = text(values[PROVIDER_PROPERTY]);
  const dag = defaults?.llm?.connection ?? '';
  const adapter =
    stepConsumer('agent.run', provider, defaults) !== null &&
    !defaults?.harnesses?.includes(provider);
  const connection =
    values[CONNECTION_PROPERTY] === undefined && adapter
      ? dag
      : text(values[CONNECTION_PROPERTY]);
  const model =
    values[MODEL_PROPERTY] === undefined &&
    connection !== '' &&
    connection === dag
      ? (defaults?.llm?.model ?? '')
      : text(values[MODEL_PROPERTY]);
  return { name: model, via: connection || provider, more: 0 };
}

/**
 * What the slots of a chat or agent step show, or undefined for a step of
 * another action. It reads the step and the DAG's `llm` block as the loader
 * does, without the defaults of the project, which only the server knows.
 */
export function readAiFacts(
  step: StepView,
  defaults: ModelDefaults | undefined
): AiStepFacts | undefined {
  const action = aiActionOf(step);
  if (!action || step.broken !== undefined) return undefined;
  const values = isRecord(step.value.with) ? step.value.with : {};
  const dag = defaults?.llm?.block;
  const llm = action === 'chat.completion' ? chatLlm(values, dag) : values;
  return {
    model:
      action === 'chat.completion'
        ? modelOf(llm)
        : agentModel(values, defaults),
    hasTools: TOOL_KEYS.some((key) => names(llm[key])),
    hasSkills: names(llm.skills),
    inherited: dag !== undefined && llm === dag,
  };
}
