// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CONNECTION_PROPERTY } from '@/features/dags/components/dag-editor/connectionSchema';
import type { ModelDefaults, StepView } from '../contracts';
import { aiActionOf } from '../inspector/sections/ai/sections';
import {
  MODEL_PROPERTY,
  PROVIDER_PROPERTY,
  stepConsumer,
} from '../inspector/widgets/modelStep';
import {
  NO_SHARED_GROUPS,
  sharedGroups,
  skillEntries,
  toolEntries,
} from './slotEntries';
import type { AiStepFacts, SlotEntry, StepModelFacts } from './types';

/** The keys of a chat step's `with` that are not keys of its `llm` block. */
const MESSAGE_KEYS = ['prompt', 'messages'];
const SANDBOX_KEY = 'sandbox';
const MERGE_KEY = '<<';

type Values = Record<string, unknown>;

function isRecord(value: unknown): value is Values {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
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
 * A value with its YAML merge keys applied, as the loader applies them: the
 * keys of a map win over those that `<<` gives, and an earlier map of a
 * merged list wins over a later one. The plain value has its aliases
 * resolved already.
 */
function withMerges(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withMerges);
  if (!isRecord(value)) return value;
  const own = Object.fromEntries(
    Object.entries(value)
      .filter(([key]) => key !== MERGE_KEY)
      .map(([key, item]) => [key, withMerges(item)])
  );
  if (!Object.prototype.hasOwnProperty.call(value, MERGE_KEY)) return own;
  const sources = [value[MERGE_KEY]].flat().map(withMerges).filter(isRecord);
  return Object.assign({}, ...sources.reverse(), own);
}

/**
 * What the slots of a chat or agent step show, or undefined for a step of
 * another action. It reads the step and the DAG's `llm` block as the loader
 * does, without the defaults of the project, which only the server knows.
 * With `docText`, the YAML of the DAG, an entry that YAML nodes share
 * points at the notice of its group in the form.
 */
export function readAiFacts(
  step: StepView,
  defaults: ModelDefaults | undefined,
  docText?: string
): AiStepFacts | undefined {
  const action = aiActionOf(step);
  if (!action || step.broken !== undefined) return undefined;
  const entry = withMerges(step.value) as Values;
  const values = isRecord(entry.with) ? entry.with : {};
  const block = defaults?.llm?.block;
  const dag = block && (withMerges(block) as Values);
  const llm = action === 'chat.completion' ? chatLlm(values, dag) : values;
  const inherited = dag !== undefined && llm === dag;
  // An entry of the DAG's block is no field of the step.
  const own = (entries: SlotEntry[]) =>
    inherited ? entries.map(({ kind, name }) => ({ kind, name })) : entries;
  const shared =
    inherited || docText === undefined
      ? NO_SHARED_GROUPS
      : sharedGroups(step, docText, action, values);
  return {
    model:
      action === 'chat.completion'
        ? modelOf(llm)
        : agentModel(values, defaults),
    tools: own(toolEntries(action, llm, shared)),
    skills: own(skillEntries(llm, shared)),
    inherited,
    sandbox: action === 'agent.run' && values[SANDBOX_KEY] === true,
  };
}
