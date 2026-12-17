// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { memo } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { SLOT_FOCUS } from '../aiSlots';
import { useCanvasActions } from '../context';
import type { NodeProps } from '../engine';
import { LinkButton } from '../LinkButton';
import type { StepFlowNode } from '../types';

/**
 * The small round "+" of a Tools or Skills slot with no entry. A click opens
 * the section of the slot in the form of the step, with the control that
 * adds an entry focused: the form is the only place to pick one. It is
 * disabled while the canvas cannot edit, as when a YAML error freezes it,
 * and keeps its place.
 */
function AddSubNodeComponent({ data }: NodeProps<StepFlowNode>) {
  const { ts } = useI18n();
  const { editable, onCommand } = useCanvasActions();
  const { node } = data;
  const sub = node.sub;
  if (!sub || sub.slot === 'model') return null;
  const label =
    sub.slot === 'tools'
      ? ts('Add a tool to {step}', { step: node.label })
      : ts('Add a skill to {step}', { step: node.label });
  return (
    <div
      data-testid={`ve-canvas-node-${node.key}`}
      data-shape="add"
      data-slot={sub.slot}
      className="flex h-full w-full items-center justify-center"
    >
      <LinkButton
        kind="add"
        aria-label={label}
        title={label}
        disabled={!editable}
        className="disabled:opacity-50"
        onClick={() =>
          onCommand({
            kind: 'openInspector',
            step: sub.owner,
            focus: SLOT_FOCUS[sub.slot],
          })
        }
      />
    </div>
  );
}

export const AddSubNode = memo(AddSubNodeComponent);
