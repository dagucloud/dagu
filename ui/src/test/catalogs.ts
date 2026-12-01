// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { beforeAll } from 'vitest';
import { loadStaticMessages } from '@/i18n/translateStatic';

/**
 * Loads the catalog of each translated locale before the tests of the file,
 * as the app has loaded the catalog of its locale once its first render
 * runs. A file that renders a translated locale calls it.
 */
export function preloadStaticCatalogs(): void {
  beforeAll(async () => {
    await Promise.all([
      loadStaticMessages('zh-CN'),
      loadStaticMessages('ja'),
      loadStaticMessages('de'),
      loadStaticMessages('fr'),
    ]);
  });
}
