// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { RadioItem } from '@radix-ui/react-dropdown-menu';
import { List, Workflow } from 'lucide-react';
import type { ReactElement } from 'react';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

export interface DocumentChoice {
  value: string;
  label: string;
  /** The parent workflow of the file; the others are its child workflows. */
  parent?: boolean;
}

export function DocumentPicker({
  value,
  onChange,
  documents,
}: {
  value: string;
  onChange(value: string): void;
  documents: DocumentChoice[];
}): ReactElement {
  const { ts } = useI18n();
  const label = documents.find((document) => document.value === value)?.label;
  const listLabel = ts('DAG list');

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label={label ? `${listLabel}: ${label}` : listLabel}
          title={label || listLabel}
          className="pointer-events-auto flex h-7 min-w-0 max-w-[min(36vw,14rem)] border border-border bg-card/90 text-xs items-center gap-1.5 rounded px-2 text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
        >
          <List className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span className="truncate">{label || listLabel}</span>
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="max-h-(--radix-dropdown-menu-content-available-height) max-w-[min(24rem,calc(100vw-1rem))] overflow-y-auto"
      >
        <DropdownMenuRadioGroup value={value} onValueChange={onChange}>
          {documents.map((document) => (
            <RadioItem
              key={document.value}
              value={document.value}
              textValue={document.label}
              className={cn(
                'relative flex cursor-default select-none items-start rounded-sm py-1.5 pl-8 pr-2 text-sm outline-none focus:bg-accent focus:text-accent-foreground data-[state=checked]:bg-muted data-[state=checked]:font-medium',
                document.parent && 'mb-1 border-b border-border'
              )}
            >
              {!document.parent && (
                <Workflow
                  className="absolute left-2 top-2 size-4"
                  aria-hidden="true"
                />
              )}
              <span className="min-w-0 wrap-anywhere">{document.label}</span>
              {document.parent && (
                <span className="ml-2 shrink-0 text-muted-foreground">
                  {ts('(Parent)')}
                </span>
              )}
            </RadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
