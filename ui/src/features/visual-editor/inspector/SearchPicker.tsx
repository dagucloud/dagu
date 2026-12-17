// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Check, ChevronDown, X } from 'lucide-react';
import {
  useEffect,
  useId,
  useImperativeHandle,
  useRef,
  useState,
  type FocusEvent,
  type KeyboardEvent,
  type MouseEvent,
  type ReactElement,
  type ReactNode,
  type Ref,
} from 'react';
import { Input } from '@/components/ui/input';
import { cn } from '@/lib/utils';

/** What the owner of a picker asks of it. */
export interface SearchPickerHandle {
  /**
   * Closes the list, when it is open, and gives the trigger the focus. An
   * action of the picker that opens a dialog calls it first, so that the
   * dialog gives the focus back to the trigger.
   */
  close(): void;
}

export interface SearchPickerProps<T> {
  ref?: Ref<SearchPickerHandle>;
  /** The id of the trigger, for a label's `htmlFor`. */
  id?: string;
  /** The trigger's name: its own text, or the ids of the elements that name it. */
  label: { text: string } | { by: string };
  /** What the trigger shows: the current value. */
  value: ReactNode;
  disabled: boolean;
  searchLabel: string;
  listLabel: string;
  /** The rows that match query, in order. */
  search(query: string): T[];
  /**
   * Called with the query of an open list as it changes, and with null when
   * the list closes, for rows that a server finds.
   */
  onQueryChange?(query: string | null): void;
  rowKey(row: T): string;
  renderRow(row: T): ReactNode;
  /** Whether row holds the current value; the list opens on it. */
  isCurrent(row: T): boolean;
  /** Whether row shows in the list but cannot be picked. */
  isDisabled?(row: T): boolean;
  onPick(row: T): void;
  /** Classes of each row, such as its height. */
  rowClassName?: string;
  /** What the panel says when no row matches. */
  noMatch?: ReactNode;
  /** Shown below the list, whatever the query. */
  footer?: ReactNode;
  /**
   * Shown under the trigger and above the list, such as a link about the
   * value, and describes the trigger. It is part of the picker: the list
   * does not move it, and a press on it keeps the list.
   */
  belowTrigger?: ReactNode;
  /** The ids of other elements that describe the trigger, such as warnings. */
  describedBy?: string;
  /** With a label, a button beside the trigger that clears the value. */
  clear?: { label: string; onClear(): void };
}

/** The look of a picker's trigger, for a control that stands in for one. */
export const PICKER_TRIGGER_CLASS =
  'flex h-7 min-w-0 flex-1 items-center gap-2 overflow-hidden rounded-md border border-input bg-card px-2 text-left text-xs disabled:cursor-not-allowed disabled:opacity-50';

/**
 * A picker's trigger while its rows load: it shows the value, or waiting
 * while there is none, and cannot open. labelId names the field's label.
 */
export function WaitingTrigger({
  id,
  labelId,
  value,
  waiting,
}: {
  id: string;
  labelId: string;
  value: string;
  waiting: ReactNode;
}): ReactElement {
  const valueId = useId();
  return (
    <button
      id={id}
      type="button"
      disabled
      aria-busy
      aria-haspopup="listbox"
      aria-labelledby={`${labelId} ${valueId}`}
      className={PICKER_TRIGGER_CLASS}
    >
      <span id={valueId} className="truncate text-muted-foreground">
        {value || waiting}
      </span>
      <ChevronDown className="ml-auto size-3.5 shrink-0" aria-hidden />
    </button>
  );
}

/** Whether a key belongs to an input method's composition. */
function composing(event: KeyboardEvent): boolean {
  // Safari sends the Enter that ends a composition with keyCode 229 and
  // isComposing false.
  return event.nativeEvent.isComposing || event.keyCode === 229;
}

/**
 * Button with the current value; it opens a search box and a list of the
 * rows that match. Arrow keys move in the list, Enter picks the active row,
 * and Escape closes the list from anywhere in the picker.
 *
 * While the list is open, the focus stays in the search box: a press
 * elsewhere in the picker does not take it, so a click on a row, a link,
 * the panel's text, or the trigger keeps the list until its own action
 * runs. This holds in WebKit too, where a press focuses neither a button
 * nor a link. The list closes when the focus leaves the picker for another
 * part of the page, and stays while another window has the focus.
 */
export function SearchPicker<T>({
  ref,
  id,
  label,
  value,
  disabled,
  searchLabel,
  listLabel,
  search,
  onQueryChange,
  rowKey,
  renderRow,
  isCurrent,
  isDisabled,
  onPick,
  rowClassName,
  noMatch,
  footer,
  belowTrigger,
  describedBy,
  clear,
}: SearchPickerProps<T>): ReactElement {
  const listId = useId();
  const belowId = useId();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);
  const button = useRef<HTMLButtonElement>(null);
  const searchBox = useRef<HTMLInputElement>(null);
  const rows = open ? search(query) : [];
  // The list can become shorter under the active row, as when it is read
  // again.
  const activeIndex = Math.min(active, rows.length - 1);
  const optionId = (index: number) => `${listId}-${index}`;

  // The list scrolls: the active row stays in view.
  useEffect(() => {
    if (open && activeIndex >= 0) {
      document.getElementById(`${listId}-${activeIndex}`)?.scrollIntoView?.({
        block: 'nearest',
      });
    }
  }, [open, activeIndex, listId]);

  const show = () => {
    setActive(Math.max(search('').findIndex(isCurrent), 0));
    setOpen(true);
    onQueryChange?.('');
  };
  const hide = () => {
    setOpen(false);
    setQuery('');
    onQueryChange?.(null);
  };
  const close = () => {
    hide();
    button.current?.focus();
  };
  useImperativeHandle(ref, () => ({ close }));
  const pick = (row: T | undefined) => {
    if (row === undefined || isDisabled?.(row)) {
      return;
    }
    close();
    onPick(row);
  };

  const onSearchKey = (event: KeyboardEvent<HTMLInputElement>) => {
    if (composing(event)) return;
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      setActive(Math.max(Math.min(activeIndex + 1, rows.length - 1), 0));
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      setActive(Math.max(activeIndex - 1, 0));
    } else if (event.key === 'Enter') {
      event.preventDefault();
      pick(rows[activeIndex]);
    }
  };

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (open && event.key === 'Escape' && !composing(event)) {
      event.preventDefault();
      close();
    }
  };

  const onMouseDown = (event: MouseEvent<HTMLDivElement>) => {
    if (open && event.target !== searchBox.current) {
      event.preventDefault();
    }
  };

  // Another window that takes the focus gives it back to the search box,
  // so the list and the query stay for the return.
  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    if (
      open &&
      document.hasFocus() &&
      !event.currentTarget.contains(event.relatedTarget as Node)
    ) {
      hide();
    }
  };

  return (
    <div
      className="space-y-1"
      onKeyDown={onKeyDown}
      onMouseDown={onMouseDown}
      onBlur={onBlur}
    >
      <div className="flex items-center gap-1">
        <button
          ref={button}
          id={id}
          type="button"
          disabled={disabled}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-label={'text' in label ? label.text : undefined}
          aria-labelledby={'by' in label ? label.by : undefined}
          aria-describedby={
            [belowTrigger ? belowId : '', describedBy ?? '']
              .filter(Boolean)
              .join(' ') || undefined
          }
          onClick={() => (open ? close() : show())}
          onKeyDown={(event) => {
            if (
              !open &&
              (event.key === 'ArrowDown' || event.key === 'ArrowUp')
            ) {
              event.preventDefault();
              show();
            }
          }}
          className={PICKER_TRIGGER_CLASS}
        >
          {value}
          <ChevronDown className="ml-auto size-3.5 shrink-0" aria-hidden />
        </button>
        {clear && !disabled && (
          <button
            type="button"
            aria-label={clear.label}
            title={clear.label}
            onClick={() => {
              clear.onClear();
              close();
            }}
            className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground"
          >
            <X className="size-3.5" aria-hidden />
          </button>
        )}
      </div>
      {belowTrigger && (
        <div id={belowId} className="space-y-1">
          {belowTrigger}
        </div>
      )}
      {open && (
        <div className="rounded-md border border-border bg-card p-1 shadow-sm">
          <Input
            ref={searchBox}
            autoFocus
            className="h-7 px-2 text-xs"
            role="combobox"
            aria-label={searchLabel}
            aria-controls={listId}
            aria-expanded
            aria-autocomplete="list"
            aria-activedescendant={
              activeIndex >= 0 ? optionId(activeIndex) : undefined
            }
            placeholder={searchLabel}
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setActive(0);
              onQueryChange?.(event.target.value);
            }}
            onKeyDown={onSearchKey}
          />
          <ul
            id={listId}
            role="listbox"
            aria-label={listLabel}
            className="mt-1 max-h-64 overflow-auto"
          >
            {rows.map((row, index) => (
              <li
                key={rowKey(row)}
                id={optionId(index)}
                role="option"
                aria-selected={index === activeIndex}
                aria-disabled={isDisabled?.(row) || undefined}
                // A row that scrolls under a resting pointer stays inactive:
                // only a pointer that moves takes the row from the keyboard.
                onMouseMove={() => setActive(index)}
                onClick={() => pick(row)}
                className={cn(
                  'flex cursor-pointer items-center gap-2 rounded px-2 text-xs',
                  rowClassName,
                  index === activeIndex && 'bg-muted',
                  isDisabled?.(row) && 'cursor-not-allowed opacity-60'
                )}
              >
                <Check
                  className={cn(
                    'size-3 shrink-0',
                    !isCurrent(row) && 'invisible'
                  )}
                  aria-hidden
                />
                {renderRow(row)}
              </li>
            ))}
          </ul>
          {rows.length === 0 && noMatch ? (
            <p className="px-2 py-1 text-xs text-muted-foreground">{noMatch}</p>
          ) : null}
          {footer}
        </div>
      )}
    </div>
  );
}
