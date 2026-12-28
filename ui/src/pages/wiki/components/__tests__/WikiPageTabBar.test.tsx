// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { expect, it, vi } from 'vitest';
import WikiPageTabBar from '../WikiPageTabBar';

vi.mock('@/contexts/WikiPageTabContext', () => ({
  useWikiPageTabContext: () => ({
    tabs: [{ id: 'one', title: 'Runbook', wikiPagePath: 'runbook' }],
    activeTabId: 'one',
    isTabUnsaved: () => false,
  }),
}));

it('offers tab actions without deleting the underlying wiki page', async () => {
  const user = userEvent.setup();
  const closeAll = vi.fn();
  // A caller passing the former deletion callback must still get tab actions only.
  const legacyProps = { onCloseAllTabs: closeAll, onDeleteWikiPage: vi.fn() };
  render(<WikiPageTabBar {...legacyProps} />);
  await user.click(screen.getByRole('button', { name: 'Actions for Runbook' }));
  const close = await screen.findByRole('menuitem', { name: 'Close All' });
  expect(
    screen.queryByRole('menuitem', { name: /delete/i })
  ).not.toBeInTheDocument();
  expect(screen.getByRole('menuitem', { name: 'Close' })).toBeVisible();
  await user.click(close);
  expect(closeAll).toHaveBeenCalledOnce();
});
