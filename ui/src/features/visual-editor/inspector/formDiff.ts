// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { DagEditOp, StepKey } from '../contracts';
import type { FieldChange, FieldPath } from './types';

type Plain = Record<string, unknown>;

function isPlainObject(value: unknown): value is Plain {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** The value of an own key; a key such as `constructor` is not inherited. */
function ownValue(object: Plain, key: string): unknown {
  return Object.prototype.hasOwnProperty.call(object, key)
    ? object[key]
    : undefined;
}

/** Deep equality of JSON-like values; `undefined` keys count as absent. */
export function sameValue(a: unknown, b: unknown): boolean {
  if (a === b) {
    return true;
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, i) => sameValue(item, b[i]));
  }
  if (isPlainObject(a) && isPlainObject(b)) {
    const keys = new Set([...Object.keys(a), ...Object.keys(b)]);
    for (const key of keys) {
      if (!sameValue(ownValue(a, key), ownValue(b, key))) {
        return false;
      }
    }
    return true;
  }
  return false;
}

/**
 * Compares two form values and gives one change for each changed leaf.
 *
 * - Plain objects compare key by key: a new or changed key gives its new
 *   value, a removed key gives `value: undefined`. The removals of an
 *   object come after its other changes.
 * - An object that `next` empties gives one change to `{}`, since a step
 *   drops a map that removals empty. The outermost object is removed key
 *   by key, and the step drops it with them.
 * - Arrays of the same length compare item by item.
 * - Arrays of different lengths, and a change of kind (object, array,
 *   scalar), give one change for the whole value.
 * - `undefined` and an absent key are equal.
 *
 * So no map that `next` keeps is empty between two changes.
 */
export function diffFormData(
  prev: unknown,
  next: unknown,
  base: FieldPath = []
): FieldChange[] {
  return changesOf(prev, next, base, true);
}

function changesOf(
  prev: unknown,
  next: unknown,
  path: FieldPath,
  outermost: boolean
): FieldChange[] {
  if (sameValue(prev, next)) {
    return [];
  }
  if (isPlainObject(prev) && isPlainObject(next)) {
    if (!outermost && sameValue(next, {})) {
      return [{ path, value: {} }];
    }
    const changes: FieldChange[] = [];
    const removals: FieldChange[] = [];
    const keys = [
      ...Object.keys(prev),
      ...Object.keys(next).filter(
        (k) => !Object.prototype.hasOwnProperty.call(prev, k)
      ),
    ];
    for (const key of keys) {
      const value = ownValue(next, key);
      (value === undefined ? removals : changes).push(
        ...changesOf(ownValue(prev, key), value, [...path, key], false)
      );
    }
    return [...changes, ...removals];
  }
  if (
    Array.isArray(prev) &&
    Array.isArray(next) &&
    prev.length === next.length
  ) {
    return prev.flatMap((item, index) =>
      changesOf(item, next[index], [...path, index], false)
    );
  }
  return [{ path, value: next }];
}

/** One `setStepField` operation for each change. */
export function toFieldOps(step: StepKey, changes: FieldChange[]): DagEditOp[] {
  return changes.map((change) => ({
    kind: 'setStepField',
    step,
    path: change.path,
    value: change.value,
  }));
}
