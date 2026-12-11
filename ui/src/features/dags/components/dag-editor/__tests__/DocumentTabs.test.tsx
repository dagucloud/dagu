// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { describe, expect, it, vi } from 'vitest';
import { DocumentTabs } from '../DocumentTabs';

const documents = [
  { value: 'parent', label: 'main', parent: true },
  { value: 'child', label: 'child' },
  { value: 'other', label: 'other' },
];

function renderTabs(value = 'parent') {
  const onChange = vi.fn();
  render(
    <DocumentTabs value={value} onChange={onChange} documents={documents} />
  );
  return onChange;
}

describe('DocumentTabs', () => {
  it('marks the shown workflow and switches on a click', () => {
    const onChange = renderTabs();

    expect(screen.getByRole('tab', { name: 'main' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    fireEvent.click(screen.getByRole('tab', { name: 'child' }));

    expect(onChange).toHaveBeenCalledWith('child');
  });

  // Only the shown tab takes the Tab key; the arrows move between the tabs
  // and wrap around.
  it('moves between the tabs with the arrow keys', () => {
    const onChange = renderTabs('parent');
    const tablist = screen.getByRole('tablist', { name: 'Document' });

    expect(screen.getByRole('tab', { name: 'main' })).toHaveAttribute(
      'tabindex',
      '0'
    );
    fireEvent.keyDown(tablist, { key: 'ArrowLeft' });
    fireEvent.keyDown(tablist, { key: 'ArrowRight' });

    expect(onChange.mock.calls).toEqual([['other'], ['child']]);
  });

  it('lists all documents in tab order and jumps by keyboard', async () => {
    const onChange = renderTabs('child');
    const user = userEvent.setup();
    screen.getByRole('button', { name: 'DAG list' }).focus();
    await user.keyboard('{Enter}');
    const items = screen.getAllByRole('menuitemradio');
    expect(items.map((item) => item.textContent)).toEqual([
      expect.stringContaining('main'),
      expect.stringContaining('child'),
      expect.stringContaining('other'),
    ]);
    expect(items[1]).toHaveAttribute('aria-checked', 'true');
    await user.keyboard('o');
    await waitFor(() => expect(items[2]).toHaveFocus());
    await user.keyboard('{Enter}');
    expect(onChange).toHaveBeenCalledWith('other');
  });
});
