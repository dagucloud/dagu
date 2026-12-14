// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { WidgetProps } from '@rjsf/utils';
import type { ReactElement } from 'react';
import { Switch } from '@/components/ui/switch';

/**
 * A switch for a boolean. It writes the value either way, so that off
 * overrides a true that a merge key gives.
 */
export function SwitchWidget({
  id,
  value,
  disabled,
  readonly,
  onChange,
}: WidgetProps): ReactElement {
  return (
    <Switch
      id={id}
      checked={value === true}
      disabled={disabled || readonly}
      onCheckedChange={(on) => onChange(on)}
    />
  );
}
