// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { test as base } from '@playwright/test';
import { loadStack } from './e2e';

export { expect } from '@playwright/test';

/**
 * The test function of the E2E specs. The pages and API requests of a test go
 * to the stack of the worker that runs it.
 */
export const test = base.extend({
  // eslint-disable-next-line no-empty-pattern
  baseURL: async ({}, use) => {
    const stack = await loadStack();
    await use(stack.local.baseURL);
  },
  // A laptop opens the YAML and the Run panel of the workflow page until
  // the user closes them. The specs start from both closed; a spec of the
  // default starts from an empty storage.
  // eslint-disable-next-line no-empty-pattern
  storageState: async ({}, use) => {
    const stack = await loadStack();
    await use({
      cookies: [],
      origins: [
        {
          origin: new URL(stack.local.baseURL).origin,
          localStorage: [
            { name: 'dagu.workspace.dockOpen.v2', value: 'false' },
            { name: 'dagu.workspace.yamlPanelOpen', value: 'false' },
          ],
        },
      ],
    });
  },
});
