// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

const ui = resolve(__dirname, '../..');

describe('iPhone home screen icon', () => {
  it('is declared by the development page and the mounted server template', () => {
    const development = new DOMParser().parseFromString(
      readFileSync(resolve(ui, 'index.html'), 'utf8'),
      'text/html'
    );
    const server = new DOMParser().parseFromString(
      readFileSync(
        resolve(ui, '../internal/service/frontend/templates/base.gohtml'),
        'utf8'
      ),
      'text/html'
    );
    expect(
      development
        .querySelector('link[rel="apple-touch-icon"]')
        ?.getAttribute('href')
    ).toBe('/assets/apple-touch-icon.png');
    expect(
      server.querySelector('link[rel="apple-touch-icon"]')?.getAttribute('href')
    ).toBe('{{ basePath }}/assets/apple-touch-icon.png');
  });
});
