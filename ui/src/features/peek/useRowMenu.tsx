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
 * the row opens and the name that it shows. In a browser a right-click keeps
 * the menu of the browser.
 */
export function useRowMenu(): {
  openRowMenu: (event: MouseEvent, target: PeekTarget, name: string) => void;
  rowMenu: ReactNode;
} {
  const { ts } = useI18n();
  const peekOrOpen = usePeekOrOpen();
  const [menu, setMenu] = useState<OpenMenu | null>(null);

  const openRowMenu = (event: MouseEvent, target: PeekTarget, name: string) => {
    if (!isDesktopSession()) return;
    event.preventDefault();
    setMenu({
      target,
      name,
      row: event.currentTarget as HTMLElement,
      x: event.clientX,
      y: event.clientY,
    });
  };

  const rowMenu = menu && (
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
