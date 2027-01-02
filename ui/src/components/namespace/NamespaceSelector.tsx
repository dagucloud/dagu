// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useNavigate } from 'react-router-dom';
import { Folders, Plus, Settings } from 'lucide-react';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useIsAdmin } from '@/contexts/AuthContext';
import { usePageLeaveGuard, useNamespaces } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import { findNamespace } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import { CreateNamespaceDialog } from './NamespaceDialogs';
import { useSwitchNamespace } from './useSwitchNamespace';

type Props = {
  collapsed?: boolean;
  /** The sidebar, or the top bar of a window too narrow for the sidebar. */
  variant?: 'sidebar' | 'header';
  /** Called when an item opens another page, as to close the menu it is in. */
  onNavigate?: () => void;
};

const NAMESPACES_PATH = '/namespaces';
// The values of the admin's items. A namespace name starts with a letter or
// digit, so neither names a namespace.
const NEW_NAMESPACE = ':new';
const MANAGE_NAMESPACES = ':manage';

// A word starts with a letter or digit, and keeps the marks of its letters.
const WORD = /[\p{L}\p{N}][\p{L}\p{M}\p{N}]*/gu;
// A letter with the marks that follow it, such as an accent or a vowel sign.
const LETTER = /\P{M}\p{M}*/gu;

/**
 * Up to two letters that stand for a namespace name in the icon rail: the
 * first letters of its first two words, or the first two of a single word.
 */
function initials(name: string): string {
  // Upper case first, since a letter such as ß becomes two.
  const words = name.toLocaleUpperCase().match(WORD) ?? [];
  const letters =
    words.length > 1
      ? words.slice(0, 2).map((word) => word.match(LETTER)?.[0] ?? '')
      : (words[0]?.match(LETTER) ?? []).slice(0, 2);
  return letters.join('');
}

/**
 * The selector of the namespace the pages show. It lists the namespaces the user
 * can see by display name, and shows only when there is more than one. An
 * admin always has it, with items to create a namespace and to open the
 * namespaces page. The expanded sidebar says why when the list fails or holds
 * none.
 */
export function NamespaceSelector({
  collapsed = false,
  variant = 'sidebar',
  onNavigate,
}: Props): React.ReactElement | null {
  const { t } = useI18n();
  const isAdmin = useIsAdmin();
  const navigate = useNavigate();
  const { namespaces, namespace, loaded, error, refresh } = useNamespaces();
  const switchNamespace = useSwitchNamespace();
  const guardLeave = usePageLeaveGuard();
  const [creating, setCreating] = React.useState(false);
  // Whether the list is open.
  const open = React.useRef(false);
  // The admin's item chosen in the list. It runs once the list has closed
  // and given focus back to the selector, so that a dialog it opens keeps
  // the focus and gives it back there.
  const chosen = React.useRef<string | null>(null);
  // The namespace created here. The switch waits until the list read again
  // holds it, since the selection gives way to another namespace until then.
  const created = React.useRef<string | null>(null);
  const compact = collapsed || variant === 'header';

  React.useEffect(() => {
    const name = created.current;
    if (!name || !findNamespace(namespaces, name)) return;
    created.current = null;
    switchNamespace(name);
  }, [namespaces, switchNamespace]);

  const choose = (value: string) => {
    if (value !== NEW_NAMESPACE && value !== MANAGE_NAMESPACES) {
      switchNamespace(value);
      return;
    }
    // Typing on the closed selector picks an item without opening it; an
    // admin's item runs only from the open list.
    if (open.current) chosen.current = value;
  };
  const openChange = (next: boolean) => {
    open.current = next;
  };
  const runChosen = () => {
    const item = chosen.current;
    chosen.current = null;
    if (item === NEW_NAMESPACE) {
      setCreating(true);
    } else if (item === MANAGE_NAMESPACES) {
      // The page leaves, so a page with a draft asks first.
      guardLeave(() => {
        navigate(NAMESPACES_PATH);
        onNavigate?.();
      });
    }
  };

  // A node that lists no namespaces for the user serves its default namespace.
  if (!namespace) return null;
  if (error) {
    if (compact) return null;
    return (
      <div role="alert" className="px-2 text-xs text-destructive">
        {t('common.namespacesFailed', { message: error.message })}{' '}
        <button type="button" className="underline" onClick={refresh}>
          {t('common.retry')}
        </button>
      </div>
    );
  }
  if (loaded && namespaces.length === 0) {
    if (compact) return null;
    return (
      <p role="alert" className="px-2 text-xs text-muted-foreground">
        {t('common.noNamespaces')}
      </p>
    );
  }
  if (namespaces.length === 0 || (!isAdmin && namespaces.length === 1)) {
    return null;
  }

  const selected = namespaces.find((item) => item.name === namespace);
  const label = selected?.displayName ?? namespace;
  const options = (
    <SelectContent onCloseAutoFocus={runChosen}>
      {namespaces.map((item) => (
        <SelectItem key={item.name} value={item.name}>
          {item.displayName}
        </SelectItem>
      ))}
      {isAdmin && (
        <>
          <SelectSeparator />
          <SelectItem value={NEW_NAMESPACE}>
            <Plus />
            {t('common.newNamespace')}
          </SelectItem>
          <SelectItem value={MANAGE_NAMESPACES}>
            <Settings />
            {t('common.manageNamespaces')}
          </SelectItem>
        </>
      )}
    </SelectContent>
  );
  const dialog = isAdmin && (
    <CreateNamespaceDialog
      open={creating}
      namespaces={namespaces}
      onClose={() => setCreating(false)}
      onCreated={(next) => {
        setCreating(false);
        created.current = next.name;
        refresh();
      }}
    />
  );
  if (variant === 'header') {
    return (
      <>
        <Select
          value={namespace}
          onValueChange={choose}
          onOpenChange={openChange}
        >
          <SelectTrigger
            aria-label={t('common.namespace')}
            title={label}
            className="h-7 max-w-full gap-1 border-transparent bg-transparent px-1.5 text-xs text-inherit shadow-none hover:border-transparent hover:bg-muted"
          >
            <Folders size={14} className="text-current" />
            <span className="min-w-0 truncate">
              <SelectValue>{label}</SelectValue>
            </span>
          </SelectTrigger>
          {options}
        </Select>
        {dialog}
      </>
    );
  }
  return (
    <div className="px-1">
      <Select
        value={namespace}
        onValueChange={choose}
        onOpenChange={openChange}
      >
        <SelectTrigger
          aria-label={t('common.namespace')}
          className={cn(
            'h-9 desktop:h-7 text-xs text-sidebar-foreground rounded-md',
            collapsed
              ? 'w-9 justify-center px-0 bg-transparent border-transparent hover:bg-sidebar-hover [&>svg:last-child]:hidden'
              : 'w-full bg-sidebar-hover border-sidebar-border hover:bg-sidebar-active'
          )}
          title={collapsed ? label : undefined}
        >
          {collapsed ? (
            <span className="flex size-6 items-center justify-center rounded-md bg-sidebar-active text-[10px] font-semibold leading-none">
              {initials(label) || initials(namespace)}
            </span>
          ) : (
            <div className="flex items-center gap-2 min-w-0">
              <Folders size={18} className="flex-shrink-0" />
              <span className="overflow-hidden whitespace-nowrap min-w-0 max-w-[150px]">
                <SelectValue>{label}</SelectValue>
              </span>
            </div>
          )}
        </SelectTrigger>
        {options}
      </Select>
      {dialog}
    </div>
  );
}
