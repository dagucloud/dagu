// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import React from 'react';
import { describe, expect, it, vi } from 'vitest';
import { ArtifactFilePreview } from '../ArtifactFilePreview';
import { HtmlArtifactPreview } from '../HtmlArtifactPreview';

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    GET: vi.fn().mockResolvedValue({
      data: {
        name: 'report.html',
        path: 'report.html',
        kind: 'html',
        mimeType: 'text/html',
        size: 16,
        tooLarge: false,
        truncated: false,
        content: '<p>Hello</p>',
      },
    }),
  }),
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: vi.fn() }),
}));

describe('HtmlArtifactPreview', () => {
  it('forces light color-scheme on the white preview iframe', () => {
    render(<HtmlArtifactPreview content="<p>Hello</p>" />);

    const iframe = screen.getByTitle(
      'HTML artifact preview'
    ) as HTMLIFrameElement;
    expect(iframe.style.colorScheme).toBe('light');
  });

  it('gives the HTML preview wrapper full height when fillHeight is enabled', async () => {
    render(
      <ArtifactFilePreview
        dagRunName="demo"
        dagRunId="run-1"
        path="report.html"
        remoteNode="local"
        fillHeight={true}
      />
    );

    const iframe = (await screen.findByTitle(
      'HTML artifact preview'
    )) as HTMLIFrameElement;
    expect(iframe.style.colorScheme).toBe('light');
    expect(iframe.parentElement).toHaveClass(
      'flex',
      'h-full',
      'min-h-0',
      'flex-col'
    );
  });
});
