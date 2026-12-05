// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { handleAuthResponse } from '@/lib/authSession';
import { DesktopSessionNotice } from '../DesktopSessionNotice';

describe('DesktopSessionNotice', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('asks for a reload once the server refuses the pinned generation', async () => {
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
    });
    render(
      <>
        <p>Runs of the page</p>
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
    expect(screen.getByRole('button', { name: 'Reload' })).toBeVisible();
    expect(screen.getByText('Runs of the page')).toBeVisible();
  });
});
