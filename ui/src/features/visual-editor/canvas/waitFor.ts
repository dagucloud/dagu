// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { repeatInterval, type Translate } from '@/components/ui/repeat-summary';
import type { StepView, WaitDefaults, WaitForView } from '../contracts';
import { loadedStepValue } from './slotEntries';

export const WAIT_FOR = 'wait_for';
export const WAIT_TIMEOUT = 'wait_timeout_sec';
export const ON_WAIT_TIMEOUT = 'on_wait_timeout';

/** The condition that names the internet. */
export const INTERNET = 'internet';
/** The `wait_for` that turns off the one of `defaults`. */
export const NO_WAIT = 'none';

/** The longest wait of a handler that sets no limit, in seconds. */
export const HANDLER_WAIT_SEC = 3600;

export type WaitKind = 'internet' | 'service' | 'file';

const SERVICE = /^(?:https?|tcp):\/\//i;
// A path written for Windows is a path on every system.
const FILE = /^(?:(?:~|\.{1,2})?[\\/]|[a-z]:[\\/])/i;

/**
 * The kind of a condition, by its start. Undefined for a text that is no
 * condition, or whose start is a reference.
 */
export function waitKind(text: string): WaitKind | undefined {
  const condition = text.trim();
  if (condition === INTERNET) return 'internet';
  if (SERVICE.test(condition)) return 'service';
  return FILE.test(condition) ? 'file' : undefined;
}

/**
 * The conditions of a `wait_for`: none for an absent one and for `none`, and
 * null for a value that is neither a text nor a list of texts.
 */
export function waitConditions(value: unknown): string[] | null {
  if (value === undefined || value === null) return [];
  const items: unknown[] = Array.isArray(value) ? value : [value];
  const texts = items.flatMap((item) =>
    typeof item === 'string' ? [item.trim()] : []
  );
  if (texts.length !== items.length) return null;
  return texts.length === 1 && texts[0] === NO_WAIT ? [] : texts;
}

/** A limit in seconds as a number; 0 for no limit and for a wrong value. */
export function waitSeconds(value: unknown): number {
  return Number.isInteger(value) && Number(value) > 0 ? Number(value) : 0;
}

/**
 * Whether the server takes a wait on a step, from its value with merge keys
 * applied. A human task waits for a person, and a call with `nodes` runs
 * another DAG on each node.
 */
export function canWait(value: Record<string, unknown>): boolean {
  const action = typeof value.action === 'string' ? value.action.trim() : '';
  const calls = value.call != null || action === 'dag.run';
  return action !== 'human.task' && !(calls && value.nodes != null);
}

/**
 * What the step waits for, each field from `defaults` when the step does not
 * set it. Undefined when it waits for nothing. `text` is the YAML of the DAG.
 */
export function readWaitFor(
  step: StepView,
  defaults: WaitDefaults | undefined,
  text: string | undefined
): WaitForView | undefined {
  const own = loadedStepValue(step, text);
  if (!own || !canWait(own)) return undefined;
  const field = (key: keyof WaitDefaults) => own[key] ?? defaults?.[key];
  const conditions = waitConditions(field(WAIT_FOR));
  if (!conditions?.length) return undefined;
  return {
    conditions,
    timeoutSec:
      waitSeconds(field(WAIT_TIMEOUT)) || (step.handler ? HANDLER_WAIT_SEC : 0),
    onTimeout: field(ON_WAIT_TIMEOUT) === 'skip' ? 'skip' : 'fail',
  };
}

/** A condition as the UI names it. */
export function waitName(ts: Translate, condition: string): string {
  return condition === INTERNET ? ts('Internet') : condition;
}

/** The whole wait as sentences, for a tooltip. */
export function waitTitle(ts: Translate, wait: WaitForView): string {
  const interval = repeatInterval(wait.timeoutSec);
  return [
    ts('Before each attempt, waits for:'),
    ...wait.conditions.map((condition) => `• ${waitName(ts, condition)}`),
    wait.timeoutSec === 0
      ? ts('Waits without a limit.')
      : wait.onTimeout === 'skip'
        ? ts('Gives up after {interval}, then the step is skipped.', {
            interval,
          })
        : ts('Gives up after {interval}, then the step fails.', { interval }),
  ].join('\n');
}
