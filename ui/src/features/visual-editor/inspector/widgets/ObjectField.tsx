// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getDefaultRegistry } from '@rjsf/core';
import type { FieldProps } from '@rjsf/utils';
import type { ReactElement } from 'react';
import type { InspectorFormContext } from './index';

const RjsfObjectField = getDefaultRegistry().fields.ObjectField!;

/**
 * rjsf's object field. At the root of the form, which every change passes,
 * it tells the owner of the form data of each change before rjsf applies
 * it (`InspectorFormContext.changesAt`).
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
        owner?.changesAt?.(path, typeof value === 'symbol');
        onChange(value, path, ...rest);
      }}
    />
  );
}
