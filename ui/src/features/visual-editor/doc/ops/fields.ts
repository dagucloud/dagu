// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Document as YamlDocument,
  Scalar,
  YAMLMap,
  YAMLSeq,
  isAlias,
  isMap,
  isNode,
  isPair,
  isScalar,
  isSeq,
  visit,
} from 'yaml';
import type { Document, Node } from 'yaml';
import type {
  ApplyEditOptions,
  DagEditOp,
  EditErrorCode,
  EditResult,
  StepKey,
} from '../../contracts';
import { validateStepId, validateStepName } from '../names';
import { editDocument } from '../patch';
import type { MutateOutcome } from '../patch';
import { parseDocumentAsServer } from '../serverYaml';
import { explicitNameOf, findStep, idOf, indexSteps } from '../stepIndex';
import type { IndexedStep } from '../stepIndex';
import { mentionsStep, rewriteStepReferences } from './references';

/** A failure that an operation reports with an error code. */
class OpError extends Error {
  constructor(
    readonly code: EditErrorCode,
    message: string
  ) {
    super(message);
  }
}

/** Runs `mutate` and turns an `OpError` into a failure outcome. */
function guarded(mutate: (doc: Document) => MutateOutcome) {
  return (doc: Document): MutateOutcome => {
    try {
      return mutate(doc);
    } catch (error) {
      if (error instanceof OpError) {
        return { ok: false, code: error.code, message: error.message };
      }
      throw error;
    }
  };
}

function requireStep(doc: Document, key: StepKey): IndexedStep {
  const step = findStep(doc, key);
  if (!step) throw new OpError('unknownStep', `No step has the key "${key}".`);
  return step;
}

function plainStringMessage(key: StepKey): string {
  return `Step "${key}" is a plain string. Use convertStepsToExplicitForm first.`;
}

/** Puts `node` in the place of the entry of the step. */
function replaceEntry(step: IndexedStep, node: Node): void {
  const loc = step.loc;
  switch (loc.form) {
    case 'block':
    case 'shorthand':
      loc.seq.items[loc.seqIndex] = node;
      break;
    case 'parallelGroup':
      loc.group.items[loc.groupIndex] = node;
      break;
    case 'mapEntry':
    case 'handler':
      loc.pair.value = node;
      break;
  }
}

/**
 * Returns the mapping of the step entry. An empty entry gets a new mapping
 * when `create` is true; else null is returned. A plain string entry fails.
 */
function entryMap(step: IndexedStep, create: boolean): YAMLMap | null {
  if (isMap(step.node)) return step.node;
  if (step.node === null) {
    if (!create) return null;
    const map = new YAMLMap();
    replaceEntry(step, map);
    return map;
  }
  throw new OpError('unsupportedForm', plainStringMessage(step.key));
}

/**
 * Whether the server reads text written plain as a number, as `toNumber`
 * of its YAML reader (goccy/go-yaml) decides: `0b10`, `1_000`, `0777`, and
 * `0X1.8p1` are numbers there. Its other plain scalars match those of YAML
 * 1.2, which the YAML library quotes itself.
 */
function readsAsNumber(text: string): boolean {
  if (text === '' || text.startsWith('_')) return false;
  const dots = text.split('.').length - 1;
  if (dots > 1) return false;
  const digits = text.replace(/^\+/, '').replace(/^-/, '').replace(/_/g, '');
  if (digits.startsWith('0x')) return /^0x[0-9a-fA-F]+$/.test(digits);
  if (digits.startsWith('0o')) return /^0o[0-7]+$/.test(digits);
  if (digits.startsWith('0b')) return /^0b[01]+$/.test(digits);
  if (digits.startsWith('0') && digits.length > 1 && dots === 0) {
    return /^[0-7]+$/.test(digits);
  }
  if (dots === 1) {
    // strconv.ParseFloat, with its hexadecimal form.
    return (
      /^(?:[0-9]+\.[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$/.test(digits) ||
      /^0[xX](?:[0-9a-fA-F]+\.[0-9a-fA-F]*|\.[0-9a-fA-F]+)[pP][+-]?[0-9]+$/.test(
        digits
      )
    );
  }
  return /^[0-9]+$/.test(digits);
}

/** Quotes a plain string scalar that the server would read as a number. */
function keepString(node: Scalar): void {
  if (
    typeof node.value === 'string' &&
    (node.type === undefined || node.type === Scalar.PLAIN) &&
    readsAsNumber(node.value)
  ) {
    node.type = Scalar.QUOTE_DOUBLE;
  }
}

/**
 * Sets the text of a scalar and keeps its quote or block style, unless the
 * server would read the plain text as a number. A scalar that held a
 * number or a boolean loses its number format and its tag.
 */
function setScalarString(node: Scalar, value: string): void {
  if (node.value === value) return;
  if (typeof node.value !== 'string') {
    delete node.tag;
    delete node.type;
    delete node.format;
    delete node.minFractionDigits;
  }
  node.value = value;
  keepString(node);
}

function stringScalar(node: unknown): Scalar<string> | null {
  return isScalar(node) && typeof node.value === 'string'
    ? (node as Scalar<string>)
    : null;
}

type Container = YAMLMap | YAMLSeq;

function childOf(container: Container, key: string | number): unknown {
  if (isMap(container)) {
    if (typeof key !== 'string') {
      throw new OpError(
        'invalidYaml',
        `Cannot use the index ${key} in a mapping.`
      );
    }
    return container.get(key, true);
  }
  if (typeof key !== 'number' || !Number.isInteger(key) || key < 0) {
    throw new OpError('invalidYaml', `Cannot use the key "${key}" in a list.`);
  }
  return container.items[key];
}

function putChild(
  container: Container,
  key: string | number,
  node: Node
): void {
  if (isMap(container)) {
    container.set(key as string, node);
    return;
  }
  const index = key as number;
  if (index > container.items.length) {
    throw new OpError(
      'invalidYaml',
      `The list index ${index} is out of range.`
    );
  }
  container.items[index] = node;
}

function copyLeadingTrivia(from: unknown, to: Node): void {
  if (!isNode(from)) return;
  if (from.commentBefore !== undefined && to.commentBefore === undefined) {
    to.commentBefore = from.commentBefore;
  }
  if (from.spaceBefore && !to.spaceBefore) to.spaceBefore = true;
}

function isNullScalar(node: unknown): boolean {
  return (
    node === undefined ||
    node === null ||
    (isScalar(node) && node.value === null)
  );
}

function sharesNode(node: unknown): boolean {
  return isAlias(node) || (isNode(node) && node.anchor !== undefined);
}

/**
 * Whether item is a YAML merge key, `<<: *base`: a plain `<<`, not a
 * quoted property name.
 */
function isMergePair(item: unknown): boolean {
  return (
    isPair(item) &&
    isScalar(item.key) &&
    (item.key.type === undefined || item.key.type === Scalar.PLAIN) &&
    (item.key.value === '<<' || item.key.source === '<<')
  );
}

/** Whether node, or a node under it, is an alias, has an anchor or is a merge key. */
function holdsSharedNode(node: unknown): boolean {
  if (!isNode(node)) return false;
  let shared = false;
  visit(node, (_, item) => {
    if (sharesNode(item) || isMergePair(item)) {
      shared = true;
      return visit.BREAK;
    }
  });
  return shared;
}

/**
 * Whether the field at path of the step with key, the step, or a node
 * between them or under the field is an alias or has an anchor, the key
 * of the field or of a node over it has an anchor, or a merge key can
 * give the field or a node over it: an edit of the field would also
 * change the places that share the node, override what the merge gives,
 * or fail.
 */
export function stepFieldShared(
  text: string,
  key: StepKey,
  path: (string | number)[]
): boolean {
  return fieldShared(parseDocumentAsServer(text), key, path);
}

function fieldShared(
  doc: Document,
  key: StepKey,
  path: (string | number)[]
): boolean {
  return pathShared(doc, findStep(doc, key)?.node, path);
}

/**
 * Whether the field at path of the DAG of document 0 is shared, as
 * `stepFieldShared` tells of a field of a step.
 */
export function dagFieldShared(
  text: string,
  path: (string | number)[]
): boolean {
  const doc = parseDocumentAsServer(text);
  return pathShared(doc, doc.contents, path);
}

/**
 * Whether the field at path under start is shared, as `stepFieldShared`
 * tells of a field of a step.
 */
export function pathShared(
  doc: Document,
  start: unknown,
  path: (string | number)[]
): boolean {
  let node = start;
  for (const part of path) {
    if (sharesNode(node)) return true;
    if (isMap(node)) {
      const pair = node.items.find(
        (item) => keyText(item.key) === String(part)
      );
      if (pair ? sharesNode(pair.key) : mergeGivesKey(doc, node, part)) {
        return true;
      }
    }
    node = isMap(node) || isSeq(node) ? node.get(part, true) : undefined;
  }
  return holdsSharedNode(node);
}

/**
 * `stepFieldShared` and `stepFieldMerged` of each field at paths of the
 * step with key, from one read of text.
 */
export function stepFieldsInYaml(
  text: string,
  key: StepKey,
  paths: (string | number)[][]
): { shared: boolean; merged: boolean }[] {
  const doc = parseDocumentAsServer(text);
  return paths.map((path) => ({
    shared: fieldShared(doc, key, path),
    merged: fieldMerged(doc, key, path),
  }));
}

/**
 * The plain value of the step with key with its merge keys applied, as the
 * loader reads it, or null when the YAML gives no map, such as for a map
 * that merges itself.
 */
export function stepValueMerged(
  text: string,
  key: StepKey
): Record<string, unknown> | null {
  const doc = parseDocumentAsServer(text, { merge: true });
  const step = findStep(doc, key);
  // An alias entry reads like the node it refers to.
  const node = step?.target ?? step?.node;
  if (!node) return null;
  return mapValue(doc, node);
}

/**
 * `stepValueMerged` of each step and handler of document 0 that gives a
 * map, by key, from one read of text.
 */
export function stepValuesMerged(
  text: string
): Map<StepKey, Record<string, unknown>> {
  const doc = parseDocumentAsServer(text, { merge: true });
  const { steps, handlers } = indexSteps(doc);
  const values = new Map<StepKey, Record<string, unknown>>();
  for (const step of [...steps, ...handlers]) {
    const node = step.target ?? step.node;
    const value = node ? mapValue(doc, node) : null;
    if (value) values.set(step.key, value);
  }
  return values;
}

/**
 * The plain value of the DAG of document 0 with its merge keys applied, as
 * the loader reads it, or null when the YAML gives no map.
 */
export function dagValueMerged(text: string): Record<string, unknown> | null {
  const doc = parseDocumentAsServer(text, { merge: true });
  return isNode(doc.contents) ? mapValue(doc, doc.contents) : null;
}

function mapValue(doc: Document, node: Node): Record<string, unknown> | null {
  try {
    const value: unknown = node.toJS(doc);
    return value !== null && typeof value === 'object' && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : null;
  } catch {
    // A recursive merge has no value.
    return null;
  }
}

/** Whether a merge key of map can give key. */
function mergeGivesKey(
  doc: Document,
  map: YAMLMap,
  key: string | number
): boolean {
  return map.items.some(
    (item) => isMergePair(item) && mergeGives(doc, item.value, key)
  );
}

/**
 * Whether a merge key of the map that holds the field at path of the step
 * also gives the field: removing the field would bring the merged value
 * back.
 */
export function stepFieldMerged(
  text: string,
  key: StepKey,
  path: (string | number)[]
): boolean {
  return fieldMerged(parseDocumentAsServer(text), key, path);
}

function fieldMerged(
  doc: Document,
  key: StepKey,
  path: (string | number)[]
): boolean {
  const entry = findStep(doc, key)?.node;
  const last = path[path.length - 1];
  if (!isMap(entry) || last === undefined) return false;
  const holder =
    path.length === 1 ? entry : entry.getIn(path.slice(0, -1), true);
  return isMap(holder) && mergeGivesKey(doc, holder, last);
}

/**
 * Whether the value of a merge key can give key: a source that is not a
 * map, that merges a map itself, or that has an alias as a key counts as
 * one that can.
 */
function mergeGives(
  doc: Document,
  value: unknown,
  key: string | number
): boolean {
  const sources = isSeq(value) ? value.items : [value];
  return sources.some((source) => {
    const map = isAlias(source) ? source.resolve(doc) : source;
    return (
      !isMap(map) ||
      map.has(key) ||
      map.items.some((item) => isMergePair(item) || isAlias(item.key))
    );
  });
}

/**
 * Sets (or, with an undefined value, removes) one field of a step entry.
 * Missing maps on the path are created and new keys go last. A string that
 * replaces a string keeps the quote or block style of the old scalar. A
 * removal also removes the maps that it leaves empty, up to the step entry
 * or a list item, which stays as `{}`.
 */
export function opSetStepField(
  text: string,
  op: Extract<DagEditOp, { kind: 'setStepField' }>,
  // Kept for the common op signature.
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  _options: ApplyEditOptions = {}
): EditResult {
  return editDocument(
    text,
    guarded((doc) => setField(doc, op.step, op.path, op.value))
  );
}

/**
 * Sets or removes several fields of a step entry, as `opSetStepField` does
 * each, in one edit: a field that fails leaves the text as it was. A
 * removed field that the step lacks is skipped.
 */
export function opSetStepFields(
  text: string,
  op: Extract<DagEditOp, { kind: 'setStepFields' }>
): EditResult {
  return editDocument(
    text,
    guarded((doc) => setFields(doc, op.step, op.fields))
  );
}

/**
 * Sets the fields of a step in order. A removed field that the step lacks
 * is skipped.
 */
function setFields(
  doc: Document,
  stepKey: StepKey,
  fields: { path: (string | number)[]; value: unknown }[]
): MutateOutcome {
  for (const { path, value } of fields) {
    const outcome = setField(doc, stepKey, path, value);
    if (outcome && !outcome.ok && outcome.code !== 'noop') {
      return outcome;
    }
  }
  return;
}

/**
 * Sets one field of a step entry, as `opSetStepField` does, to the node
 * that `op.yaml` holds, with the comments of its text. A text with an
 * anchor or an alias is refused: it would tie the field to other YAML.
 */
export function opSetStepFieldYaml(
  text: string,
  op: Extract<DagEditOp, { kind: 'setStepFieldYaml' }>
): EditResult {
  const parsed = parseDocumentAsServer(op.yaml, { intAsBigInt: true });
  const error = parsed.errors[0];
  if (error) {
    const first = error.message.split('\n')[0] ?? error.message;
    return { ok: false, code: 'invalidYaml', message: first.replace(/:$/, '') };
  }
  const node = parsed.contents;
  if (isNode(node)) {
    let shared = sharesNode(node);
    visit(node, (_, item) => {
      if (sharesNode(item)) {
        shared = true;
        return visit.BREAK;
      }
    });
    if (shared) {
      return {
        ok: false,
        code: 'invalidYaml',
        message: 'The YAML of a field cannot hold anchors or aliases.',
      };
    }
    // The comments above and below the value belong to the document.
    node.commentBefore = joinComments(parsed.commentBefore, node.commentBefore);
    node.comment = joinComments(node.comment, parsed.comment);
  }
  return editDocument(
    text,
    guarded((doc) => setField(doc, op.step, op.path, node ?? undefined))
  );
}

function joinComments(
  first: string | null | undefined,
  second: string | null | undefined
): string | undefined {
  const parts = [first, second].filter((part): part is string => Boolean(part));
  return parts.length > 0 ? parts.join('\n') : undefined;
}

/**
 * The YAML text of the field at path of the step with key, with its
 * comments, or undefined when the step lacks the field.
 */
export function stepFieldYaml(
  text: string,
  key: StepKey,
  path: (string | number)[]
): string | undefined {
  const doc = parseDocumentAsServer(text, { intAsBigInt: true });
  const entry = findStep(doc, key)?.node;
  const node = isMap(entry) ? entry.getIn(path, true) : undefined;
  if (!isNode(node)) return undefined;
  return String(new YamlDocument(node.clone())).trimEnd();
}

/**
 * Rewrites the list form of `with.tools` of a step to entries of
 * `with.dags`, then sets the fields of the op. The key `dags` takes the
 * place and the comments of `tools`, or the names go in front of the
 * entries of a `dags` list, which takes the comments of `tools`. An item
 * that is not a string stays as it is, for the validation to report.
 */
export function opConvertToolsListForm(
  text: string,
  op: Extract<DagEditOp, { kind: 'convertToolsListForm' }>
): EditResult {
  return editDocument(
    text,
    guarded((doc) => {
      convertToolsList(doc, requireStep(doc, op.step));
      return setFields(doc, op.step, op.fields);
    })
  );
}

function convertToolsList(doc: Document, step: IndexedStep): void {
  const withMap = entryMap(step, false)?.get('with', true);
  const pairOf = (name: string) =>
    isMap(withMap)
      ? withMap.items.find((item) => keyText(item.key) === name)
      : undefined;
  const pair = pairOf('tools');
  const list = pair?.value;
  if (!isMap(withMap) || !pair || !isSeq(list)) {
    throw new OpError('invalidYaml', 'The step has no list form of tools.');
  }
  // An alias of the key would read the new name, or none.
  if (isNode(pair.key) && pair.key.anchor) {
    throw new OpError('anchoredKey', 'The key "tools" has an anchor.');
  }
  const dagsPair = pairOf('dags');
  const dags = dagsPair?.value;
  if (!isNullScalar(dags) && !isSeq(dags)) {
    throw new OpError('invalidYaml', 'The dags of the step are not a list.');
  }
  // Another step or another key would change too, or a merged value would
  // come back.
  const merged =
    mergeGivesKey(doc, withMap, 'tools') || mergeGivesKey(doc, withMap, 'dags');
  if (
    sharesNode(step.node) ||
    sharesNode(withMap) ||
    merged ||
    holdsSharedNode(list) ||
    holdsSharedNode(dags)
  ) {
    throw new OpError(
      'invalidYaml',
      'The tools of the step share YAML through an anchor, alias or merge key.'
    );
  }
  const entries = list.items.map((item) => {
    if (!isScalar(item) || typeof item.value !== 'string') return item;
    const entry = new YAMLMap();
    // The comment above an item belongs to its entry.
    entry.commentBefore = item.commentBefore;
    entry.spaceBefore = item.spaceBefore;
    item.commentBefore = undefined;
    item.spaceBefore = undefined;
    entry.items.push(doc.createPair('name', item));
    return entry;
  });
  if (dagsPair) {
    // The entries join the list of `dags`, which keeps its comments and
    // takes those of `tools`.
    const seq = isSeq(dags) ? dags : new YAMLSeq();
    const key = isNode(pair.key) ? pair.key : undefined;
    // The trivia of a null value that the list replaces.
    const empty = isScalar(dags) ? dags : undefined;
    seq.commentBefore = [
      key?.commentBefore,
      list.commentBefore,
      empty?.commentBefore,
      empty?.comment,
    ].reduce(joinComments, seq.commentBefore ?? undefined);
    seq.comment = joinComments(seq.comment, list.comment);
    seq.items.unshift(...entries);
    dagsPair.value = seq;
    withMap.items.splice(withMap.items.indexOf(pair), 1);
    return;
  }
  const seq = new YAMLSeq();
  seq.commentBefore = list.commentBefore;
  seq.comment = list.comment;
  seq.items.push(...entries);
  if (isScalar(pair.key)) setScalarString(pair.key, 'dags');
  else pair.key = new Scalar('dags');
  pair.value = seq;
}

function setField(
  doc: Document,
  stepKey: StepKey,
  path: (string | number)[],
  value: unknown
): MutateOutcome {
  const step = requireStep(doc, stepKey);
  const last = path[path.length - 1];
  if (last === undefined) {
    throw new OpError('unsupportedForm', 'The field path is empty.');
  }
  const removing = value === undefined;
  const root = entryMap(step, !removing);
  if (!root)
    return { ok: false, code: 'noop', message: 'The field is absent.' };

  const trail: Container[] = [root];
  let container: Container = root;
  for (let i = 0; i < path.length - 1; i++) {
    const key = path[i] as string | number;
    const child = childOf(container, key);
    if (isMap(child) || isSeq(child)) {
      container = child;
    } else if (isAlias(child)) {
      throw new OpError(
        'invalidYaml',
        `The path crosses an alias at "${key}".`
      );
    } else if (isNullScalar(child)) {
      if (removing) {
        return { ok: false, code: 'noop', message: 'The field is absent.' };
      }
      const next = path[i + 1];
      const created: Container =
        typeof next === 'number' ? new YAMLSeq() : new YAMLMap();
      putChild(container, key, created);
      container = created;
    } else {
      throw new OpError(
        'invalidYaml',
        `Cannot reach "${path.join('.')}": "${key}" is a scalar.`
      );
    }
    trail.push(container);
  }

  if (removing) {
    const deleted = isMap(container)
      ? container.delete(last as string)
      : container.delete(last as number);
    if (!deleted)
      return { ok: false, code: 'noop', message: 'The field is absent.' };
    // Remove maps that the removal left empty. The step entry stays, and
    // so does a list item: removing it would shift the items after it.
    for (let i = trail.length - 1; i > 0; i--) {
      const parent = trail[i - 1] as Container;
      const current = trail[i] as Container;
      if (!isMap(current) || current.items.length > 0 || !isMap(parent)) {
        break;
      }
      parent.delete(path[i - 1] as string);
    }
    return;
  }

  writeValue(doc, container, last, value);
}

/**
 * Sets a value; a string that replaces a string keeps its style, and a
 * list that replaces a list with entries keeps its style and the node of
 * each scalar entry that stays, with its comments. Each string of the
 * value stays a string for the server.
 */
function writeValue(
  doc: Document,
  container: Container,
  key: string | number,
  value: unknown
): void {
  const existing = childOf(container, key);
  const text = stringScalar(existing);
  if (typeof value === 'string' && text) {
    setScalarString(text, value);
    return;
  }
  // An empty list, written `[]`, has no style for its entries to keep.
  if (isSeq(existing) && existing.items.length > 0 && Array.isArray(value)) {
    setListItems(doc, existing, value);
    return;
  }
  const node = newNode(doc, value);
  copyLeadingTrivia(existing, node);
  putChild(container, key, node);
}

/** A node of value, whose strings stay strings for the server. */
export function newNode(doc: Document, value: unknown): Node {
  const node = doc.createNode(value);
  visit(node, { Scalar: (_, scalar) => keepString(scalar) });
  return node;
}

/**
 * Gives list the entries of value. An entry takes the first unused scalar
 * node of the list with its value, so that a comment stays with the entry
 * that it describes, also when the entries before it change.
 */
function setListItems(doc: Document, list: YAMLSeq, value: unknown[]): void {
  const unused = [...list.items];
  list.items = value.map((entry) => {
    const at = unused.findIndex(
      (node) => isScalar(node) && node.value === entry
    );
    return at === -1 ? newNode(doc, entry) : unused.splice(at, 1)[0];
  });
}

/**
 * Renames the map key at the end of a field path of a step entry. The place
 * of the key and the comments stay, and so does the value unless `op.value`
 * gives a new one, which the rename and the value change apply together.
 */
export function opRenameStepField(
  text: string,
  op: Extract<DagEditOp, { kind: 'renameStepField' }>,
  // Kept for the common op signature.
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  _options: ApplyEditOptions = {}
): EditResult {
  return editDocument(
    text,
    guarded((doc) => {
      const step = requireStep(doc, op.step);
      const { path, name } = op;
      const last = path[path.length - 1];
      if (typeof last !== 'string') {
        throw new OpError('unsupportedForm', 'The path must end in a key.');
      }
      let container: unknown = entryMap(step, false);
      for (const key of path.slice(0, -1)) {
        if (!isMap(container) && !isSeq(container)) break;
        container = childOf(container, key);
        if (isAlias(container)) {
          throw new OpError(
            'invalidYaml',
            `The path crosses an alias at "${key}".`
          );
        }
      }
      const pair = isMap(container)
        ? container.items.find((p) => keyText(p.key) === last)
        : undefined;
      if (!pair) {
        return { ok: false, code: 'noop', message: 'The field is absent.' };
      }
      if (name === last) {
        return { ok: false, code: 'noop', message: 'The name is the same.' };
      }
      if ((container as YAMLMap).items.some((p) => keyText(p.key) === name)) {
        throw new OpError('duplicateName', `The key "${name}" is already set.`);
      }
      // An alias of the key would read the new name.
      if (isNode(pair.key) && pair.key.anchor) {
        throw new OpError('anchoredKey', `The key "${last}" has an anchor.`);
      }
      if (isScalar(pair.key)) setScalarString(pair.key, name);
      else pair.key = doc.createNode(name);
      // The key is a string now, which a lookup by name finds.
      if (op.value !== undefined) {
        writeValue(doc, container as YAMLMap, name, op.value);
      }
    })
  );
}

/**
 * Replaces the whole entry of a step with the mapping in `op.yaml`. The
 * comment lines and the blank line above the entry stay. A plain string
 * entry can be replaced by a mapping.
 */
export function opReplaceStepYaml(
  text: string,
  op: Extract<DagEditOp, { kind: 'replaceStepYaml' }>,
  // Kept for the common op signature.
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  _options: ApplyEditOptions = {}
): EditResult {
  const parsed = parseDocumentAsServer(op.yaml, { intAsBigInt: true });
  const error = parsed.errors[0];
  if (error) {
    const first = error.message.split('\n')[0] ?? error.message;
    return { ok: false, code: 'invalidYaml', message: first.replace(/:$/, '') };
  }
  if (!isMap(parsed.contents)) {
    return {
      ok: false,
      code: 'invalidYaml',
      message: 'The step YAML must be one mapping.',
    };
  }
  const replacement = parsed.contents;
  return editDocument(
    text,
    guarded((doc) => {
      const step = requireStep(doc, op.step);
      const node = replacement.clone() as YAMLMap;
      if (step.loc.form !== 'mapEntry' && step.loc.form !== 'handler') {
        // The comment above an array item belongs to the item node.
        copyLeadingTrivia(step.node, node);
        if (isNode(step.node) && step.node.commentBefore !== undefined) {
          node.commentBefore = step.node.commentBefore;
        }
      }
      replaceEntry(step, node);
    })
  );
}

/** The names that a reference can use before and after an edit of one step. */
interface RefChange {
  nameBefore?: string;
  nameAfter?: string;
  idBefore?: string;
  idAfter?: string;
}

// The text of a scalar that names a step. The server reads a number or a
// boolean in a list of names as its text (`StringOrArray` in
// internal/spec/types/stringarray.go).
function refText(node: unknown): string | undefined {
  if (!isScalar(node)) return undefined;
  const { value } = node;
  return typeof value === 'string' ||
    typeof value === 'number' ||
    typeof value === 'bigint' ||
    typeof value === 'boolean'
    ? String(value)
    : undefined;
}

/**
 * Calls `fn` for each scalar that names a step, with its text: `depends`,
 * `approval.rewind_to` and `with.push_back.rewind_to` (name or id, see
 * `resolveStepDependencies` in internal/spec/validator.go), and the targets
 * of `routes` and `with.routes` (name only, see `transformRouterSteps` in
 * internal/spec/dag.go).
 */
function visitStepRefs(
  entry: YAMLMap,
  fn: (scalar: Scalar, text: string, nameOnly: boolean) => void
): void {
  const one = (node: unknown, nameOnly: boolean) => {
    const text = refText(node);
    if (text !== undefined) fn(node as Scalar, text, nameOnly);
  };
  const list = (node: unknown, nameOnly: boolean) => {
    if (isSeq(node)) {
      for (const item of node.items) one(item, nameOnly);
    } else {
      one(node, nameOnly);
    }
  };
  list(entry.get('depends', true), false);
  list(entry.getIn(['approval', 'rewind_to'], true), false);
  list(entry.getIn(['with', 'push_back', 'rewind_to'], true), false);
  for (const routes of [
    entry.get('routes', true),
    entry.getIn(['with', 'routes'], true),
  ]) {
    if (!isMap(routes)) continue;
    for (const pair of routes.items) list(pair.value, true);
  }
}

/**
 * Returns the text that keeps a reference valid after the change, or null when
 * the reference stays valid or does not name the changed step.
 */
function retarget(
  value: string,
  nameOnly: boolean,
  c: RefChange
): string | null {
  if (nameOnly) {
    return c.nameBefore !== undefined &&
      value === c.nameBefore &&
      c.nameAfter !== undefined &&
      c.nameAfter !== value
      ? c.nameAfter
      : null;
  }
  const byId = c.idBefore !== undefined && value === c.idBefore;
  const byName = c.nameBefore !== undefined && value === c.nameBefore;
  if (!byId && !byName) return null;
  if (value === c.nameAfter || value === c.idAfter) return null;
  return (byId ? (c.idAfter ?? c.nameAfter) : c.nameAfter) ?? null;
}

function rewriteStepRefs(doc: Document, change: RefChange): void {
  for (const step of indexSteps(doc).steps) {
    if (!isMap(step.node)) continue;
    visitStepRefs(step.node, (scalar, text, nameOnly) => {
      const next = retarget(text, nameOnly, change);
      if (next !== null) setScalarString(scalar, next);
    });
  }
}

/** Names and ids that the other steps of the DAG use. Handlers have their own scope. */
function identitiesOfOthers(
  doc: Document,
  self: IndexedStep,
  options: ApplyEditOptions
): Set<string> {
  const taken = new Set<string>();
  for (const step of indexSteps(doc).steps) {
    if (step.key === self.key) continue;
    for (const value of [
      explicitNameOf(step),
      idOf(step),
      options.names?.byKey[step.key],
    ]) {
      if (value !== undefined) taken.add(value);
    }
  }
  return taken;
}

function keyText(node: unknown): string | undefined {
  return isScalar(node) ? String(node.value) : undefined;
}

/** Sets a string field of a step mapping at `index` when the key is new. */
function setMapString(
  doc: Document,
  map: YAMLMap,
  key: string,
  value: string,
  index: number
): void {
  const existing = map.get(key, true);
  if (isScalar(existing)) {
    setScalarString(existing, value);
  } else if (existing === undefined) {
    map.items.splice(index, 0, doc.createPair(key, value));
  } else {
    map.set(key, doc.createNode(value));
  }
}

function requireNamedForm(step: IndexedStep): void {
  if (step.loc.form === 'shorthand' || step.loc.form === 'parallelGroup') {
    throw new OpError(
      'unsupportedForm',
      `Step "${step.key}" is a plain string or a parallel group entry. Use convertStepsToExplicitForm first.`
    );
  }
}

/**
 * Renames a step. Array form sets `name:`; map form renames the key. The
 * entries of `depends`, the route targets and the rewind targets that match the
 * old name change too. Tokens like `${steps.<id>.outputs.x}` stay: they
 * resolve by id (specs/009-step-reference.md).
 */
export function opRenameStep(
  text: string,
  op: Extract<DagEditOp, { kind: 'renameStep' }>,
  options: ApplyEditOptions = {}
): EditResult {
  const invalid = validateStepName(op.newName);
  if (invalid) return { ok: false, code: 'invalidName', message: invalid };
  return editDocument(
    text,
    guarded((doc) => {
      const step = requireStep(doc, op.step);
      requireNamedForm(step);
      const isHandler = step.loc.form === 'handler';
      if (
        !isHandler &&
        identitiesOfOthers(doc, step, options).has(op.newName)
      ) {
        throw new OpError(
          'duplicateName',
          `Another step already uses "${op.newName}" as its name or ID.`
        );
      }
      const id = idOf(step);
      const nameBefore =
        explicitNameOf(step) ?? id ?? options.names?.byKey[step.key];

      if (step.loc.form === 'mapEntry') {
        const key = step.loc.pair.key;
        if (isScalar(key)) setScalarString(key, op.newName);
        else step.loc.pair.key = doc.createNode(op.newName);
      } else {
        setMapString(
          doc,
          entryMap(step, true) as YAMLMap,
          'name',
          op.newName,
          0
        );
      }

      if (isHandler) return;
      rewriteStepRefs(doc, {
        nameBefore,
        nameAfter: op.newName,
        idBefore: id,
        idAfter: id,
      });
      if (step.loc.form !== 'mapEntry') return;
      // Map form: the server numbers the steps by name, so the key can change.
      const pair = step.loc.pair;
      const moved = indexSteps(doc).steps.find(
        (s) => s.loc.form === 'mapEntry' && s.loc.pair === pair
      );
      return moved ? { ok: true, select: moved.key } : undefined;
    })
  );
}

/** Calls `fn` for each string value (not key) below `node`. */
function visitStringValues(
  node: unknown,
  fn: (scalar: Scalar<string>) => void
): void {
  if (isMap(node)) {
    for (const pair of node.items) visitStringValues(pair.value, fn);
  } else if (isSeq(node)) {
    for (const item of node.items) visitStringValues(item, fn);
  } else {
    const scalar = stringScalar(node);
    if (scalar) fn(scalar);
  }
}

/**
 * Sets, changes or removes (`id: null`) the `id` of a step. A new key goes
 * after `name:`, else first. Tokens that use the old id change in every
 * string value of the steps and the handlers. Entries of `depends`, the
 * rewind targets and the route targets keep naming the step.
 *
 * A step with no `name:` takes its name from the id. When the id appears or
 * goes away, the operation writes the current name as `name:` so that the name
 * does not change. A removal fails when a token still uses the old id.
 */
export function opSetStepId(
  text: string,
  op: Extract<DagEditOp, { kind: 'setStepId' }>,
  options: ApplyEditOptions = {}
): EditResult {
  const newId = op.id;
  if (newId !== null) {
    const invalid = validateStepId(newId);
    if (invalid) return { ok: false, code: 'invalidName', message: invalid };
  }
  return editDocument(
    text,
    guarded((doc) => {
      const step = requireStep(doc, op.step);
      requireNamedForm(step);
      const isHandler = step.loc.form === 'handler';
      if (
        newId !== null &&
        !isHandler &&
        identitiesOfOthers(doc, step, options).has(newId)
      ) {
        throw new OpError(
          'duplicateName',
          `Another step already uses "${newId}" as its name or ID.`
        );
      }
      const oldId = idOf(step);
      const explicit = explicitNameOf(step);

      if (newId === null && oldId !== undefined) {
        const { steps, handlers } = indexSteps(doc);
        for (const other of [...steps, ...handlers]) {
          let used = false;
          visitStringValues(other.node, (scalar) => {
            used ||= mentionsStep(scalar.value, oldId);
          });
          if (used) {
            const label =
              explicitNameOf(other) ??
              idOf(other) ??
              options.names?.byKey[other.key] ??
              other.key;
            throw new OpError(
              'invalidName',
              `Step "${label}" still uses references to the ID "${oldId}". Change them first.`
            );
          }
        }
      }

      let nameToWrite: string | undefined;
      if (!isHandler && explicit === undefined) {
        if (oldId === undefined && newId !== null) {
          nameToWrite = options.names?.byKey[step.key];
        } else if (oldId !== undefined && newId === null) {
          nameToWrite = oldId;
        }
      }

      const map = entryMap(step, newId !== null);
      if (!map)
        return { ok: false, code: 'noop', message: 'The step has no ID.' };
      if (nameToWrite !== undefined) {
        setMapString(doc, map, 'name', nameToWrite, 0);
      }
      if (newId === null) {
        map.delete('id');
      } else {
        const nameIndex = map.items.findIndex((p) => keyText(p.key) === 'name');
        setMapString(doc, map, 'id', newId, nameIndex + 1);
      }

      if (isHandler) return;
      rewriteStepRefs(doc, {
        nameBefore: explicit ?? oldId ?? options.names?.byKey[step.key],
        nameAfter: explicit ?? nameToWrite ?? newId ?? undefined,
        idBefore: oldId,
        idAfter: newId ?? undefined,
      });
      if (newId === null || oldId === undefined) return;
      const { steps, handlers } = indexSteps(doc);
      for (const other of [...steps, ...handlers]) {
        visitStringValues(other.node, (scalar) => {
          const next = rewriteStepReferences(scalar.value, oldId, newId);
          if (next !== scalar.value) setScalarString(scalar, next);
        });
      }
    })
  );
}
