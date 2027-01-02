// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { usePageToolbar } from '@/contexts/PageToolbarContext';
import * as React from 'react';
import { createPortal } from 'react-dom';

/**
 * The buttons and filters of a page. The toolbar of the Dagu Desktop window
 * takes them. In a browser they stay in place, in an element with className
 * if it is given.
 */
export function PageControls({
  className,
  children,
}: {
  className?: string;
  children: React.ReactNode;
}): React.ReactElement {
  const controls = usePageToolbar()?.controls;
  if (controls) return createPortal(children, controls);
  return className ? (
    <div className={className}>{children}</div>
  ) : (
    <>{children}</>
  );
}
