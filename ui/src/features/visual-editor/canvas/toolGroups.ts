// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ToolKind } from '../tools/kinds';
import { SLOT_CARD_MAX_ROWS } from './subRow';
import type { SlotEntry } from './types';

/** A line of the card of a Tools or Skills slot. */
export type SlotLine =
  | { type: 'heading'; kind: ToolKind }
  | { type: 'entry'; entry: SlotEntry }
  /** The entries that the card does not list, from the first of them. */
  | { type: 'more'; count: number; first: SlotEntry };

/** The order of the groups of a card (Spec 090 UI contract). */
const KIND_ORDER: readonly SlotEntry['kind'][] = [
  'dag',
  'mcp',
  'builtin',
  'skill',
];

/**
 * The lines of the card of a slot: the entries in groups by kind, in the
 * order of the YAML inside a group, at most `max` of them, then a
 * "+N more" line for the rest. A group has a heading only when the slot
 * has more than one kind of entry.
 */
export function planSlotCard(
  entries: readonly SlotEntry[],
  max: number = SLOT_CARD_MAX_ROWS
): SlotLine[] {
  const kinds = KIND_ORDER.filter((kind) =>
    entries.some((entry) => entry.kind === kind)
  );
  const ordered = kinds.flatMap((kind) =>
    entries.filter((entry) => entry.kind === kind)
  );
  const shown = ordered.slice(0, max);
  const lines: SlotLine[] = [];
  for (const entry of shown) {
    const last = lines[lines.length - 1];
    const lastKind = last?.type === 'entry' ? last.entry.kind : undefined;
    if (kinds.length > 1 && entry.kind !== lastKind && entry.kind !== 'skill') {
      lines.push({ type: 'heading', kind: entry.kind });
    }
    lines.push({ type: 'entry', entry });
  }
  const first = ordered[max];
  if (first) {
    lines.push({ type: 'more', count: ordered.length - max, first });
  }
  return lines;
}
