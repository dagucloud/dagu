// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { CopyButton } from '@/components/ui/copy-button';

/** A block of text to copy, such as commands or YAML. */
export function CopyableBlock({
  text,
  label,
}: {
  text: string;
  label: string;
}): React.ReactElement {
  return (
    <div className="flex min-w-0 items-start gap-1 rounded-md bg-muted px-2 py-1">
      <pre className="min-w-0 flex-1 overflow-x-auto whitespace-pre font-mono text-xs leading-relaxed">
        {text}
      </pre>
      <CopyButton text={text} size="sm" label={label} />
    </div>
  );
}
