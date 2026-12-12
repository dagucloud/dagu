// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { SearchPicker } from '../SearchPicker';

const ROWS = Array.from({ length: 12 }, (_, index) => `row-${index}`);

function setup(current = 'row-0') {
  const onPick = vi.fn();
  const onClear = vi.fn();
  render(
    <SearchPicker<string>
      label={{ text: 'Pick a row' }}
      value={current}
      disabled={false}
      searchLabel="Search rows"
      listLabel="Rows"
      search={(query) => ROWS.filter((row) => row.includes(query))}
      rowKey={(row) => row}
      renderRow={(row) => <span>{row}</span>}
      isCurrent={(row) => row === current}
      onPick={onPick}
      noMatch="No matching rows"
      footer={<a href="#more">More rows</a>}
      belowTrigger={<a href="#fix">Fix the value</a>}
      clear={{ label: 'Clear', onClear }}
    />
  );
  return { onPick, onClear };
}

const trigger = () => screen.getByRole('button', { name: 'Pick a row' });
const search = () => screen.getByRole('combobox', { name: 'Search rows' });
const open = () => fireEvent.click(trigger());

afterEach(() => {
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  vi.restoreAllMocks();
});

describe('SearchPicker', () => {
  // The list shows fewer rows than it holds.
  it('keeps the active row in view', () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    setup('row-10');
    open();

    const active = screen.getByRole('option', { selected: true });
    expect(active).toHaveTextContent('row-10');
    expect(scrollIntoView.mock.contexts).toContain(active);

    fireEvent.keyDown(search(), { key: 'ArrowDown' });
    expect(scrollIntoView.mock.contexts).toContain(
      screen.getByRole('option', { name: 'row-11' })
    );
    expect(scrollIntoView).toHaveBeenLastCalledWith({ block: 'nearest' });
  });

  // WebKit focuses neither a button nor a link on a press, so the search
  // box would lose the focus to nothing and the list would close before
  // the click. A press elsewhere in the picker keeps the focus where it is.
  it('keeps the focus in the search box for a press in the picker', () => {
    setup();
    open();
    fireEvent.change(search(), { target: { value: 'zzz' } });
    expect(search()).toHaveFocus();

    for (const pressed of [
      screen.getByText('No matching rows'),
      screen.getByRole('link', { name: 'More rows' }),
      screen.getByRole('link', { name: 'Fix the value' }),
      screen.getByRole('button', { name: 'Clear' }),
      trigger(),
    ]) {
      expect(fireEvent.mouseDown(pressed)).toBe(false);
    }
    expect(fireEvent.mouseDown(search())).toBe(true);
    expect(search()).toHaveFocus();
    expect(screen.getByRole('listbox')).toBeInTheDocument();
  });

  it('closes when the trigger is pressed again', () => {
    setup();
    open();
    expect(fireEvent.mouseDown(trigger())).toBe(false);
    fireEvent.click(trigger());

    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveFocus();
  });

  it('closes when the focus leaves the picker', () => {
    setup();
    open();
    fireEvent.blur(search(), { relatedTarget: trigger() });
    expect(screen.getByRole('listbox')).toBeInTheDocument();

    fireEvent.blur(search(), { relatedTarget: document.body });
    expect(screen.queryByRole('listbox')).toBeNull();
  });

  // The focus comes back to the search box with the window, so the list
  // and the query wait for it.
  it('keeps the list while another window has the focus', () => {
    setup();
    open();
    fireEvent.change(search(), { target: { value: 'row-1' } });
    vi.spyOn(document, 'hasFocus').mockReturnValue(false);
    fireEvent.blur(search(), { relatedTarget: null });

    expect(screen.getByRole('listbox')).toBeInTheDocument();
    expect(search()).toHaveValue('row-1');
  });

  // The list scrolls under a pointer at rest, on open and with the arrow
  // keys: only a pointer that moves takes the active row.
  it('leaves the active row to the keyboard under a resting pointer', () => {
    setup();
    open();
    const row = screen.getByRole('option', { name: 'row-3' });
    fireEvent.mouseEnter(row);
    expect(screen.getByRole('option', { selected: true })).toHaveTextContent(
      'row-0'
    );

    fireEvent.mouseMove(row);
    expect(row).toHaveAttribute('aria-selected', 'true');
  });

  // After Shift+Tab out of the search box, the focus is still in the
  // picker and the list still open.
  it('closes with Escape from anywhere in the picker', () => {
    setup();
    open();
    const clear = screen.getByRole('button', { name: 'Clear' });
    fireEvent.blur(search(), { relatedTarget: clear });
    clear.focus();
    fireEvent.keyDown(clear, { key: 'Escape' });

    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveFocus();
  });

  // Safari sends the Enter that confirms the text of an input method with
  // keyCode 229 and isComposing false.
  it('ignores the Enter that ends a composition', () => {
    const { onPick } = setup();
    open();
    fireEvent.keyDown(search(), { key: 'Enter', keyCode: 229 });
    fireEvent.keyDown(search(), { key: 'Escape', isComposing: true });
    expect(onPick).not.toHaveBeenCalled();
    expect(screen.getByRole('listbox')).toBeInTheDocument();

    fireEvent.keyDown(search(), { key: 'Enter' });
    expect(onPick).toHaveBeenCalledWith('row-0');
  });

  it('clears the value', () => {
    const { onClear } = setup();
    open();
    fireEvent.click(screen.getByRole('button', { name: 'Clear' }));

    expect(onClear).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveFocus();
  });
});
