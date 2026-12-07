// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { useEffect } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  UnsavedChangesProvider,
  useUnsavedChanges,
} from '@/contexts/UnsavedChangesContext';
import { handleAuthResponse } from '@/lib/authSession';
import { DesktopSessionNotice } from '../DesktopSessionNotice';

// jsdom does not reload, so the reload is read from a stand-in location.
const realLocation = window.location;

function Editor() {
  const { setHasUnsavedChanges } = useUnsavedChanges();
  useEffect(() => setHasUnsavedChanges(true), [setHasUnsavedChanges]);
  return <p>Unsaved edit</p>;
}

describe('DesktopSessionNotice', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: realLocation,
    });
  });

  // A reload would lose the edit, so the page stays until the user reloads.
  it('keeps a page with unsaved edits and asks for a reload', async () => {
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
    });
    const reload = vi.fn();
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { reload },
    });
    render(
      <>
        <UnsavedChangesProvider>
          <Editor />
        </UnsavedChangesProvider>
        <DesktopSessionNotice />
      </>
    );
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();

    handleAuthResponse(
      new Response(
        JSON.stringify({
          code: 'auth.desktop_session_changed',
          message: 'Dagu restarted. Reload to continue.',
        }),
        { status: 401 }
      )
    );

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Dagu restarted. Reload to continue.'
    );
    expect(screen.getByText('Unsaved edit')).toBeVisible();
    expect(reload).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    expect(reload).toHaveBeenCalledOnce();
  });
});
