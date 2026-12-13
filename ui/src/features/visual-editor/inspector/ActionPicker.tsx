// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import type { ActionCatalogEntry } from '../contracts';
import { searchCatalog } from './catalogSearch';
import { SearchPicker } from './SearchPicker';

export interface ActionPickerProps {
  catalog: ActionCatalogEntry[];
  /** Name of the current entry: an action name, or `run`. */
  current: string;
  disabled: boolean;
  onPick(entry: ActionCatalogEntry): void;
}

/**
 * Button with the current action; it opens a search box and a list of the
 * catalog entries.
 */
export function ActionPicker({
  catalog,
  current,
  disabled,
  onPick,
}: ActionPickerProps): ReactElement {
  const { ts } = useI18n();
  const entry = catalog.find((item) => item.name === current);

  return (
    <SearchPicker
      label={{ text: ts('Change the action') }}
      value={
        <>
          <span className="truncate font-medium text-foreground">
            {entry?.title ?? current}
          </span>
          <span className="truncate font-mono text-muted-foreground">
            {current}
          </span>
        </>
      }
      disabled={disabled}
      searchLabel={ts('Search actions')}
      listLabel={ts('Actions')}
      search={(query) => searchCatalog(catalog, query)}
      rowKey={(item) => item.name}
      renderRow={(item) => (
        <>
          <span className="text-foreground">{item.title}</span>
          <span className="truncate font-mono text-muted-foreground">
            {item.name}
          </span>
        </>
      )}
      isCurrent={(item) => item.name === current}
      onPick={onPick}
      rowClassName="py-0.5"
      noMatch={<I18nText text="No matching actions" />}
    />
  );
}
