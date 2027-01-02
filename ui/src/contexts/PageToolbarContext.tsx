// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { createContext, useContext } from 'react';

/** The elements of the toolbar over the page, each null until it exists. */
export interface PageToolbar {
  title: HTMLElement | null;
  controls: HTMLElement | null;
}

/** Holds the toolbar that Layout draws in the Dagu Desktop window. */
export const PageToolbarContext = createContext<PageToolbar | null>(null);

/** Returns the toolbar over the page, or null where there is none, as in a browser. */
export function usePageToolbar(): PageToolbar | null {
  return useContext(PageToolbarContext);
}
