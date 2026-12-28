// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { planSlotCard, type SlotLine } from '../toolGroups';
import type { SlotEntry } from '../types';

const dag = (name: string): SlotEntry => ({ kind: 'dag', name });
const mcp = (name: string): SlotEntry => ({ kind: 'mcp', name });
const builtin = (name: string): SlotEntry => ({ kind: 'builtin', name });
const skill = (name: string): SlotEntry => ({ kind: 'skill', name });

/** The lines as short text: `#kind` for a heading, `+N` for "+N more". */
function text(lines: SlotLine[]): string[] {
  return lines.map((line) => {
    switch (line.type) {
      case 'heading':
        return `#${line.kind}`;
      case 'entry':
        return line.entry.name;
      case 'more':
        return `+${line.count} ${line.first.name}`;
    }
  });
}

describe('planSlotCard', () => {
  it('lists one kind with no heading', () => {
    expect(text(planSlotCard([dag('a'), dag('b')]))).toEqual(['a', 'b']);
    expect(text(planSlotCard([skill('review')]))).toEqual(['review']);
  });

  // Spec 090 UI contract: DAG, then MCP, then Built-in.
  it('groups the kinds under headings in their order', () => {
    expect(
      text(planSlotCard([builtin('read'), mcp('github'), dag('a'), mcp('x')]))
    ).toEqual(['#dag', 'a', '#mcp', 'github', 'x', '#builtin', 'read']);
  });

  it('ends with "+N more" from the first entry it does not list', () => {
    expect(
      text(planSlotCard([dag('a'), dag('b'), mcp('m'), builtin('read')], 2))
    ).toEqual(['#dag', 'a', 'b', '+2 m']);
    expect(text(planSlotCard([skill('a'), skill('b'), skill('c')], 2))).toEqual(
      ['a', 'b', '+1 c']
    );
  });
});
