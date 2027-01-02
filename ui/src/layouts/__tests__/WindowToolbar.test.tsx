// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { PageControls } from '@/components/PageControls';
import Title from '@/components/ui/title';
import { PageToolbarContext } from '@/contexts/PageToolbarContext';
import { render, screen, within } from '@testing-library/react';
import * as React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import { ContentNavigation } from '../ContentNavigation';
import { WindowToolbar } from '../WindowToolbar';

function Window({ children }: { children?: React.ReactNode }) {
  const [title, setTitle] = React.useState<HTMLElement | null>(null);
  const [controls, setControls] = React.useState<HTMLElement | null>(null);
  return (
    <MemoryRouter>
      <div data-testid="toolbar">
        <WindowToolbar
          label="Calendars"
          back={{ label: 'Home', to: '/home' }}
          titleRef={setTitle}
          controlsRef={setControls}
        />
      </div>
      <PageToolbarContext.Provider value={{ title, controls }}>
        <main>{children}</main>
      </PageToolbarContext.Provider>
    </MemoryRouter>
  );
}

const page = (
  <>
    <Title badge={<span>Built in</span>}>weekdays</Title>
    <PageControls>
      <button type="button">Delete</button>
    </PageControls>
    <p>Monday to Friday</p>
  </>
);

describe('WindowToolbar', () => {
  it('takes the title and the controls of the page', () => {
    render(<Window>{page}</Window>);

    const toolbar = within(screen.getByTestId('toolbar'));
    expect(toolbar.getByRole('heading', { name: 'weekdays' })).toBeVisible();
    expect(toolbar.getByText('Built in')).toBeVisible();
    expect(toolbar.getByRole('button', { name: 'Delete' })).toBeVisible();
    expect(toolbar.getByRole('link', { name: 'Home' })).toHaveAttribute(
      'href',
      '/home'
    );
    expect(screen.getByRole('main')).toHaveTextContent(/^Monday to Friday$/);
  });

  // The breadcrumbs of a service account end at its list, those of a calendar at
  // the calendar.
  it.each([
    ['/service-accounts/sa-1', '/service-accounts'],
    ['/calendars/weekdays', '/calendars'],
  ])('leads back from %s to its list', (pathname, list) => {
    render(
      <MemoryRouter>
        <ConfigContext.Provider value={{} as Config}>
          <ContentNavigation
            pathname={pathname}
            titleRef={() => undefined}
            controlsRef={() => undefined}
          />
        </ConfigContext.Provider>
      </MemoryRouter>
    );

    expect(screen.getByRole('link')).toHaveAttribute('href', list);
  });

  it('leaves the title and the controls in a page without a toolbar', () => {
    render(<main>{page}</main>);

    expect(screen.getByRole('main')).toHaveTextContent(
      'weekdaysBuilt inDeleteMonday to Friday'
    );
  });
});
