// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { InlineLoadError } from '@/components/PageStates';
import { useI18n } from '@/i18n/I18nProvider';
import { isNoAnswer } from './hosts';

/**
 * The error of a read of the sandboxes of the host called host: that its
 * worker did not answer in time, or else what the server says.
 */
export function HostLoadError({
  error,
  host,
  onRetry,
}: {
  error: unknown;
  host: string;
  onRetry: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const shown = isNoAnswer(error)
    ? { message: ts('{host} did not answer in time.', { host }) }
    : error;
  return <InlineLoadError error={shown} onRetry={onRetry} />;
}
