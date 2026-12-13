// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';

const NO_KEYS: ReadonlySet<string> = new Set();

/**
 * The revision of the data of an inspector form, from its form context.
 * The owner of the data counts it up each time that it replaces the data
 * with a value other than the one that the form last sent: a value from
 * outside the form, such as undo, an edit of the YAML or a refresh, or a
 * write of the form that the owner stores in another shape. rjsf takes the
 * form context into the same state as the data, so a field sees a new
 * revision with the new value. A form without one stays at revision 0.
 */
export function formRevision(formContext: unknown): number {
  const revision =
    typeof formContext === 'object' && formContext !== null
      ? (formContext as { revision?: unknown }).revision
      : undefined;
  return typeof revision === 'number' ? revision : 0;
}

/**
 * value as a key of its own: equal values give equal keys, whatever copies
 * of them rjsf makes, and no value gives an empty key.
 */
function valueKey(value: unknown): string {
  return value === undefined ? '' : JSON.stringify(value);
}

/**
 * The keys of values whose value came from outside the form since the last
 * render: the revision changed and the value differs from the one of the
 * last render. A change made in the form keeps the revision in whatever
 * form rjsf stores it, such as a cleared list item as null or a cleared
 * extra key as ''. A write that the owner stores in another shape than the
 * form sent counts, as the revision does (`formRevision`). An absent key
 * counts as no value.
 */
export function useOutsideKeys(
  values: Readonly<Record<string, unknown>>,
  revision: number
): ReadonlySet<string> {
  const keys = new Map(
    Object.entries(values).map(([key, value]) => [key, valueKey(value)])
  );
  const [seen, setSeen] = useState(() => ({ revision, keys }));
  const changed = [...new Set([...seen.keys.keys(), ...keys.keys()])].filter(
    (key) => (seen.keys.get(key) ?? '') !== (keys.get(key) ?? '')
  );
  if (seen.revision === revision && changed.length === 0) {
    return NO_KEYS;
  }
  setSeen({ revision, keys });
  return seen.revision === revision ? NO_KEYS : new Set(changed);
}

// The key of a single value in useOutsideKeys.
const VALUE = 'value';

/**
 * Whether value came from outside the form since the last render
 * (`useOutsideKeys`).
 */
export function useOutsideChange(value: unknown, revision: number): boolean {
  return useOutsideKeys({ [VALUE]: value }, revision).has(VALUE);
}
