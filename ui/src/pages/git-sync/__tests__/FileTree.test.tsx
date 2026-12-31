// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import useSWR, { SWRConfig } from 'swr';
import { describe, expect, it, vi } from 'vitest';

// The listing of the top folder, which answers once it is released, or
// the refusal of the server when one is set.
const listing = vi.hoisted(() => {
  let release = () => {};
  const ready = new Promise<void>((resolve) => (release = resolve));
  return {
    ready,
    release: () => release(),
    refusal: null as string | null,
  };
});

vi.mock('@/hooks/api', () => ({
  useQuery: (path: string, init: unknown, options?: object) =>
    useSWR(
      [path, JSON.stringify(init)],
      async () => {
        await listing.ready;
        if (listing.refusal) {
          throw { code: 'bad_request', message: listing.refusal };
        }
        return {
          entries: [
            { name: 'scripts', type: 'dir', ignored: false },
            { name: 'etl.yaml', type: 'file', ignored: false, dag: 'etl' },
          ],
        };
      },
      options
    ),
}));

import { QueryFeedback } from '@/components/QueryFeedback';
import { FileTree } from '../FileTree';

function renderTree() {
  render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <QueryFeedback>
        <FileTree
          remoteNode="local"
          selected={null}
          onOpen={() => {}}
          rows={[]}
          label="Files"
        />
      </QueryFeedback>
    </SWRConfig>
  );
}

describe('FileTree', () => {
  it('takes the focus with Tab once a late listing comes', async () => {
    const user = userEvent.setup();
    renderTree();
    expect(screen.getByText('Loading...')).toBeVisible();

    listing.release();
    const first = await screen.findByRole('treeitem', { name: 'scripts' });
    await user.tab();

    expect(first).toHaveFocus();
  });

  it('shows a refused listing once, as the server words it', async () => {
    listing.refusal = 'linked is a symbolic link or goes through one';
    listing.release();
    renderTree();

    expect(await screen.findByRole('alert')).toHaveTextContent(listing.refusal);
    expect(screen.getAllByText(listing.refusal)).toHaveLength(1);
  });
});
