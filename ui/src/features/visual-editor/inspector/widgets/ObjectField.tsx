// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getDefaultRegistry } from '@rjsf/core';
import type { FieldProps } from '@rjsf/utils';
import type { ReactElement } from 'react';
import type { InspectorFormContext } from './index';

const RjsfObjectField = getDefaultRegistry().fields.ObjectField!;

/**
 * rjsf's object field. At the root of the form, which every change passes,
 * it tells the owner of the form data (`InspectorFormContext`) of each map
 * row that the form removes and each list that it replaces, before rjsf
 * applies the change.
 */
export function ObjectField(props: FieldProps): ReactElement {
  const { fieldPathId, onChange, registry } = props;
  if (fieldPathId.path.length > 0) {
    return <RjsfObjectField {...props} />;
  }
  const owner = registry.formContext as
    | Partial<InspectorFormContext>
    | undefined;
  return (
    <RjsfObjectField
      {...props}
      onChange={(value, path, ...rest) => {
        // rjsf removes a map row with a symbol as the value at its path.
        if (typeof value === 'symbol') {
          owner?.removesRow?.(path);
        } else if (Array.isArray(value)) {
          owner?.replacesList?.(path);
        }
        onChange(value, path, ...rest);
      }}
    />
  );
}
