// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronRight } from 'lucide-react';
import React from 'react';
import { SyncStatus, type components } from '@/api/v1/schema';
import { Checkbox } from '@/components/ui/checkbox';
import { RelativeTime } from '@/components/ui/relative-time';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { syncKindIcons, syncKindLabels, type SyncKind } from './sync-kind';
import { STATUS_ORDER, statusMeta, statusTime } from './sync-status';

type SyncItem = components['schemas']['SyncItem'];

export type SyncRow = {
  itemId: string;
  item: SyncItem;
  kind: SyncKind;
  /** The status the page files and handles the item under. */
  status: SyncStatus;
};

/** The keys that move between rows, by the step each takes. */
const ROW_STEP: Record<string, 1 | -1> = {
  ArrowDown: 1,
  ArrowUp: -1,
  j: 1,
  k: -1,
};

type SyncItemListProps = {
  /** The rows that the filters let through, in any order. */
  rows: SyncRow[];
  activeId: string | null;
  /** Shows a row; open is set when the reader asks for it with Enter. */
  onActivate: (itemId: string, open: boolean) => void;
  /** Null when the reader cannot select rows. */
  selection: {
    selected: ReadonlySet<string>;
    onToggle: (itemId: string) => void;
    onToggleMany: (itemIds: string[], select: boolean) => void;
  } | null;
  /** Whether a section shows its rows. */
  isExpanded: (status: SyncStatus) => boolean;
  /** Absent while every section shows, as during a search. */
  onToggleSection?: (status: SyncStatus) => void;
  /** Controls next to a section's name, such as actions on all its rows. */
  sectionActions?: (status: SyncStatus) => React.ReactNode;
  /** Shown in place of the sections when there are no rows. */
  empty: React.ReactNode;
};

/**
 * The sync items in one section per status, conflicts first. One row is a
 * tab stop: the arrow keys, j and k move between the rows of the open
 * sections and show the row they reach, Space selects it, and Enter opens
 * it.
 */
export function SyncItemList({
  rows,
  activeId,
  onActivate,
  selection,
  isExpanded,
  onToggleSection,
  sectionActions,
  empty,
}: SyncItemListProps): React.ReactElement {
  const { ts } = useI18n();
  const buttons = React.useRef(new Map<string, HTMLButtonElement>());

  const sections = React.useMemo(() => {
    const byStatus = new Map<SyncStatus, SyncRow[]>();
    for (const row of rows) {
      const list = byStatus.get(row.status) ?? [];
      list.push(row);
      byStatus.set(row.status, list);
    }
    return STATUS_ORDER.flatMap((status) => {
      const list = byStatus.get(status);
      if (!list) return [];
      list.sort((a, b) => a.item.displayName.localeCompare(b.item.displayName));
      return [{ status, rows: list }];
    });
  }, [rows]);

  // The rows that show, in the order the keys move through them.
  const shown = sections.flatMap((section) =>
    isExpanded(section.status) ? section.rows : []
  );
  const tabStop =
    shown.find((row) => row.itemId === activeId)?.itemId ?? shown[0]?.itemId;

  const moveTo = (row: SyncRow | undefined) => {
    if (!row) return;
    onActivate(row.itemId, false);
    buttons.current.get(row.itemId)?.focus();
  };

  const onRowKeyDown = (event: React.KeyboardEvent, row: SyncRow) => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    const index = shown.indexOf(row);
    const step = ROW_STEP[event.key];
    if (step !== undefined) {
      event.preventDefault();
      moveTo(shown[index + step]);
    } else if (event.key === 'Home' || event.key === 'End') {
      event.preventDefault();
      moveTo(event.key === 'Home' ? shown[0] : shown[shown.length - 1]);
    } else if (event.key === ' ' && selection) {
      event.preventDefault();
      selection.onToggle(row.itemId);
    } else if (event.key === 'Enter') {
      event.preventDefault();
      onActivate(row.itemId, true);
    }
  };

  if (rows.length === 0) {
    return <>{empty}</>;
  }

  return (
    <div className="pb-2">
      {sections.map(({ status, rows: sectionRows }) => {
        const meta = statusMeta[status];
        const open = isExpanded(status);
        const ids = sectionRows.map((row) => row.itemId);
        const picked = selection
          ? ids.filter((id) => selection.selected.has(id)).length
          : 0;
        const listId = `sync-section-${status}`;
        return (
          <section key={status} aria-label={ts(meta.section)}>
            <div className="sticky top-0 z-10 flex h-8 items-center gap-2 border-b border-border/60 bg-card px-3">
              {selection && (
                <Checkbox
                  checked={
                    picked === 0
                      ? false
                      : picked === ids.length
                        ? true
                        : 'indeterminate'
                  }
                  onCheckedChange={() =>
                    selection.onToggleMany(ids, picked < ids.length)
                  }
                  aria-label={ts('Select all {section}', {
                    section: ts(meta.section),
                  })}
                />
              )}
              <button
                type="button"
                aria-expanded={open}
                aria-controls={listId}
                disabled={!onToggleSection}
                onClick={() => onToggleSection?.(status)}
                title={ts(meta.hint)}
                className="flex h-full min-w-0 flex-1 items-center gap-1.5 text-left text-xs font-medium text-foreground outline-none focus-visible:underline"
              >
                <ChevronRight
                  className={cn(
                    'size-3.5 shrink-0 text-muted-foreground transition-transform',
                    open && 'rotate-90'
                  )}
                  aria-hidden
                />
                <span
                  className={cn('size-1.5 shrink-0 rounded-full', meta.dot)}
                  aria-hidden
                />
                <span className="truncate">{ts(meta.section)}</span>
                <span className="font-normal tabular-nums text-muted-foreground">
                  {sectionRows.length}
                </span>
              </button>
              {sectionActions?.(status)}
            </div>
            {open && (
              <ul id={listId} className="py-0.5">
                {sectionRows.map((row) => (
                  <SyncItemRow
                    key={row.itemId}
                    row={row}
                    active={row.itemId === activeId}
                    tabStop={row.itemId === tabStop}
                    selection={selection}
                    buttonRef={(element) => {
                      if (element) buttons.current.set(row.itemId, element);
                      else buttons.current.delete(row.itemId);
                    }}
                    onClick={() => onActivate(row.itemId, true)}
                    onKeyDown={(event) => onRowKeyDown(event, row)}
                  />
                ))}
              </ul>
            )}
          </section>
        );
      })}
    </div>
  );
}

function SyncItemRow({
  row,
  active,
  tabStop,
  selection,
  buttonRef,
  onClick,
  onKeyDown,
}: {
  row: SyncRow;
  active: boolean;
  tabStop: boolean;
  selection: SyncItemListProps['selection'];
  buttonRef: (element: HTMLButtonElement | null) => void;
  onClick: () => void;
  onKeyDown: (event: React.KeyboardEvent) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { itemId, item, kind } = row;
  const Icon = syncKindIcons[kind];
  return (
    <li
      className={cn(
        'relative flex h-7 items-center gap-2 px-3 text-xs',
        active
          ? 'bg-primary/10 before:absolute before:inset-y-0 before:left-0 before:w-0.5 before:bg-primary'
          : 'hover:bg-muted/60'
      )}
    >
      {selection && (
        <Checkbox
          tabIndex={-1}
          checked={selection.selected.has(itemId)}
          onCheckedChange={() => selection.onToggle(itemId)}
          aria-label={ts('Select {item}', { item: itemId })}
        />
      )}
      <button
        ref={buttonRef}
        type="button"
        tabIndex={tabStop ? 0 : -1}
        aria-current={active ? 'true' : undefined}
        onClick={onClick}
        onKeyDown={onKeyDown}
        title={item.filePath}
        className="flex h-full min-w-0 flex-1 items-center gap-2 text-left outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring"
      >
        <Icon
          className="size-3.5 shrink-0 text-muted-foreground"
          aria-label={ts(syncKindLabels[kind].singular)}
          role="img"
        />
        <PathName path={item.displayName} />
      </button>
      <RelativeTime
        timestamp={statusTime(item)}
        fallback=""
        compact
        ago
        className="shrink-0 tabular-nums text-muted-foreground"
      />
    </li>
  );
}

/**
 * A path with its folder dimmed. The folder gives way first when the row is
 * too narrow, so the file name stays readable.
 */
function PathName({ path }: { path: string }): React.ReactElement {
  const slash = path.lastIndexOf('/');
  const folder = slash >= 0 ? path.slice(0, slash + 1) : '';
  const name = path.slice(slash + 1);
  return (
    <span className="flex min-w-0 font-mono">
      {folder && (
        <span className="shrink-[10] truncate text-muted-foreground">
          {folder}
        </span>
      )}
      <span className="min-w-[3ch] truncate text-foreground">{name}</span>
    </span>
  );
}
