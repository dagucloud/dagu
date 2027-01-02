// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { createPortal } from 'react-dom';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { PeekContext, type PeekController } from '../PeekContext';
import { useRowMenu } from '../useRowMenu';

const copyText = vi.hoisted(() => vi.fn(async () => true));
vi.mock('@/lib/clipboard', () => ({ copyText }));

const session = vi.hoisted(() => ({ desktop: true }));
vi.mock('@/lib/desktopSession', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  isDesktopSession: () => session.desktop,
}));

function Row() {
  const { openRowMenu, rowMenu } = useRowMenu();
  return (
    <>
      <div
        onContextMenu={(event) =>
          openRowMenu(event, { dag: 'report', run: 'run-1' }, 'report')
        }
      >
        row
        <input aria-label="name" />
        {createPortal(<p>dialog of the row</p>, document.body)}
      </div>
      {rowMenu}
    </>
  );
}

function renderRow() {
  const open = vi.fn();
  const peek = {
    open,
    isOpen: false,
    shown: null,
    setSequence: vi.fn(),
  } as unknown as PeekController;
  render(
    <MemoryRouter>
      <PeekContext.Provider value={peek}>
        <Row />
      </PeekContext.Provider>
    </MemoryRouter>
  );
  return open;
}

describe('useRowMenu', () => {
  afterEach(() => {
    session.desktop = true;
    copyText.mockClear();
  });

  it('opens the row and copies what it names', () => {
    const open = renderRow();

    fireEvent.contextMenu(screen.getByText('row'));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Open' }));
    expect(open).toHaveBeenCalledWith({ dag: 'report', run: 'run-1' });
    expect(screen.queryByRole('menu')).not.toBeInTheDocument();

    fireEvent.contextMenu(screen.getByText('row'));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy run ID' }));
    expect(copyText).toHaveBeenCalledWith('run-1');

    fireEvent.contextMenu(screen.getByText('row'));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy name' }));
    expect(copyText).toHaveBeenCalledWith('report');
  });

  // React events also rise from a dialog that a row opened.
  it('leaves the menu of a field and of a dialog over the row', () => {
    renderRow();

    expect(fireEvent.contextMenu(screen.getByLabelText('name'))).toBe(true);
    fireEvent.contextMenu(screen.getByText('dialog of the row'));

    expect(screen.queryByRole('menu')).not.toBeInTheDocument();
  });

  it('leaves the menu of a browser', () => {
    session.desktop = false;
    renderRow();

    // fireEvent returns false when the page took the event.
    expect(fireEvent.contextMenu(screen.getByText('row'))).toBe(true);
    expect(screen.queryByRole('menu')).not.toBeInTheDocument();
  });
});
