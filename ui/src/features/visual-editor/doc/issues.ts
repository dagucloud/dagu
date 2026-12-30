// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  isMap,
  isNode,
  isScalar,
  isSeq,
  Scalar,
  type Document,
  type Node,
} from 'yaml';
import type {
  DagDocModel,
  IssueGroups,
  StepKey,
  StepNameMap,
  StepView,
  TextRange,
  ValidationIssue,
} from '../contracts';
import { parseAllDocumentsAsServer } from './serverYaml';

function position(
  text: string,
  offset: number
): { line: number; column: number } {
  let line = 1;
  let lineStart = 0;
  for (let i = text.indexOf('\n'); i !== -1 && i < offset; ) {
    line++;
    lineStart = i + 1;
    i = text.indexOf('\n', lineStart);
  }
  return { line, column: offset - lineStart + 1 };
}

/**
 * Builds a `TextRange` from UTF-16 offsets. The offsets are clamped to the
 * text, and `to` is never before `from`.
 */
export function rangeFromOffsets(
  text: string,
  from: number,
  to: number
): TextRange {
  const start = Math.min(Math.max(from, 0), text.length);
  const end = Math.min(Math.max(to, start), text.length);
  const a = position(text, start);
  const b = position(text, end);
  return {
    from: start,
    to: end,
    startLine: a.line,
    startColumn: a.column,
    endLine: b.line,
    endColumn: b.column,
  };
}

function modelStepKeys(model: DagDocModel): Set<StepKey> {
  const keys = new Set<StepKey>();
  for (const step of model.steps) keys.add(step.key);
  for (const step of model.handlers) keys.add(step.key);
  return keys;
}

/**
 * Resolves the step key of an issue: `stepPath` when the model has that step
 * or handler, else the key that `names` gives for `stepName`, else null.
 */
function issueStepKey(
  keys: Set<StepKey>,
  issue: ValidationIssue,
  names: StepNameMap
): StepKey | null {
  if (issue.stepPath && keys.has(issue.stepPath)) return issue.stepPath;
  if (issue.stepName !== undefined) {
    const byName = Object.prototype.hasOwnProperty.call(
      names.byName,
      issue.stepName
    )
      ? names.byName[issue.stepName]
      : undefined;
    if (byName !== undefined && keys.has(byName)) return byName;
  }
  return null;
}

/**
 * Groups issues by step key. Issues that match no step of the model go to
 * `dag`. The order of the input is kept inside each group.
 */
export function groupIssues(
  model: DagDocModel,
  issues: ValidationIssue[],
  names: StepNameMap
): IssueGroups {
  const keys = modelStepKeys(model);
  const groups: IssueGroups = { byStep: {}, dag: [] };
  for (const issue of issues) {
    const key = issueStepKey(keys, issue, names);
    if (key === null) {
      groups.dag.push(issue);
    } else {
      (groups.byStep[key] ??= []).push(issue);
    }
  }
  return groups;
}

const EMPTY_COMMAND = /\bstep command is empty\b/;

function hasEmptyCommand(step: StepView): boolean {
  const empty = (value: unknown) =>
    value === null || (typeof value === 'string' && value.trim() === '');
  const { value } = step;
  if (step.kind === 'run') {
    return ['run', 'command', 'script'].some(
      (key) => key in value && empty(value[key])
    );
  }
  const exec = value.exec;
  return (
    typeof exec === 'object' &&
    exec !== null &&
    'command' in exec &&
    empty((exec as Record<string, unknown>).command)
  );
}

/**
 * Gives a step to the 'step command is empty' errors that the server sends
 * without one. The server reports the first error only, so the first step of
 * the text with an empty command is the one. Every other issue is kept.
 */
export function attributeIssues(
  model: DagDocModel,
  issues: ValidationIssue[]
): ValidationIssue[] {
  if (!issues.some((issue) => !issue.stepName && !issue.stepPath)) {
    return issues;
  }
  const step = [...model.steps, ...model.handlers].find(
    (item) => item.explicitName !== undefined && hasEmptyCommand(item)
  );
  if (!step) return issues;
  return issues.map((issue) =>
    issue.severity === 'error' &&
    !issue.stepName &&
    !issue.stepPath &&
    EMPTY_COMMAND.test(issue.message)
      ? {
          ...issue,
          stepName: step.explicitName,
          stepPath: step.key,
          fieldPath: issue.fieldPath ?? `${step.key}.run`,
        }
      : issue
  );
}

function findModelStep(model: DagDocModel, key: StepKey): StepView | null {
  return (
    model.steps.find((s) => s.key === key) ??
    model.handlers.find((s) => s.key === key) ??
    null
  );
}

function trimmedEnd(text: string, from: number, to: number): number {
  let end = to;
  while (end > from && /\s/.test(text.charAt(end - 1))) end--;
  return end;
}

function lineRange(
  text: string,
  line: number,
  column: number
): TextRange | null {
  if (!Number.isInteger(line) || line < 1) return null;
  let start = 0;
  for (let n = 1; n < line; n++) {
    const next = text.indexOf('\n', start);
    if (next === -1) return null;
    start = next + 1;
  }
  // A line break at the very end of the text does not open a line.
  if (start >= text.length && start > 0) return null;
  let end = text.indexOf('\n', start);
  if (end === -1) end = text.length;
  if (end > start && text.charAt(end - 1) === '\r') end--;
  const col = Number.isInteger(column) && column > 1 ? column : 1;
  return rangeFromOffsets(text, Math.min(start + col - 1, end), end);
}

type PathToken = string | number;

// A key that holds a dot, such as a mail address, is written as a quoted
// JSON string in brackets: mail_accounts["ops@example.com"].connection.
function parsePath(path: string): PathToken[] {
  const tokens: PathToken[] = [];
  for (const m of path.matchAll(
    /\[(\d+)\]|\[("(?:[^"\\]|\\.)*")\]|([^.[\]]+)/g
  )) {
    if (m[1] !== undefined) {
      tokens.push(Number(m[1]));
    } else if (m[2] !== undefined) {
      tokens.push(JSON.parse(m[2]) as string);
    } else {
      tokens.push(m[3] as string);
    }
  }
  return tokens;
}

function startsAt(node: unknown, offset: number): node is Node {
  return isNode(node) && node.range != null && node.range[0] === offset;
}

function seqEntryAt(seq: Node, offset: number): Node | null {
  if (!isSeq(seq)) return null;
  for (const item of seq.items) {
    // A group starts where its first entry starts: look inside it first.
    if (isSeq(item)) {
      const inner = seqEntryAt(item, offset);
      if (inner) return inner;
    } else if (startsAt(item, offset)) {
      return item;
    }
  }
  return null;
}

/** Finds the AST node of a model step by the start offset of its range. */
function stepEntry(doc: Document, step: StepView): Node | null {
  const root = doc.contents;
  if (!isMap(root)) return null;
  const container = root.get(step.handler ? 'handler_on' : 'steps', true);
  if (isSeq(container)) return seqEntryAt(container, step.range.from);
  if (!isMap(container)) return null;
  for (const pair of container.items) {
    const byKey =
      startsAt(pair.key, step.range.from) ||
      (step.handler !== undefined &&
        isScalar(pair.key) &&
        pair.key.value === step.handler);
    if (byKey || startsAt(pair.value, step.range.from)) {
      if (isNode(pair.value) && !emptyValue(pair.value)) return pair.value;
      return isNode(pair.key) ? pair.key : null;
    }
  }
  return null;
}

function emptyValue(value: unknown): boolean {
  return (
    !isNode(value) ||
    (isScalar(value) &&
      value.value === null &&
      value.range != null &&
      value.range[0] === value.range[1])
  );
}

/**
 * The deepest node of `tokens` that exists. `exact` is true when the node is
 * the one that the whole path names.
 */
function walk(
  start: Node,
  tokens: PathToken[]
): { node: Node; exact: boolean } {
  let node = start;
  for (const token of tokens) {
    if (isMap(node)) {
      const pair = node.items.find(
        (p) => isScalar(p.key) && String(p.key.value) === String(token)
      );
      if (!pair) return { node, exact: false };
      if (emptyValue(pair.value)) {
        return { node: isNode(pair.key) ? pair.key : node, exact: false };
      }
      node = pair.value as Node;
    } else if (isSeq(node) && typeof token === 'number') {
      const item = node.items[token];
      if (!isNode(item)) return { node, exact: false };
      node = item;
    } else {
      return { node, exact: false };
    }
  }
  return { node, exact: true };
}

/** The first document of the model, parsed as the server parses it. */
function parseFirstDocument(model: DagDocModel): Document | undefined {
  try {
    return parseAllDocumentsAsServer(model.sanitizedText ?? model.text)[0];
  } catch {
    return undefined;
  }
}

function resolveFieldPath(
  model: DagDocModel,
  fieldPath: string,
  doc: Document | undefined = parseFirstDocument(model)
): { node: Node; exact: boolean } | null {
  const tokens = parsePath(fieldPath);
  if (tokens.length === 0) return null;
  if (!doc || !isMap(doc.contents)) return null;

  let start: Node | null = doc.contents;
  let rest = tokens;
  const [first, second] = tokens;
  let key: StepKey | null = null;
  if (first === 'steps' && typeof second === 'number') {
    key = `steps[${second}]`;
  } else if (first === 'handler_on' && typeof second === 'string') {
    key = `handler_on.${second}`;
  }
  if (key !== null) {
    const step = findModelStep(model, key);
    start = step ? stepEntry(doc, step) : null;
    rest = tokens.slice(2);
  } else if (!doc.contents.has(String(first))) {
    return null;
  }
  if (!start?.range) return null;
  return walk(start, rest);
}

function nodeRange(model: DagDocModel, node: Node): TextRange | null {
  if (!node.range) return null;
  const from = node.range[0];
  return rangeFromOffsets(
    model.text,
    from,
    trimmedEnd(model.text, from, node.range[1])
  );
}

function locateFieldPath(
  model: DagDocModel,
  fieldPath: string
): TextRange | null {
  const found = resolveFieldPath(model, fieldPath);
  return found ? nodeRange(model, found.node) : null;
}

/**
 * The scalar that `fieldPath` names, with its value and its range. `block`
 * is true for a `|` or `>` scalar, whose range starts at its header. Returns
 * null when the path does not reach a scalar, for a missing key as well.
 */
export function scalarAtField(
  model: DagDocModel,
  fieldPath: string
): { value: unknown; range: TextRange; block: boolean } | null {
  return scalarIn(model, fieldPath, parseFirstDocument(model));
}

/**
 * The scalars that `fieldPaths` name, as scalarAtField finds each, with the
 * text parsed once for all of them.
 */
export function scalarsAtFields(
  model: DagDocModel,
  fieldPaths: readonly string[]
): Array<{ value: unknown; range: TextRange; block: boolean } | null> {
  const doc = parseFirstDocument(model);
  return fieldPaths.map((fieldPath) => scalarIn(model, fieldPath, doc));
}

function scalarIn(
  model: DagDocModel,
  fieldPath: string,
  doc: Document | undefined
): { value: unknown; range: TextRange; block: boolean } | null {
  const found = resolveFieldPath(model, fieldPath, doc);
  if (!found?.exact || !isScalar(found.node)) return null;
  const range = nodeRange(model, found.node);
  const { type } = found.node;
  const block = type === Scalar.BLOCK_LITERAL || type === Scalar.BLOCK_FOLDED;
  return range ? { value: found.node.value, range, block } : null;
}

/** A text scalar that holds a command of a step. */
export interface CommandScalar {
  /** The keys and indexes from the entry of the step to the scalar. */
  path: Array<string | number>;
  value: string;
  type: Scalar['type'];
  /** Offsets of the scalar in the text; a block scalar starts at its header. */
  from: number;
  to: number;
}

/**
 * The text scalars that hold the commands of the step at `stepKey`: the step
 * in its short form, or its `run`, `command`, or `script`, and each entry of
 * a list of them. `doc` is a parse of the text of the model, or of a text
 * that differs from it only after the start of the step.
 */
export function commandScalars(
  model: DagDocModel,
  stepKey: StepKey,
  doc: Document | undefined = parseFirstDocument(model)
): CommandScalar[] {
  const step = findModelStep(model, stepKey);
  const entry = doc && step ? stepEntry(doc, step) : null;
  const found: CommandScalar[] = [];
  const add = (node: unknown, path: Array<string | number>) => {
    if (isScalar(node) && typeof node.value === 'string' && node.range) {
      const [from, to] = node.range;
      found.push({ path, value: node.value, type: node.type, from, to });
    }
  };
  if (isMap(entry)) {
    for (const key of ['run', 'command', 'script']) {
      const value = entry.get(key, true);
      if (isSeq(value)) value.items.forEach((item, i) => add(item, [key, i]));
      else add(value, [key]);
    }
  } else {
    add(entry, []);
  }
  return found;
}

const POSITION_PREFIX = /^\[\d+:\d+\]\s*/;

/**
 * The message that an editor marker shows for an issue: the message without
 * its "[line:column]" prefix.
 */
export function issueMarkerMessage(message: string): string {
  return message.replace(POSITION_PREFIX, '') || message;
}

/**
 * Finds the text range of an issue. It uses, in this order: the line and
 * column of the issue, the node of its `fieldPath` (the deepest node that
 * exists), and the range of its step. Returns null when none applies.
 */
export function locateIssue(
  model: DagDocModel,
  issue: ValidationIssue,
  names: StepNameMap
): TextRange | null {
  if (issue.line !== undefined) {
    const range = lineRange(model.text, issue.line, issue.column ?? 1);
    if (range) return range;
  }
  if (issue.fieldPath) {
    const range = locateFieldPath(model, issue.fieldPath);
    if (range) return range;
  }
  const key = issueStepKey(modelStepKeys(model), issue, names);
  return key === null ? null : (findModelStep(model, key)?.range ?? null);
}
