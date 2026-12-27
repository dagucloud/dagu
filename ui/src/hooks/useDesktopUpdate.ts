// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The update of Dagu Desktop, for the pages of its window.
 *
 * @module hooks
 */
import { useSyncExternalStore } from 'react';
import { desktopBridge, type DesktopUpdate } from '@/lib/desktopSession';

function follow(listener: () => void): () => void {
  return desktopBridge()?.followUpdate?.(listener) ?? (() => {});
}

/**
 * Returns the status of the app's update and follows it. It is undefined
 * outside the window, in an app that does not tell it, and until the app
 * first does.
 */
export function useDesktopUpdate(): DesktopUpdate | undefined {
  return useSyncExternalStore(follow, () => desktopBridge()?.update);
}
