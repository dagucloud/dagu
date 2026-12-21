// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { namespacesOn, WithNamespacesOn } from '@/test/namespaces';
import { PeekLink } from '../PeekLink';
import { PeekContext } from '../PeekContext';

function Location(): React.ReactElement {
  const location = useLocation();
  return (
    <output data-testid="location">{`${location.pathname}${location.search}`}</output>
  );
}

describe('PeekLink', () => {
  // A copied link address opens the workflow in its namespace, not in a
  // namespace of the same workflow name that the reader selected.
  it('names the namespace of the workflow in its address', () => {
    render(
      <MemoryRouter>
        <WithNamespacesOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }}>etl</PeekLink>
        </WithNamespacesOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('namespace=payments')
    );
  });

  // A list that shows the runs of every namespace, as the workers do, names
  // the namespace of each run.
  it('names the namespace of a target in another namespace', () => {
    render(
      <MemoryRouter>
        <WithNamespacesOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }} namespace="infra">
            etl
          </PeekLink>
        </WithNamespacesOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('namespace=infra')
    );
  });

  // The peek of the page shows its own namespace, so a target of another
  // namespace opens its page there, selected before the page first renders.
  it('opens a target of another namespace on its page', () => {
    const open = vi.fn();
    const selectNamespace = vi.fn();
    render(
      <MemoryRouter>
        <NamespaceContext.Provider value={{ ...namespacesOn, selectNamespace }}>
          <PeekContext.Provider value={{ open } as never}>
            <PeekLink peek={{ dag: 'etl', run: 'r1' }} namespace="infra">
              etl
            </PeekLink>
          </PeekContext.Provider>
          <Location />
        </NamespaceContext.Provider>
      </MemoryRouter>
    );

    fireEvent.click(screen.getByRole('link', { name: 'etl' }));
    expect(open).not.toHaveBeenCalled();
    expect(selectNamespace).toHaveBeenCalledWith('infra');
    expect(screen.getByTestId('location').textContent).toContain(
      'namespace=infra'
    );
  });
});
