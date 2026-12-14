// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ModelDefaults, StepView } from '../contracts';
import { aiActionOf, type AiAction } from '../inspector/sections/ai/sections';
import { MCP_SERVERS_PROPERTY } from '../inspector/sections/mcpServerEntries';
import {
  MODEL_PROPERTY,
  PROVIDER_PROPERTY,
  modelStepOf,
  stepConsumer,
  type ModelChoicesState,
} from '../inspector/widgets/modelStep';
import type { AiStepFacts, StepModelFacts } from './types';

/** The canvas reads no model choices: a node shows what the YAML names. */
const NO_CHOICES: ModelChoicesState = { state: 'plain' };

function isRecord(value: unknown): value is Record<string, unknown> {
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

function modelFacts(
  action: AiAction,
  values: Record<string, unknown>,
  defaults: ModelDefaults | undefined
): StepModelFacts {
  const list = values[MODEL_PROPERTY];
  if (Array.isArray(list)) {
    const first: Record<string, unknown> = isRecord(list[0]) ? list[0] : {};
    return {
      name: text(first.name),
      via: text(first.connection) || text(first[PROVIDER_PROPERTY]),
      more: Math.max(0, list.length - 1),
    };
  }
  const step = modelStepOf(
    action,
    values,
    NO_CHOICES,
    stepConsumer(action, values[PROVIDER_PROPERTY], defaults),
    defaults
  );
  // A chat step that names no model, no connection and no provider takes
  // the whole `llm` block of the DAG, a provider and its model included.
  const inheritsLlm =
    action === 'chat.completion' &&
    !step.connection &&
    values[MODEL_PROPERTY] === undefined &&
    values[PROVIDER_PROPERTY] === undefined;
  return {
    name:
      step.model ||
      step.inheritedModel ||
      (inheritsLlm ? (defaults?.llm?.model ?? '') : ''),
    via: step.connection || text(values[PROVIDER_PROPERTY]),
    more: 0,
  };
}

/**
 * What the slots of a chat or agent step show, or undefined for a step of
 * another action.
 */
export function readAiFacts(
  step: StepView,
  defaults: ModelDefaults | undefined
): AiStepFacts | undefined {
  const action = aiActionOf(step);
  if (!action || step.broken !== undefined) return undefined;
  const values = isRecord(step.value.with) ? step.value.with : {};
  return {
    model: modelFacts(action, values, defaults),
    hasTools: ['dags', 'tools', MCP_SERVERS_PROPERTY].some((key) =>
      names(values[key])
    ),
    hasSkills: names(values.skills),
  };
}
