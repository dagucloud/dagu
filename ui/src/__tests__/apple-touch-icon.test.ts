// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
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

  it.each([
    ['webpack.prod.js', 'apple-touch-icon.png'],
    ['webpack.dev.js', 'assets/apple-touch-icon.png'],
  ])('ships the declared PNG in %s', (configFile, destination) => {
    // Webpack's esbuild plugin must use Node's globals, not jsdom's typed arrays.
    const patterns = JSON.parse(
      execFileSync(
        process.execPath,
        [
          '-e',
          `
      const config = require(process.argv[1]);
      console.log(JSON.stringify(config.plugins.flatMap(plugin => plugin.patterns ?? [])));
    `,
          resolve(ui, configFile),
        ],
        { encoding: 'utf8' }
      )
    );
    const icon = patterns.find(
      (pattern: { to?: string }) => pattern.to === destination
    );
    expect(icon).toBeDefined();
    const bytes = readFileSync(resolve(ui, icon.from));
    expect([...bytes.subarray(0, 8)]).toEqual([
      137, 80, 78, 71, 13, 10, 26, 10,
    ]);
    expect(bytes.readUInt32BE(16)).toBe(180);
    expect(bytes.readUInt32BE(20)).toBe(180);
  });
});
