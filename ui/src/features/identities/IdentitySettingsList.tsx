// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import {
  type IdentityTarget,
  SCOPE_TEXTS,
  SETTING_NAMES,
  settingText,
} from './settings';

/** The settings that identity gives, each with its name. */
export function IdentitySettingsList({
  identity,
}: {
  identity: IdentityTarget;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
      {SETTING_NAMES.map((name) => {
        const value = identity[name];
        if (!value) return null;
        return (
          <React.Fragment key={name}>
            <dt className="text-muted-foreground">
              {ts(settingText(name).label)}
            </dt>
            <dd className="min-w-0 break-all">
              {name === 'scope' && identity.scope
                ? ts(SCOPE_TEXTS[identity.scope]?.label ?? identity.scope)
                : value}
            </dd>
          </React.Fragment>
        );
      })}
    </dl>
  );
}
