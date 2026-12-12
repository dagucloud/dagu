// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { WithProjectsOn } from '@/test/projects';
import { PeekLink } from '../PeekLink';
import { PeekContext } from '../PeekContext';

describe('PeekLink', () => {
  // A copied link address opens the workflow in its project, not in a
  // project of the same workflow name that the reader selected.
  it('names the project of the workflow in its address', () => {
    render(
      <MemoryRouter>
        <WithProjectsOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }}>etl</PeekLink>
        </WithProjectsOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('project=payments')
    );
  });

  // A list that shows the runs of every project, as the workers do, names
  // the project of each run.
  it('names the project of a target in another project', () => {
    render(
      <MemoryRouter>
        <WithProjectsOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }} project="infra">
            etl
          </PeekLink>
        </WithProjectsOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('project=infra')
    );
  });

  // The peek of the page shows its own project, so a target of another
  // project opens its page there.
  it('opens a target of another project on its page', () => {
    const open = vi.fn();
    render(
      <MemoryRouter>
        <WithProjectsOn>
          <PeekContext.Provider value={{ open } as never}>
            <PeekLink peek={{ dag: 'etl', run: 'r1' }} project="infra">
              etl
            </PeekLink>
          </PeekContext.Provider>
        </WithProjectsOn>
      </MemoryRouter>
    );

    fireEvent.click(screen.getByRole('link', { name: 'etl' }));
    expect(open).not.toHaveBeenCalled();
  });
});
