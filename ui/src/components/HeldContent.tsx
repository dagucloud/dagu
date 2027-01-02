// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement, ReactNode } from 'react';
import { cn } from '@/lib/utils';

/**
 * Content that stays, out of reach, while the item that takes its place is
 * read (see useLastReady). It dims only once that read takes long.
 */
export function HeldContent({
  held,
  className,
  children,
}: {
  held: boolean;
  className?: string;
  children: ReactNode;
}): ReactElement {
  return (
    <div
      inert={held}
      aria-busy={held}
      className={cn(
        className,
        held && 'opacity-50 transition-opacity delay-300'
      )}
    >
      {children}
    </div>
  );
}
