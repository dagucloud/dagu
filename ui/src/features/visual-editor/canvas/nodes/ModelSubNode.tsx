// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Bot } from 'lucide-react';
import { memo } from 'react';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { SLOT_FOCUS } from '../aiSlots';
import { useCanvasActions } from '../context';
import type { NodeProps } from '../engine';
import { SUB_COMPACT_SIZE, SUB_ICON_SIZE } from '../subRow';
import type { StepFlowNode } from '../types';
import { CARD_OUTLINE } from './NodeParts';

/**
 * The round Model node of a chat or agent step: the model, and under it the
 * model connection, else the provider. A compact canvas draws the icon
 * alone. A click opens the Model section of the form of the step.
 */
function ModelSubNodeComponent({ data }: NodeProps<StepFlowNode>) {
  const { ts } = useI18n();
  const { compact, onCommand } = useCanvasActions();
  const { node } = data;
  const sub = node.sub;
  if (!sub?.model) return null;
  const { name, via, more } = sub.model;
  const model = name || ts('No model');
  const shown = more > 0 ? `${model} +${more}` : model;
  const title = [shown, via].filter(Boolean).join('\n');
  const icon = compact ? SUB_COMPACT_SIZE : SUB_ICON_SIZE;
  return (
    <button
      type="button"
      data-testid={`ve-canvas-node-${node.key}`}
      data-shape="model"
      aria-label={ts('Model: {model}', {
        model: [shown, via].filter(Boolean).join(', '),
      })}
      title={title}
      onClick={() =>
        onCommand({
          kind: 'openInspector',
          step: sub.owner,
          focus: SLOT_FOCUS.model,
        })
      }
      className="nodrag nopan group flex h-full w-full cursor-pointer flex-col items-center text-card-foreground outline-none"
    >
      <span
        style={{ width: icon, height: icon }}
        className={cn(
          'flex shrink-0 items-center justify-center rounded-full bg-card text-muted-foreground group-hover:text-primary group-focus-visible:ring-2 group-focus-visible:ring-ring',
          CARD_OUTLINE
        )}
      >
        <Bot className={compact ? 'h-5 w-5' : 'h-6 w-6'} aria-hidden="true" />
      </span>
      {!compact && (
        <>
          <span
            className={cn(
              'mt-1 w-full truncate text-center text-xs font-medium leading-4',
              !name && 'text-muted-foreground'
            )}
          >
            {shown}
          </span>
          {via && (
            <span className="w-full truncate text-center text-[11px] leading-[14px] text-muted-foreground">
              {via}
            </span>
          )}
        </>
      )}
    </button>
  );
}

export const ModelSubNode = memo(ModelSubNodeComponent);
