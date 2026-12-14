// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { StepView, ValidationIssue } from '../../../contracts';
import { MODEL_SECTIONS } from '../../widgets/uiSchema';
import { MCP_SERVERS_PROPERTY } from '../mcpServerEntries';

/** The actions whose form has the sections of an AI step. */
const AI_ACTIONS = ['agent.run', 'chat.completion'] as const;
export type AiAction = (typeof AI_ACTIONS)[number];

export type AiSectionId =
  | 'model'
  | 'system'
  | 'prompt'
  | 'tools'
  | 'skills'
  | 'limits'
  | 'options'
  | 'output';

/** The step key, beside `with`, that the Output section edits. */
export const OUTPUT_SCHEMA_KEY = 'output_schema';

/** A section of the form, with the keys of `with` that it edits. */
export interface AiSection {
  id: AiSectionId;
  /** The title, as a key of the translations. */
  title: string;
  keys: readonly string[];
}

const TOOL_KEYS = ['dags', 'tools', MCP_SERVERS_PROPERTY];

/**
 * The sections of each action in their order: Spec 091 UI contract for
 * agent.run, Spec 090 UI contract for chat.completion. The files of a chat
 * prompt and their size limit go with the prompt.
 */
const SECTIONS: Record<AiAction, readonly AiSection[]> = {
  'agent.run': [
    { id: 'model', title: 'Model', keys: MODEL_SECTIONS['agent.run'] },
    { id: 'system', title: 'System message', keys: ['system'] },
    { id: 'prompt', title: 'Prompt', keys: ['prompt'] },
    { id: 'tools', title: 'Tools', keys: TOOL_KEYS },
    { id: 'skills', title: 'Skills', keys: ['skills'] },
    {
      id: 'limits',
      title: 'Limits',
      keys: ['max_tool_iterations', 'max_tool_calls', 'sandbox'],
    },
    { id: 'output', title: 'Output', keys: [] },
  ],
  'chat.completion': [
    { id: 'model', title: 'Model', keys: MODEL_SECTIONS['chat.completion'] },
    { id: 'system', title: 'System message', keys: ['system'] },
    {
      id: 'prompt',
      title: 'Prompt',
      keys: ['prompt', 'messages', 'files', 'max_file_chars'],
    },
    { id: 'tools', title: 'Tools', keys: TOOL_KEYS },
    { id: 'skills', title: 'Skills', keys: ['skills'] },
    {
      id: 'limits',
      title: 'Limits',
      keys: ['max_tools', 'tool_result_max_bytes', 'max_tool_iterations'],
    },
    {
      id: 'options',
      title: 'Options',
      keys: ['temperature', 'top_p', 'max_tokens'],
    },
    { id: 'output', title: 'Output', keys: [] },
  ],
};

/** The AI action of a step, or null for a step of another action. */
export function aiActionOf(step: StepView): AiAction | null {
  const raw =
    typeof step.value.action === 'string' ? step.value.action : step.action;
  const action = raw?.trim() ?? '';
  return (AI_ACTIONS as readonly string[]).includes(action)
    ? (action as AiAction)
    : null;
}

export function aiSections(action: AiAction): readonly AiSection[] {
  return SECTIONS[action];
}

/**
 * The section that shows a field path relative to the step, or null for a
 * path that no section shows, such as a key of `with` that the schema does
 * not know. An issue of `with` itself, such as a missing prompt, belongs
 * to Prompt.
 */
export function aiSectionOfPath(
  action: AiAction,
  path: string
): AiSectionId | null {
  const [head, key] = path.split(/[.[]/);
  if (head === OUTPUT_SCHEMA_KEY) return 'output';
  if (head !== 'with') return null;
  if (key === undefined) return 'prompt';
  return (
    SECTIONS[action].find((section) => section.keys.includes(key))?.id ?? null
  );
}

/**
 * The field issues of the sections of an AI step, by section, and those
 * under `with` that no section shows.
 */
export function aiSectionIssues(
  action: AiAction,
  fieldIssues: Record<string, ValidationIssue[]>
): {
  sections: Partial<Record<AiSectionId, Record<string, ValidationIssue[]>>>;
  other: Record<string, ValidationIssue[]>;
} {
  const sections: Partial<
    Record<AiSectionId, Record<string, ValidationIssue[]>>
  > = {};
  // No prototype: a field can be named `constructor`.
  const other: Record<string, ValidationIssue[]> = Object.create(null);
  for (const [field, issues] of Object.entries(fieldIssues)) {
    const section = aiSectionOfPath(action, field);
    if (section) {
      (sections[section] ??= Object.create(null))[field] = issues;
    } else if (field.startsWith('with.') || field.startsWith('with[')) {
      other[field] = issues;
    }
  }
  return { sections, other };
}

/** The number of issues of a map of field issues. */
export function issueCount(
  fieldIssues: Record<string, ValidationIssue[]> | undefined
): number {
  return Object.values(fieldIssues ?? {}).reduce(
    (total, issues) => total + issues.length,
    0
  );
}
