// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

export type ReferenceTokenKind =
  | 'canonical'
  | 'legacy'
  | 'variable'
  | 'unsupported';
export type ReferenceNamespace =
  | 'params'
  | 'consts'
  | 'dates'
  | 'node'
  | 'env'
  | 'steps'
  | 'context'
  | 'foreach'
  | 'inputs'
  | 'outputs';

/** A "${...}" token in a text, with its range. */
export interface ReferenceToken {
  from: number; // UTF-16 index of '$' (inclusive)
  to: number; // index just after '}' (exclusive)
  text: string; // the whole "${...}"
  path: string; // the text between "${" and "}"
  kind: ReferenceTokenKind;
  namespace?: ReferenceNamespace; // set for canonical tokens only
}

const NAME = /^[A-Za-z][A-Za-z0-9_]*$/;
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
// A field of a foreach item is a data key, such as a workbook header: a
// letter of any script or '_', then letters, marks, digits or '_'.
const ITEM_FIELD = /^[\p{L}_][\p{L}\p{M}\p{Nd}_]*$/u;
// The name of a step output, then the part of it that a reference reads:
// fields such as ".tag" and list entries such as "[0]" (Spec 007).
const STEP_OUTPUT_PATH =
  /^([A-Za-z_][A-Za-z0-9_]*)((?:\.[A-Za-z_][A-Za-z0-9_]*|\[[0-9]+\])*)$/;
// Text after "${" that reads or starts to type a part of a step output.
const STEP_OUTPUT_PART = /^steps\.[^.]*\.outputs\.[^.[]*[.[]/;
const RESERVED = new Set<string>([
  'params',
  'consts',
  'dates',
  'node',
  'env',
  'steps',
  'context',
  'foreach',
  'inputs',
  'outputs',
]);

const unsupported = { kind: 'unsupported' as const };

/** Kind and namespace of the text between "${" and "}". */
export function classifyReferencePath(path: string): {
  kind: ReferenceTokenKind;
  namespace?: ReferenceNamespace;
} {
  if (ENV_NAME.test(path)) return { kind: 'variable' };
  const [head = '', ...rest] = path.split('.');
  if (RESERVED.has(head)) {
    const namespace = head as ReferenceNamespace;
    return isCanonicalPath(namespace, rest)
      ? { kind: 'canonical', namespace }
      : unsupported;
  }
  return isLegacyPath(head, rest) ? { kind: 'legacy' } : unsupported;
}

// `rest` is the path after the namespace.
function isCanonicalPath(
  namespace: ReferenceNamespace,
  rest: string[]
): boolean {
  const [a = '', b = ''] = rest;
  switch (namespace) {
    case 'params':
    case 'consts':
    case 'dates':
    case 'inputs':
    case 'outputs':
      return rest.length === 1 && NAME.test(a);
    case 'env':
      return rest.length === 1 && ENV_NAME.test(a);
    case 'steps':
      return (
        rest.length >= 3 &&
        NAME.test(a) &&
        b === 'outputs' &&
        STEP_OUTPUT_PATH.test(rest.slice(2).join('.'))
      );
    case 'context':
      return rest.length === 2 && NAME.test(a) && NAME.test(b);
    case 'node':
      return isNodePath(rest.join('.'));
    case 'foreach':
      return (
        (rest.length === 1 && NAME.test(a)) ||
        (rest.length === 2 && NAME.test(a) && ITEM_FIELD.test(b))
      );
  }
}

const NODE_FIELDS = new Set([
  'name',
  'host',
  'port',
  'user',
  'description',
  'labels',
]);
const NODE_LABEL_KEY = /^[a-zA-Z0-9][a-zA-Z0-9_-]*$/;
const QUOTED_NODE_LABEL_KEY = /^"[a-zA-Z0-9][a-zA-Z0-9_.-]*"$/;

// "node.<field>", "node.labels.<key>", or "node.labels."<key>"" (Spec 089).
function isNodePath(field: string): boolean {
  if (NODE_FIELDS.has(field)) return true;
  if (!field.startsWith('labels.')) return false;
  const key = field.slice('labels.'.length);
  return NODE_LABEL_KEY.test(key) || QUOTED_NODE_LABEL_KEY.test(key);
}

// Older dotted forms: "<id>.stdout", "<id>.outputs.<name>" and "<VAR>.<json.path>".
// All of them are an env-style first segment and non-empty segments after it.
function isLegacyPath(head: string, rest: string[]): boolean {
  return (
    ENV_NAME.test(head) &&
    rest.length > 0 &&
    rest.every((part) => /^[^\s.{}$]+$/.test(part))
  );
}

/**
 * The step ID and output name of a canonical `steps` path, and the part of the
 * output that it reads, such as "", ".tag" or "[0]".
 */
export function stepOutputOf(path: string): {
  id: string;
  output: string;
  part: string;
} {
  const [, id = '', , ...rest] = path.split('.');
  const [, output = '', part = ''] =
    STEP_OUTPUT_PATH.exec(rest.join('.')) ?? [];
  return { id, output, part };
}

/** True when the '$' at dollarIndex follows an odd run of backslashes. */
export function isEscapedDollar(text: string, dollarIndex: number): boolean {
  let run = 0;
  for (let j = dollarIndex - 1; j >= 0 && text[j] === '\\'; j--) run++;
  return run % 2 === 1;
}

/**
 * Find all unescaped "${...}" tokens in order. A token ends at the first '}'.
 * Its content has no '{', no '}' and no line break. A "${" without a valid end is skipped.
 * An escaped token (odd backslash run before '$') is skipped.
 */
export function findReferenceTokens(text: string): ReferenceToken[] {
  const tokens: ReferenceToken[] = [];
  let i = text.indexOf('${');
  while (i !== -1) {
    const end = isEscapedDollar(text, i) ? -1 : tokenEnd(text, i + 2);
    if (end === -1) {
      i = text.indexOf('${', i + 1);
      continue;
    }
    const path = text.slice(i + 2, end);
    tokens.push({
      from: i,
      to: end + 1,
      text: text.slice(i, end + 1),
      path,
      ...classifyReferencePath(path),
    });
    i = text.indexOf('${', end + 1);
  }
  return tokens;
}

// Index of the '}' that closes a token whose content starts at `start`, or -1.
function tokenEnd(text: string, start: number): number {
  for (let j = start; j < text.length; j++) {
    const c = text[j];
    if (c === '}') return j;
    if (c === '{' || c === '\n' || c === '\r') return -1;
  }
  return -1;
}

/**
 * The unescaped "${" that the caret is inside, or a lone '$' just before the caret.
 * The "${" can have its '}' after the caret.
 * from = index of '$'; query = text between "${" (or "$") and the caret. null otherwise.
 * A pick replaces the whole reference, so a reference that reads a part of a
 * step output, or whose part the author is typing, is not open.
 */
export function findOpenReference(
  text: string,
  caret: number
): { from: number; query: string } | null {
  if (caret < 1 || caret > text.length) return null;
  const lineStart = text.lastIndexOf('\n', caret - 1) + 1;
  const open = caret >= 2 ? text.lastIndexOf('${', caret - 2) : -1;
  if (open >= lineStart) {
    const query = text.slice(open + 2, caret);
    const end = tokenEnd(text, open + 2);
    const path = end === -1 ? query : text.slice(open + 2, end);
    if (
      !isEscapedDollar(text, open) &&
      /^[\p{L}\p{M}\p{Nd}_.]*$/u.test(query) &&
      !STEP_OUTPUT_PART.test(path)
    ) {
      return { from: open, query };
    }
  }
  const lone = caret - 1;
  if (text[lone] === '$' && lone >= lineStart && !isEscapedDollar(text, lone)) {
    return { from: lone, query: '' };
  }
  return null;
}

/** Replace text[from, to) with token. caret = from + token.length. */
export function insertReference(
  text: string,
  from: number,
  to: number,
  token: string
): { text: string; caret: number } {
  return {
    text: text.slice(0, from) + token + text.slice(to),
    caret: from + token.length,
  };
}

/** The token that contains the offset (from <= offset < to), or null. */
export function referenceTokenAt(
  text: string,
  offset: number
): ReferenceToken | null {
  return (
    findReferenceTokens(text).find((t) => t.from <= offset && offset < t.to) ??
    null
  );
}
