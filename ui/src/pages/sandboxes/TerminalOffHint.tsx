// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { I18nTemplate } from '@/i18n/I18nTemplate';

/** Says how to turn on the web terminal, which a sandbox terminal needs. */
export function TerminalOffHint(): React.ReactElement {
  return (
    <I18nTemplate
      text="The web terminal is off. Set {setting} on the server to open terminals."
      values={{
        setting: <code className="text-xs">DAGU_TERMINAL_ENABLED=true</code>,
      }}
    />
  );
}
