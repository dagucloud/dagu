// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, type MouseEvent, type ReactNode } from 'react';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { useI18n } from '@/i18n/I18nProvider';
import { copyText } from '@/lib/clipboard';
import { needsNativeMenu } from '@/lib/desktopChrome';
import { isDesktopSession } from '@/lib/desktopSession';
import type { PeekTarget } from './peekParams';
import { usePeekOrOpen } from './usePeekOrOpen';

interface OpenMenu {
  target: PeekTarget;
  name: string;
  row: HTMLElement;
  x: number;
  y: number;
}

/**
 * The right-click menu of the rows of a list in the Dagu Desktop window. A
 * list renders rowMenu once and calls openRowMenu from each row, with what
 * the row opens and the name that it shows; it reports whether the menu
 * opened. In a browser, and on a field or selected text, a right-click keeps
 * the native menu.
 */
export function useRowMenu(): {
  openRowMenu: (event: MouseEvent, target: PeekTarget, name: string) => boolean;
  rowMenu: ReactNode;
} {
  const { ts } = useI18n();
  const peekOrOpen = usePeekOrOpen();
  const [menu, setMenu] = useState<OpenMenu | null>(null);

  const openRowMenu = (event: MouseEvent, target: PeekTarget, name: string) => {
    const row = event.currentTarget as HTMLElement;
    // React also sends the events of a dialog that the row opened.
    const inRow = row.contains(event.target as Node);
    if (!isDesktopSession() || !inRow || needsNativeMenu(event.target)) {
      return false;
    }
    event.preventDefault();
    setMenu({ target, name, row, x: event.clientX, y: event.clientY });
    return true;
  };

  // The menu goes with its row, and does not come back with the next rows.
  const rowMenu = menu?.row.isConnected && (
    // Not modal, so that a right-click on another row moves the menu there.
    <DropdownMenu
      key={`${menu.x},${menu.y}`}
      open
      modal={false}
      onOpenChange={(open) => !open && setMenu(null)}
    >
      <DropdownMenuTrigger asChild>
        <span
          aria-hidden
          className="pointer-events-none fixed"
          style={{ left: menu.x, top: menu.y }}
        />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="start"
        sideOffset={0}
        onCloseAutoFocus={() => {
          // The arrow keys go on from the row, unless the focus moved on.
          if (document.activeElement === document.body) menu.row.focus();
        }}
      >
        <DropdownMenuItem onSelect={() => peekOrOpen(menu.target)}>
          {ts('Open')}
        </DropdownMenuItem>
        <DropdownMenuItem
          onSelect={() => peekOrOpen(menu.target, { metaKey: true })}
        >
          {ts('Open in new window')}
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => void copyText(menu.name)}>
          {ts('Copy name')}
        </DropdownMenuItem>
        {menu.target.run !== undefined && (
          <DropdownMenuItem onSelect={() => void copyText(menu.target.run!)}>
            {ts('Copy run ID')}
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );

  return { openRowMenu, rowMenu };
}
