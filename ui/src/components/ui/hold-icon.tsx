// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Pause } from 'lucide-react';

/**
 * The mark of a hold: two solid bars. The outline of the icon blurs at the
 * size of a badge on a zoomed-out canvas.
 */
export function HoldIcon({ className }: { className?: string }) {
  return (
    <Pause
      aria-hidden="true"
      className={className}
      fill="currentColor"
      strokeWidth={1}
    />
  );
}
