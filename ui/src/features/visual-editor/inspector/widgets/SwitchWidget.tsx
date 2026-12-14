// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { WidgetProps } from '@rjsf/utils';
import type { ReactElement } from 'react';
import { Switch } from '@/components/ui/switch';
import { I18nText } from '@/i18n/I18nText';

/**
 * The `ui:options` key of a switch whose value only the YAML editor edits,
 * such as one that a merge key gives.
 */
export const YAML_ONLY_OPTION = 'yamlOnly';

/**
 * A switch for a boolean. It writes the value either way, so that off
 * overrides a true that a merge key gives. With `YAML_ONLY_OPTION` it
 * says to edit the value in YAML.
 */
export function SwitchWidget({
  id,
  value,
  disabled,
  readonly,
  options,
  onChange,
}: WidgetProps): ReactElement {
  if (options[YAML_ONLY_OPTION]) {
    return (
      <p className="text-xs text-muted-foreground">
        <I18nText text="Edit this in YAML" />
      </p>
    );
  }
  return (
    <Switch
      id={id}
      checked={value === true}
      disabled={disabled || readonly}
      onCheckedChange={(on) => onChange(on)}
    />
  );
}
