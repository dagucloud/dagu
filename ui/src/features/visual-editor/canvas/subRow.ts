// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { CanvasDirection } from '../contracts';

/** The slots of a chat or agent step (Spec 091 UI contract). */
export type SubSlot = 'model' | 'skills' | 'tools';

/**
 * A sub-node of a step: the round Model node, the small "+" of a Tools or
 * Skills slot with no entry, or the card of a slot with entries.
 */
export interface SubItem {
  key: string;
  slot: SubSlot;
  kind: 'model' | 'add' | 'card';
  /** The lines of a card: its rows, headings and "+N more". */
  lines?: number;
}

/** Box of the Model node: a round icon over two lines of text. */
export const SUB_LEAF_WIDTH = 112;
export const SUB_LEAF_HEIGHT = 84;
/** Diameter of the round icon of the Model node. */
export const SUB_ICON_SIZE = 48;
/** Side of the Model node of a compact canvas: the icon alone. */
export const SUB_COMPACT_SIZE = 40;
/** Side of the small round "+" of an empty slot. */
export const SUB_ADD_SIZE = 24;
/** Width of the card of a slot with entries. */
export const SLOT_CARD_WIDTH = 176;
/** Height of the header of a card, which the link from the step enters. */
export const SLOT_CARD_HEADER = 24;
/** Height of a line of a card. */
export const SLOT_CARD_LINE = 20;
/** The borders of a card and the room under its last line. */
const SLOT_CARD_PAD = 6;
/** The most entries that a card lists before its "+N more" line. */
export const SLOT_CARD_MAX_ROWS = 5;

/** Gap between two sub-nodes of one column or one row. */
const SUB_GAP = 16;
/** Top to bottom: from the side of the step to its sub-nodes. */
const SUB_SIDE_GAP = 40;
/** Left to right: from the upper or lower edge of the step to its sub-nodes. */
const SUB_BAND = 40;
/** Left to right: the room between two connectors on one edge of the step. */
const SLOT_GAP = 56;

/**
 * The slots in the order of their sub-nodes: the Model on one side of the
 * step, the Skills then the Tools on the other (Spec 090 UI contract).
 */
const SLOT_ORDER: readonly SubSlot[] = ['model', 'skills', 'tools'];

export type SubSide = 'left' | 'right' | 'top' | 'bottom';

/**
 * Where the sub-nodes of a slot sit. Top to bottom, the Model is left of the
 * step and the Skills and Tools right of it. Left to right, the Model is
 * above the step and the Skills and Tools under it.
 */
export function slotSide(slot: SubSlot, direction: CanvasDirection): SubSide {
  const near = slot === 'model';
  if (direction === 'LR') return near ? 'top' : 'bottom';
  return near ? 'left' : 'right';
}

/** Size of a sub-node. A compact canvas draws a card as a tile. */
export function subItemSize(
  item: Pick<SubItem, 'kind' | 'lines'>,
  compact: boolean
): { width: number; height: number } {
  if (item.kind === 'add') return { width: SUB_ADD_SIZE, height: SUB_ADD_SIZE };
  if (compact) return { width: SUB_COMPACT_SIZE, height: SUB_COMPACT_SIZE };
  if (item.kind === 'card') {
    return {
      width: SLOT_CARD_WIDTH,
      height:
        SLOT_CARD_HEADER + (item.lines ?? 0) * SLOT_CARD_LINE + SLOT_CARD_PAD,
    };
  }
  return { width: SUB_LEAF_WIDTH, height: SUB_LEAF_HEIGHT };
}

export interface SubPoint {
  x: number;
  y: number;
}

export interface SubBox extends SubPoint {
  width: number;
  height: number;
}

/** A link from the step to one of its sub-nodes. */
export interface SubLink {
  /** Where it leaves the step, from the top left of the step. */
  from: SubPoint;
  side: SubSide;
  /** Where it enters the sub-node, from the top left of the sub-node. */
  to: SubPoint;
}

/** The step box, and the card in it when the box also holds a caption. */
export interface SubRowBase {
  width: number;
  height: number;
  /** Left to right, the caption of a compact card hangs this far under the box. */
  overhang?: number;
  tile?: SubBox;
}

/**
 * Where the sub-nodes of a step are, from the top left of the step.
 * `room` is the box of the step with its sub-nodes: the layout ranks it in
 * place of the step, so the sub-nodes never touch another step or edge.
 * Across the flow it is centred on the step, so that the step keeps the
 * middle that the layout aligns.
 */
export interface SubRowPlan {
  room: SubBox;
  items: Record<string, SubBox>;
  links: Record<string, SubLink>;
}

/** Plans the sub-nodes of a step around its box `base`. */
export function planSubRow(
  items: readonly SubItem[],
  base: SubRowBase,
  direction: CanvasDirection,
  compact: boolean
): SubRowPlan {
  const tile = base.tile ?? {
    x: 0,
    y: 0,
    width: base.width,
    height: base.height,
  };
  const groups: Record<'near' | 'far', SubItem[]> = { near: [], far: [] };
  for (const item of [...items].sort(
    (a, b) => SLOT_ORDER.indexOf(a.slot) - SLOT_ORDER.indexOf(b.slot)
  )) {
    groups[item.slot === 'model' ? 'near' : 'far'].push(item);
  }
  const sizeOf = (item: SubItem) => {
    const size = subItemSize(item, compact);
    // The link enters the round icon of the Model node, not the text under it,
    // and the header of a card.
    const icon = item.kind === 'model' && !compact ? SUB_ICON_SIZE : size.width;
    const middle =
      item.kind === 'card' && !compact ? SLOT_CARD_HEADER / 2 : icon / 2;
    return { ...size, icon, middle };
  };
  const plan: SubRowPlan = {
    room: { x: 0, y: 0, width: base.width, height: base.height },
    items: {},
    links: {},
  };
  return direction === 'LR'
    ? planAround(plan, groups, base, tile, sizeOf)
    : planBeside(plan, groups, base, tile, sizeOf);
}

type SizeOf = (item: SubItem) => {
  width: number;
  height: number;
  /** Width of the round part that a link enters across the flow. */
  icon: number;
  /** Top to bottom: how far under its top a link enters the sub-node. */
  middle: number;
};

// Top to bottom: a column on each side of the step, centred on its card.
function planBeside(
  plan: SubRowPlan,
  groups: Record<'near' | 'far', SubItem[]>,
  base: SubRowBase,
  tile: SubBox,
  sizeOf: SizeOf
): SubRowPlan {
  const middle = tile.y + tile.height / 2;
  const columnHeight = (column: SubItem[]) =>
    column.reduce((sum, item) => sum + sizeOf(item).height, 0) +
    Math.max(0, column.length - 1) * SUB_GAP;
  const columnWidth = (column: SubItem[]) =>
    Math.max(0, ...column.map((item) => sizeOf(item).width));
  const reserve =
    Math.max(columnWidth(groups.near), columnWidth(groups.far)) + SUB_SIDE_GAP;
  const tall = Math.max(columnHeight(groups.near), columnHeight(groups.far));
  const top = Math.min(0, middle - tall / 2);
  plan.room = {
    x: -reserve,
    y: top,
    width: base.width + 2 * reserve,
    height: Math.max(base.height, middle + tall / 2) - top,
  };
  for (const side of ['near', 'far'] as const) {
    const column = groups[side];
    let y = middle - columnHeight(column) / 2;
    column.forEach((item, index) => {
      const { icon, middle: entry, ...size } = sizeOf(item);
      const left = side === 'near';
      plan.items[item.key] = {
        x: left ? -SUB_SIDE_GAP - size.width : base.width + SUB_SIDE_GAP,
        y,
        ...size,
      };
      plan.links[item.key] = {
        from: {
          x: left ? tile.x : tile.x + tile.width,
          y: tile.y + (tile.height * (index + 1)) / (column.length + 1),
        },
        side: left ? 'left' : 'right',
        to: {
          x: left ? (size.width + icon) / 2 : (size.width - icon) / 2,
          y: entry,
        },
      };
      y += size.height + SUB_GAP;
    });
  }
  return plan;
}

// Left to right: a row above the step and a row under it, centred on it.
function planAround(
  plan: SubRowPlan,
  groups: Record<'near' | 'far', SubItem[]>,
  base: SubRowBase,
  tile: SubBox,
  sizeOf: SizeOf
): SubRowPlan {
  const overhang = base.overhang ?? 0;
  const rowWidth = (row: SubItem[]) =>
    row.reduce((sum, item) => sum + sizeOf(item).width, 0) +
    Math.max(0, row.length - 1) * SUB_GAP;
  const rowHeight = (row: SubItem[]) =>
    Math.max(0, ...row.map((item) => sizeOf(item).height));
  const reserve =
    SUB_BAND +
    Math.max(rowHeight(groups.near), rowHeight(groups.far)) +
    overhang;
  const width = Math.max(
    base.width,
    rowWidth(groups.near),
    rowWidth(groups.far)
  );
  plan.room = {
    x: (base.width - width) / 2,
    y: -reserve,
    width,
    height: base.height + 2 * reserve,
  };
  const centre = tile.x + tile.width / 2;
  const lower = base.height + overhang;
  for (const side of ['near', 'far'] as const) {
    const row = groups[side];
    const above = side === 'near';
    let x = base.width / 2 - rowWidth(row) / 2;
    row.forEach((item, index) => {
      const { width, height } = sizeOf(item);
      plan.items[item.key] = {
        x,
        y: above ? -SUB_BAND - height : lower + SUB_BAND,
        width,
        height,
      };
      plan.links[item.key] = {
        from: {
          x: centre + (index - (row.length - 1) / 2) * SLOT_GAP,
          y: above ? tile.y : lower,
        },
        side: above ? 'top' : 'bottom',
        to: { x: width / 2, y: above ? height : 0 },
      };
      x += width + SUB_GAP;
    });
  }
  return plan;
}
