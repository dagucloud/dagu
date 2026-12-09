// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

type OutputValue = components['schemas']['StepOutputValue'];

/** Never infer links from unmarked output values. */
export function stepOutputHref(output: OutputValue): string | undefined {
  const { value } = output;
  if (!output.link || output.truncated || value.includes('*******')) return;
  // Do not let the browser repair incomplete URLs, remove whitespace, or
  // reinterpret backslashes as delimiters.
  const authority = /^https?:\/\/([^/?#]+)/i.exec(value)?.[1];
  if (!authority || authority.includes('@') || /[\s\\]/.test(value)) return;
  if (Array.from(value).some((c) => c.charCodeAt(0) < 32 || c.charCodeAt(0) === 127)) return;
  if (/%(?![0-9a-f]{2})/i.test(value)) return;
  try {
    const url = new URL(value);
    if (
      (url.protocol === 'https:' || url.protocol === 'http:') &&
      url.hostname &&
      !url.username &&
      !url.password
    ) {
      return url.href;
    }
  } catch {
    // Invalid URL: retain the ordinary output display.
  }
}
