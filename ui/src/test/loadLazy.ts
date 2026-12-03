// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act } from '@testing-library/react';

/**
 * Waits inside act for the module that a lazy component loads. React shows
 * the content of a Suspense boundary that showed its fallback at once
 * inside act, and up to 300 ms later outside it, which a findBy query would
 * wait for.
 */
export async function loadLazy(load: () => Promise<unknown>): Promise<void> {
  await act(async () => {
    await load();
  });
}
