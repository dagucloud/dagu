// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type {
  CanvasEdge,
  ContinueOnView,
  EdgeCondition,
  FailOnView,
  StepView,
} from '../contracts';
import { isRecord, type Rec } from '../record';
import { loadedStepValue } from './slotEntries';

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== ''
    ? value.trim()
    : undefined;
}

/** An exit code as the server reads it: a number, or a string of digits. */
function exitCodeOf(value: unknown): number | undefined {
  if (typeof value === 'number') return value;
  const digits = typeof value === 'string' ? value.trim() : '';
  return /^\d+$/.test(digits) ? Number(digits) : undefined;
}

/**
 * Reads `continue_on` of a step as the server does: the shorthand `failed` or
 * `skipped`, or the map. It never throws. A value that lets the run carry on
 * after nothing gives undefined.
 */
export function readContinueOn(value: unknown): ContinueOnView | undefined {
  const view: ContinueOnView = {};
  const shorthand =
    typeof value === 'string' ? value.trim().toLowerCase() : undefined;
  if (shorthand === 'failed') view.failure = true;
  else if (shorthand === 'skipped') view.skipped = true;
  else if (isRecord(value)) {
    if (value.failure === true || value.failed === true) view.failure = true;
    if (value.skipped === true) view.skipped = true;
    const codes = (
      Array.isArray(value.exit_code) ? value.exit_code : [value.exit_code]
    )
      .map(exitCodeOf)
      .filter((code): code is number => code !== undefined);
    if (codes.length > 0) view.exitCodes = codes;
    const output = Array.isArray(value.output) ? value.output : [value.output];
    if (output.some((item) => text(item) !== undefined)) view.output = true;
    // `mark_success` alone changes nothing: it needs a cause.
    if (Object.keys(view).length > 0 && value.mark_success === true) {
      view.markSuccess = true;
    }
  }
  return Object.keys(view).length === 0 ? undefined : view;
}

/** The label of the continue mark: "continues on failure", one phrase for each cause. */
export function continueLabel(
  ts: (text: string, values?: Record<string, string | number>) => string,
  view: ContinueOnView
): string {
  const causes: string[] = [];
  if (view.failure) causes.push(ts('continues on failure'));
  if (view.skipped) causes.push(ts('continues if skipped'));
  if (view.exitCodes) {
    causes.push(
      ts('continues on exit code {codes}', { codes: view.exitCodes.join(', ') })
    );
  }
  if (view.output) causes.push(ts('continues on matching output'));
  return causes.join(' · ');
}

/**
 * Reads `fail_on` of a step as the server does. It never throws. A value
 * that fails the step on nothing gives undefined.
 */
export function readFailOn(value: unknown): FailOnView | undefined {
  if (!isRecord(value)) return undefined;
  const view: FailOnView = {};
  const codes = Array.isArray(value.exit_code)
    ? value.exit_code
    : [value.exit_code];
  // The server accepts no other exit code: any other already fails the step.
  if (codes.map(exitCodeOf).includes(0)) view.success = true;
  // The server drops only an empty string given alone: " " matches a line
  // with a space, and "" in a list matches every line.
  const output = value.output;
  if (
    (typeof output === 'string' && output !== '') ||
    (Array.isArray(output) && output.some((item) => typeof item === 'string'))
  ) {
    view.output = true;
  }
  return Object.keys(view).length === 0 ? undefined : view;
}

/**
 * Reads `fail_on` of a step as the loader does, from the step with its
 * merge keys applied. `text` is the YAML of the DAG.
 */
export function readStepFailOn(
  step: StepView,
  text: string | undefined
): FailOnView | undefined {
  return readFailOn(loadedStepValue(step, text)?.fail_on);
}

/** The label of the fail mark: "fails when its command succeeds", one phrase for each cause. */
export function failLabel(
  ts: (text: string, values?: Record<string, string | number>) => string,
  view: FailOnView
): string {
  const causes: string[] = [];
  if (view.success) causes.push(ts('fails when its command succeeds'));
  if (view.output) causes.push(ts('fails on matching output'));
  return causes.join(' · ');
}

/** One precondition of a step: the text and the parts that an edge reads. */
export interface PreconditionView {
  /** One line: the condition, then the comparison with `expected`. */
  text: string;
  condition?: string;
  expected?: string;
  negate: boolean;
}

function preconditionOf(item: unknown): PreconditionView | null {
  const plain = text(item);
  if (plain !== undefined) return { text: plain, negate: false };
  if (!isRecord(item)) return null;
  const condition = text(item.condition) ?? text(item.eval);
  if (condition === undefined) return null;
  const expected = text(item.expected);
  const negate = item.negate === true;
  const view: PreconditionView = {
    text:
      expected === undefined
        ? negate
          ? `not ${condition}`
          : condition
        : `${condition} ${negate ? '!=' : '='} ${expected}`,
    condition,
    negate,
  };
  if (expected !== undefined) view.expected = expected;
  return view;
}

/** Reads `preconditions` of a step: a command, a map, or a list of them. It never throws. */
export function readPreconditions(step: Rec): PreconditionView[] {
  const raw = step.preconditions;
  const list = Array.isArray(raw) ? raw : raw === undefined ? [] : [raw];
  return list.flatMap((item) => {
    const view = preconditionOf(item);
    return view ? [view] : [];
  });
}

const REFERENCE = /\$\{\s*([^.}\s]+)\.([^}\s]+)\s*\}/g;
// The server reads both spellings of the exit code of a step.
const EXIT_CODE_FIELDS = new Set(['exit_code', 'exitCode']);

/**
 * The condition that the preconditions of a step put on the link from the
 * step whose id is `sourceId`: the first precondition that reads
 * `${sourceId.field}`. The server resolves a step reference by id only. A
 * test of the exit code against 0 reads as "failed" or "succeeded", which is
 * the shape of a verify loop. Undefined when no precondition reads the source.
 */
export function edgeCondition(
  preconditions: readonly PreconditionView[],
  sourceId: string,
  label: string
): EdgeCondition | undefined {
  for (const pre of preconditions) {
    for (const match of (pre.condition ?? '').matchAll(REFERENCE)) {
      const [, ref, field] = match;
      if (ref !== sourceId || field === undefined) {
        continue;
      }
      const base = { step: label, negate: pre.negate, text: pre.text };
      const expected = pre.expected;
      const exitCode = EXIT_CODE_FIELDS.has(field);
      if (exitCode && expected === '0') {
        return { ...base, when: pre.negate ? 'failed' : 'succeeded' };
      }
      if (exitCode && expected !== undefined && /^\d+$/.test(expected)) {
        return { ...base, when: 'exit', value: expected };
      }
      return {
        ...base,
        when: 'match',
        value:
          expected === undefined
            ? field
            : `${field} ${pre.negate ? '!=' : '='} ${expected}`,
      };
    }
  }
  return undefined;
}

/** True for an edge that a condition can sit on: a link of `depends`. */
export function carriesCondition(edge: Pick<CanvasEdge, 'kind'>): boolean {
  return edge.kind === 'depends';
}
