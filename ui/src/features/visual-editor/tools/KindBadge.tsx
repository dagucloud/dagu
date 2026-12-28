// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import { kindClasses, kindLabel, type ToolKind } from './kinds';

/** The label of a kind of tool on a chip in the colour of the kind. */
export function KindBadge({ kind }: { kind: ToolKind }): ReactElement {
  return (
    <span
      data-tool-kind={kind}
      className={cn(
        'shrink-0 rounded px-1 text-[10px] font-medium leading-4',
        kindClasses(kind)
      )}
    >
      <I18nText text={kindLabel(kind)} />
    </span>
  );
}
