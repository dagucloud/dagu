// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Label } from '@/components/ui/label';
import { I18nText } from '@/i18n/I18nText';
import React from 'react';

/** A labeled input of an inventory or node form. */
export function Field({
  label,
  className,
  children,
}: {
  label: string;
  className?: string;
  children: React.ReactElement;
}): React.ReactElement {
  const id = `inventory-${label.toLowerCase().replace(/\s+/g, '-')}`;
  return (
    <div className={className}>
      <Label htmlFor={id} className="mb-1 block text-xs">
        <I18nText text={label} />
      </Label>
      {React.cloneElement(children as React.ReactElement<{ id?: string }>, {
        id,
      })}
    </div>
  );
}

/** How a node signs in when neither it nor its inventory sets a key or a
 * password. It spans both columns of a form's grid. */
export function CredentialsHint(): React.ReactElement {
  return (
    <p className="text-xs text-muted-foreground sm:col-span-2">
      <I18nText
        text={
          'A node with no key or password, of its own or from the inventory, signs in with the default keys in ~/.ssh, then the keys in ssh-agent, of the host that connects. A key file can be the .pub file of a key in ssh-agent.'
        }
      />
    </p>
  );
}
