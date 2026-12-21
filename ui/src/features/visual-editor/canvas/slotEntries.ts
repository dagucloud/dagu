// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { CliProvider } from '@/lib/cliProviders';
import type { StepView } from '../contracts';
import { stepFieldsInYaml, stepValueMerged } from '../doc';
import type { AiAction } from '../inspector/sections/ai/sections';
import {
  isConnectionName,
  MCP_SERVERS_PROPERTY,
  mcpServersRefusal,
  readEntries,
} from '../inspector/sections/mcpServerEntries';
import { isRecord } from '../record';
import { isShellForm } from '../tools/builtin';
import {
  dagToolsShowTools,
  DAGS_KEY,
  readDagTools,
  TOOLS_KEY,
} from '../tools/parse';
import { readStepSkills, SKILLS_PROPERTY } from '../tools/skills';
import type { SlotEntry } from './types';

type Values = Record<string, unknown>;

const BUILTIN_KEY = 'builtin';
const SHELL_TOOL = 'shell';

/**
 * The groups of entries that the step form leaves to the YAML because YAML
 * nodes share them or a merge key gives them: it shows only a notice there.
 */
export interface SharedGroups {
  dags: boolean;
  builtin: boolean;
  mcp: boolean;
  skills: boolean;
}

export const NO_SHARED_GROUPS: SharedGroups = {
  dags: false,
  builtin: false,
  mcp: false,
  skills: false,
};

// Marks without which no node of a step is shared: an anchor, an alias or
// a merge key.
const SHARING = /[&*]|<</;

/**
 * The YAML of a step in text, from the line of the dash before it, which
 * holds the anchor or tag of `- &base` on a step of a list.
 */
export function stepSource(text: string, step: StepView): string {
  const dash = text.lastIndexOf('-', step.range.from - 1);
  const start = Math.min(text.lastIndexOf('\n', dash) + 1, step.range.from);
  return text.slice(start, step.range.to);
}

const MERGE_KEY = '<<';

/**
 * The value of the step as the loader reads it, with its merge keys
 * applied, or null when the YAML gives no map. `text` is the YAML of the
 * DAG; a step whose YAML has no merge key is not read again.
 */
export function loadedStepValue(
  step: StepView,
  text: string | undefined
): Record<string, unknown> | null {
  return text !== undefined && stepSource(text, step).includes(MERGE_KEY)
    ? stepValueMerged(text, step.key)
    : step.value;
}

/**
 * The shared groups of the step, by the rules of the step form. `text` is
 * the YAML of the DAG; a step whose YAML has no anchor, alias or merge key
 * shares nothing, and its YAML is not read again.
 */
export function sharedGroups(
  step: StepView,
  text: string,
  action: AiAction,
  values: Values
): SharedGroups {
  if (!SHARING.test(stepSource(text, step))) {
    return NO_SHARED_GROUPS;
  }
  const keys = [DAGS_KEY, TOOLS_KEY, MCP_SERVERS_PROPERTY, SKILLS_PROPERTY];
  const [dags, tools, mcp, skills] = stepFieldsInYaml(
    text,
    step.key,
    keys.map((key) => ['with', key])
  ).map(({ shared, merged }) => ({ shared, inYaml: shared || merged }));
  return {
    dags:
      !!dags?.inYaml || (dagToolsShowTools(action, values) && !!tools?.inYaml),
    builtin: !!tools?.inYaml,
    mcp: !!mcp?.shared,
    skills: !!skills?.inYaml,
  };
}

/** The row of a group of entries that the step form leaves to the YAML. */
function yamlOnly(kind: SlotEntry['kind'], key: string): SlotEntry {
  return { kind, name: '', path: `with.${key}` };
}

/** Points each entry of a shared group at the notice of the group. */
function atGroup(entries: SlotEntry[], key: string, shared: boolean) {
  return shared
    ? entries.map((entry) => ({ ...entry, path: `with.${key}` }))
    : entries;
}

// The DAG tools of `dags`, with the list form of `tools` where the form
// shows it, and its YAML-only row for another value of `tools`.
function dagEntries(
  action: AiAction,
  values: Values,
  shared: boolean
): SlotEntry[] {
  const tools = values[TOOLS_KEY];
  const rows: SlotEntry[] =
    dagToolsShowTools(action, values) &&
    tools !== undefined &&
    tools !== null &&
    !Array.isArray(tools)
      ? [yamlOnly('dag', TOOLS_KEY)]
      : [];
  const read = readDagTools(values);
  if (read === null) return [...rows, yamlOnly('dag', DAGS_KEY)];
  return [
    ...rows,
    ...atGroup(
      read.entries.map((entry) => ({
        kind: 'dag' as const,
        name: entry.kind === 'dag' ? entry.name.trim() : '',
        path: entry.path,
      })),
      DAGS_KEY,
      shared
    ),
  ];
}

// The category `builtin` of the tool map of an agent step: a row for each
// tool that cli, the built-in CLI of the step, has, and one YAML-only row
// for what the form leaves to the YAML.
function builtinEntries(
  values: Values,
  shared: boolean,
  cli: CliProvider | undefined
): SlotEntry[] {
  const tools = values[TOOLS_KEY];
  if (tools === undefined || Array.isArray(tools)) return [];
  const group = [yamlOnly('builtin', TOOLS_KEY)];
  if (!isRecord(tools)) return group;
  const builtin = tools[BUILTIN_KEY];
  if (builtin !== undefined && !isRecord(builtin)) return group;
  const offered: string[] = cli?.builtinTools.map((tool) => tool.name) ?? [];
  const names = Object.keys(builtin ?? {});
  const rows = names
    .filter((name) => offered.includes(name))
    .map((name): SlotEntry => {
      const value = builtin?.[name];
      const valid = name === SHELL_TOOL ? isShellForm(value) : value === true;
      return {
        kind: 'builtin',
        name: valid ? name : '',
        path: `with.${TOOLS_KEY}.${BUILTIN_KEY}.${name}`,
      };
    });
  // The form shows nothing of a tool that the provider lacks, nor of a
  // category besides builtin.
  const unshown =
    names.some((name) => !offered.includes(name)) ||
    Object.keys(tools).some((key) => key !== BUILTIN_KEY);
  return atGroup([...rows, ...(unshown ? group : [])], TOOLS_KEY, shared);
}

// The servers of `mcp_servers`. An entry that names no mcp connection, or
// a name that the loader refuses, has no name here: the raw value can hold
// a credential.
function mcpEntries(
  action: AiAction,
  values: Values,
  shared: boolean,
  cli: CliProvider | undefined
): SlotEntry[] {
  const value = values[MCP_SERVERS_PROPERTY];
  if (value === undefined || value === null) return [];
  const entries = readEntries(value);
  if (mcpServersRefusal(action, cli) !== null || entries === null) {
    return [yamlOnly('mcp', MCP_SERVERS_PROPERTY)];
  }
  return atGroup(
    entries.map((entry, index) => ({
      kind: 'mcp' as const,
      name:
        entry.kind === 'connection' && isConnectionName(entry.connection)
          ? entry.connection
          : '',
      path: `with.${MCP_SERVERS_PROPERTY}[${index}]`,
    })),
    MCP_SERVERS_PROPERTY,
    shared
  );
}

/**
 * The tools of a chat or agent step with the `with` block values, as the
 * step form shows them with cli, the built-in CLI of an agent step: the DAG
 * tools, the MCP servers, then the built-in tools of an agent step. A value
 * that the form leaves to the YAML is one row with no name at the box that
 * says so.
 */
export function toolEntries(
  action: AiAction,
  values: Values,
  shared: SharedGroups,
  cli: CliProvider | undefined
): SlotEntry[] {
  return [
    ...dagEntries(action, values, shared.dags),
    ...mcpEntries(action, values, shared.mcp, cli),
    ...(action === 'agent.run'
      ? builtinEntries(values, shared.builtin, cli)
      : []),
  ];
}

/**
 * The skills of a step with the `with` block values. A name that the list
 * repeats, which the loader takes once, keeps its first row.
 */
export function skillEntries(
  values: Values,
  shared: SharedGroups
): SlotEntry[] {
  if (values[SKILLS_PROPERTY] === undefined) return [];
  const names = readStepSkills(values);
  if (names === null) return [yamlOnly('skill', SKILLS_PROPERTY)];
  const seen = new Set<string>();
  const rows = names.flatMap((name, index): SlotEntry[] => {
    if (seen.has(name)) return [];
    seen.add(name);
    return [{ kind: 'skill', name, path: `with.${SKILLS_PROPERTY}[${index}]` }];
  });
  return atGroup(rows, SKILLS_PROPERTY, shared.skills);
}
