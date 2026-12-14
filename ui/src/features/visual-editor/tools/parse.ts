// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { isAlias, isMap, isScalar } from 'yaml';
import { parseAllDocumentsAsServer } from '../doc';
import { isRecord } from '../record';
import { trimPattern } from './builtin';

/** The key of a step's `with` that lists its DAG tools (Spec 090). */
export const DAGS_KEY = 'dags';
/** The key of a step's `with` whose deprecated list form names DAG tools. */
export const TOOLS_KEY = 'tools';

const BUILTIN_KEY = 'builtin';
const NAME_KEY = 'name';
const PARAMS_KEY = 'params';

/**
 * A DAG tool of a step: an entry with the name of its DAG and the
 * `params` it sets, or an item that the editor leaves to the YAML, such
 * as an entry with no name or with an unknown key.
 */
export type DagToolEntry =
  | {
      kind: 'dag';
      /** The field path of the entry, relative to the step. */
      path: string;
      name: string;
      params?: Record<string, unknown>;
    }
  | { kind: 'other'; path: string };

/** The DAG tools of a step. */
export interface DagTools {
  /** Whether `tools` is the deprecated list form, a list of DAG names. */
  listForm: boolean;
  /**
   * The items of the list form, then the entries of `dags`: the order of
   * `dags` after the list form is rewritten.
   */
  entries: DagToolEntry[];
}

function readEntry(raw: unknown, path: string): DagToolEntry {
  if (!isRecord(raw)) return { kind: 'other', path };
  const name = raw[NAME_KEY];
  const params = raw[PARAMS_KEY];
  if (
    typeof name !== 'string' ||
    Object.keys(raw).some((key) => key !== NAME_KEY && key !== PARAMS_KEY) ||
    (params !== undefined && !isRecord(params))
  ) {
    return { kind: 'other', path };
  }
  return params === undefined
    ? { kind: 'dag', path, name }
    : { kind: 'dag', path, name, params };
}

function readListItem(raw: unknown, path: string): DagToolEntry {
  return typeof raw === 'string'
    ? { kind: 'dag', path, name: raw }
    : { kind: 'other', path };
}

/**
 * The DAG tools of a step with the `with` block value: the entries of
 * `dags` and the items of the list form of `tools`. Null when `dags` is
 * not a list, which only the YAML editor edits.
 */
export function readDagTools(value: unknown): DagTools | null {
  const block = isRecord(value) ? value : {};
  const dags = block[DAGS_KEY];
  const tools = block[TOOLS_KEY];
  if (dags !== undefined && dags !== null && !Array.isArray(dags)) {
    return null;
  }
  return {
    listForm: Array.isArray(tools),
    entries: [
      ...(Array.isArray(tools)
        ? tools.map((raw, index) =>
            readListItem(raw, `with.${TOOLS_KEY}[${index}]`)
          )
        : []),
      ...(Array.isArray(dags) ? dags : []).map((raw, index) =>
        readEntry(raw, `with.${DAGS_KEY}[${index}]`)
      ),
    ],
  };
}

/**
 * The built-in tools that a step with the `with` block value selects: each
 * key of `tools.builtin` whose value is not false, in the order of the
 * YAML. Empty when `tools` is absent or the list form; null when `tools`
 * or `builtin` is a value that only the YAML editor edits.
 */
export function readBuiltinTools(value: unknown): string[] | null {
  const tools = isRecord(value) ? value[TOOLS_KEY] : undefined;
  if (tools === undefined || Array.isArray(tools)) return [];
  if (!isRecord(tools)) return null;
  const builtin = tools[BUILTIN_KEY];
  if (builtin === undefined) return [];
  if (!isRecord(builtin)) return null;
  return Object.keys(builtin).filter(
    (name) => builtin[name] !== false && builtin[name] !== null
  );
}

/**
 * The tool name that the loader gives an entry named name (Spec 090 Tool
 * names): the name without the space around it, with each character
 * outside [A-Za-z0-9_-] as an underscore.
 */
export function dagToolName(name: string): string {
  return trimPattern(name).replace(/[^A-Za-z0-9_-]/gu, '_');
}

/**
 * The names of the DAGs of the other documents of a DAG file, which a
 * step names before a DAG of the DAGs directory with the same name.
 */
export function localDagNames(text: string): string[] {
  return parseAllDocumentsAsServer(text)
    .slice(1)
    .flatMap((doc) => {
      const found: unknown = isMap(doc.contents)
        ? doc.contents.get('name', true)
        : undefined;
      // The loader reads a name that an alias gives.
      const node = isAlias(found) ? found.resolve(doc) : found;
      const name: unknown = isScalar(node) ? node.value : undefined;
      return typeof name === 'string' ? [trimPattern(name)] : [];
    });
}
