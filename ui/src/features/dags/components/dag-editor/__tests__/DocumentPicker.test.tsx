// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { describe, expect, it, vi } from 'vitest';
import { DocumentPicker } from '../DocumentPicker';

const documents = [
  { value: 'parent', label: 'main', parent: true },
  { value: 'child', label: 'child' },
  { value: 'other', label: 'other' },
];

function renderTabs(value = 'parent') {
  const onChange = vi.fn();
  render(
    <DocumentPicker value={value} onChange={onChange} documents={documents} />
  );
  return onChange;
}

describe('DocumentPicker', () => {
  it('lists all documents with the parent first and jumps by keyboard', async () => {
    const onChange = renderTabs('child');
    const user = userEvent.setup();
    expect(
      screen.getByRole('button', { name: 'DAG list: child' })
    ).toHaveTextContent('child');
    screen.getByRole('button', { name: /^DAG list:/ }).focus();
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
