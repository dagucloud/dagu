// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { getDefaultRegistry } from '@rjsf/core';
import type { FieldPathId, FieldProps } from '@rjsf/utils';
import type { ReactElement } from 'react';

const RjsfObjectField = getDefaultRegistry().fields.ObjectField!;

/**
 * rjsf's object field, except that a map whose last key is removed
 * becomes absent rather than `{}`, as a map of strings does in the
 * KeyValue field.
 */
export function ObjectField(props: FieldProps): ReactElement {
  const { formData, fieldPathId, onChange } = props;
  // rjsf passes the path of an anyOf or oneOf object to its keys this way.
  const own: FieldPathId = props.childFieldPathId ?? fieldPathId;
  const keys =
    typeof formData === 'object' && formData !== null
      ? Object.keys(formData)
      : [];
  return (
    <RjsfObjectField
      {...props}
      onChange={(value, path, ...rest) => {
        // rjsf removes a key of this map with a symbol at the key's path.
        const removesLast =
          typeof value === 'symbol' &&
          path.length === own.path.length + 1 &&
          keys.length === 1 &&
          keys[0] === path[path.length - 1];
        if (removesLast) {
          onChange(undefined, own.path, ...rest);
        } else {
          onChange(value, path, ...rest);
        }
      }}
    />
  );
}
