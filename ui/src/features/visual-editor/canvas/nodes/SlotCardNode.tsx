// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { BookOpen, Wrench } from 'lucide-react';
import { memo, type ReactNode } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { KindBadge } from '../../tools/KindBadge';
import { useCanvasActions } from '../context';
import type { NodeProps } from '../engine';
import { SLOT_CARD_HEADER, SLOT_CARD_LINE } from '../subRow';
import type { SlotLine } from '../toolGroups';
import type { SlotEntry, StepFlowNode } from '../types';
import { CARD_OUTLINE } from './NodeParts';

const LINE_CLASS =
  'flex w-full shrink-0 items-center px-2 text-left outline-none enabled:hover:bg-muted/60 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring disabled:cursor-default';

/**
 * The card of the Tools or the Skills slot of a chat or agent step with
 * entries: a header with the name of the slot and the number of entries,
 * then a row for each entry, in groups by kind with a heading when the
 * slot has more than one kind, and a "+N more" row for the entries past
 * the last one it lists. One kind of tool shows its label in the header.
 * A click on a row opens the form of the step at the entry, and "+N more"
 * at the first entry that the card does not list. A frozen canvas keeps the
 * card and opens nothing. An entry that the step takes from the `llm`
 * block of the DAG is no field of the step and opens nothing either. A
 * compact canvas draws a tile with the icon and the number of entries,
 * which opens the first entry.
 */
function SlotCardNodeComponent({ data }: NodeProps<StepFlowNode>) {
  const { ts } = useI18n();
  const {
    compact = false,
    editable,
    readOnly = false,
    onCommand,
  } = useCanvasActions();
  const { node } = data;
  const sub = node.sub;
  const lines = sub?.card;
  if (!sub || !lines) return null;
  const tools = sub.slot === 'tools';
  const Icon = tools ? Wrench : BookOpen;
  const title = tools ? ts('Tools') : ts('Skills');
  const label = tools
    ? ts('Tools of {step}', { step: node.label })
    : ts('Skills of {step}', { step: node.label });
  const entries = lines.flatMap((line) =>
    line.type === 'entry' ? [line.entry] : []
  );
  const hidden = lines.reduce(
    (sum, line) => sum + (line.type === 'more' ? line.count : 0),
    0
  );
  const count = entries.length + hidden;
  const nameOf = (entry: SlotEntry) => entry.name || ts('Edit this in YAML');
  const inherited = entries.every((entry) => entry.path === undefined);
  const opener = (entry: SlotEntry | undefined) => {
    const focus = entry?.path;
    // A run view opens the read-only form; a frozen canvas opens nothing.
    if (focus === undefined || (!editable && !readOnly)) return undefined;
    return () => onCommand({ kind: 'openInspector', step: sub.owner, focus });
  };
  const note = inherited ? ts('From the llm block of the DAG') : undefined;

  if (compact) {
    const open = opener(entries[0]);
    return (
      <button
        type="button"
        data-testid={`ve-canvas-node-${node.key}`}
        data-shape="slotcard"
        data-slot={sub.slot}
        aria-label={label}
        title={[title, ...entries.map(nameOf), note].filter(Boolean).join('\n')}
        disabled={!open}
        onClick={open}
        className={cn(
          'nodrag nopan relative flex h-full w-full items-center justify-center rounded-md bg-card text-muted-foreground outline-none enabled:hover:text-primary focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default',
          CARD_OUTLINE
        )}
      >
        <Icon className="h-5 w-5" aria-hidden="true" />
        <span className="absolute -right-1.5 -top-1.5 rounded-full bg-muted px-1 text-[10px] leading-4">
          {count}
        </span>
      </button>
    );
  }

  const single =
    tools && !lines.some((line) => line.type === 'heading')
      ? entries[0]?.kind
      : undefined;
  const line = (item: SlotLine, index: number): ReactNode => {
    const style = { height: SLOT_CARD_LINE };
    switch (item.type) {
      case 'heading':
        return (
          <div
            key={`heading:${item.kind}`}
            data-testid="ve-slot-heading"
            style={style}
            className="flex shrink-0 items-center px-2"
          >
            <KindBadge kind={item.kind} />
          </div>
        );
      case 'entry': {
        const name = nameOf(item.entry);
        const open = opener(item.entry);
        return (
          <button
            key={`entry:${index}`}
            type="button"
            data-testid="ve-slot-row"
            data-kind={item.entry.kind}
            title={name}
            disabled={!open}
            onClick={open}
            style={style}
            className={cn(
              LINE_CLASS,
              'text-xs',
              !item.entry.name && 'italic text-muted-foreground'
            )}
          >
            <span className="min-w-0 truncate">{name}</span>
          </button>
        );
      }
      case 'more': {
        const open = opener(item.first);
        return (
          <button
            key="more"
            type="button"
            data-testid="ve-slot-more"
            disabled={!open}
            onClick={open}
            style={style}
            className={cn(LINE_CLASS, 'text-[11px] text-muted-foreground')}
          >
            {ts('+{count} more', { count: item.count })}
          </button>
        );
      }
    }
  };

  return (
    <div
      data-testid={`ve-canvas-node-${node.key}`}
      data-shape="slotcard"
      data-slot={sub.slot}
      role="group"
      aria-label={label}
      title={note}
      className={cn(
        'nodrag nopan flex h-full w-full flex-col overflow-hidden rounded-md bg-card text-card-foreground',
        CARD_OUTLINE
      )}
    >
      <div
        style={{ height: SLOT_CARD_HEADER }}
        className="flex shrink-0 items-center gap-1.5 border-b border-border/60 px-2"
      >
        <Icon
          className="h-3.5 w-3.5 text-muted-foreground"
          aria-hidden="true"
        />
        <span className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">
          {title}
        </span>
        {single && single !== 'skill' && <KindBadge kind={single} />}
        <span
          data-testid="ve-slot-count"
          className="ml-auto rounded-full bg-muted px-1.5 text-[10px] leading-4 text-muted-foreground"
        >
          {count}
        </span>
      </div>
      <div className="flex min-h-0 flex-1 flex-col">{lines.map(line)}</div>
    </div>
  );
}

export const SlotCardNode = memo(SlotCardNodeComponent);
