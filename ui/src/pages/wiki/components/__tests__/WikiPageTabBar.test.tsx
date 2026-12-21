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
  render(<WikiPageTabBar onCloseAllTabs={closeAll} />);
  await user.click(screen.getByRole('button', { name: 'Actions for Runbook' }));
  const close = await screen.findByRole('menuitem', { name: 'Close All' });
  expect(screen.queryByText('Delete Wiki page')).not.toBeInTheDocument();
  expect(screen.getByRole('menuitem', { name: 'Close' })).toBeVisible();
  await user.click(close);
  expect(closeAll).toHaveBeenCalledOnce();
});
