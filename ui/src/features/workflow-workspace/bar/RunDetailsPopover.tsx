// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronDown, FileCode, Link2 } from 'lucide-react';
import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from 'react';
import { createPortal } from 'react-dom';
import { Button } from '@/components/ui/button';
import { CopyButton } from '@/components/ui/copy-button';
import { TokenCount } from '@/components/ui/token-count';
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip';
import { useI18n } from '@/i18n/I18nProvider';
import type { TokenUsage } from '@/lib/modelUsage';
import { runDisplayStatus } from '@/lib/runDisplayStatus';
import { cn, FOCUS_RING } from '@/lib/utils';
import type { ApiDAGRunDetails } from '../contracts';
import { useWorkspaceRun } from '../data';
import { useWorkspaceData } from '../data/context';
import { useIsServiceDag } from '../data/useServiceDag';
import { useDockCommands } from '../dock/DockContext';
import { useWorkspaceUrl } from '../state/workspaceUrl';
import { Z } from '../zLayers';
import {
  ConditionsSection,
  ParamsSection,
  ReusedSection,
  RunProgressSection,
  RunStatusSection,
  TestRunNote,
  UsageSection,
} from './RunDetailsParts';
import { useWorkflowShare } from './useWorkflowShare';

const PANEL_WIDTH = 384;
const MARGIN = 8;

/**
 * The content of the run details, in order: status, progress, model usage,
 * test run note, reused inputs, conditions, parameters. Each part shows only
 * when it applies. A last row shows the definition that the run used on the
 * canvas and copies a link to the run.
 */
export function RunDetailsContent({
  details,
  onClose,
}: {
  details: ApiDAGRunDetails;
  /** Called after an action that leaves the popover: Show log, Show run. */
  onClose?: () => void;
}) {
  const { ts } = useI18n();
  const run = useWorkspaceRun();
  const dock = useDockCommands();
  const { fileName } = useWorkspaceData('RunDetailsContent');
  const { getRunLink } = useWorkflowShare(fileName);
  const [url, setUrl] = useWorkspaceUrl();
  const showingRunDef = url.def === 'run';
  const service = useIsServiceDag();
  const display = runDisplayStatus(details, { service });
  // A run that never ends has no progress to show: its steps never all end.
  const showProgress = run.isActive && !display.healthy;
  return (
    <div className="min-w-0 space-y-3">
      <RunStatusSection
        details={details}
        onShowLog={() => {
          dock.setTab('log', { user: true });
          onClose?.();
        }}
      />
      {showProgress && <RunProgressSection details={details} />}
      <UsageSection
        details={details}
        onShowStep={(step) => {
          setUrl({ step }, { replace: true });
          dock.openStep(step, { keepTab: true });
          onClose?.();
        }}
      />
      <TestRunNote details={details} />
      <ReusedSection
        details={details}
        onShowRun={(runId) => {
          run.select(runId);
          onClose?.();
        }}
      />
      <ConditionsSection details={details} />
      {details.params && (
        <div className="min-w-0">
          <ParamsSection details={details} />
        </div>
      )}
      <div className="flex items-center gap-1 border-t border-border pt-2">
        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => {
            setUrl({ def: showingRunDef ? null : 'run' });
            onClose?.();
          }}
        >
          <FileCode aria-hidden="true" />
          {ts(
            showingRunDef
              ? 'Back to the current definition'
              : 'Show the definition of this run'
          )}
        </Button>
        <CopyButton
          size="sm"
          icon={Link2}
          className="ml-auto"
          text={() => getRunLink(details)}
          label={ts('Copy link to this run')}
          copiedLabel={ts('Link copied')}
        />
      </div>
    </div>
  );
}

/**
 * The panel with the details of the run that the bar does not show, under
 * the button that opens it. Esc and a pointer down outside close it, and the
 * focus returns to the button. The caller spreads `trigger` on its button and
 * renders `panel` after it.
 */
function useRunDetailsPanel(details: ApiDAGRunDetails) {
  const { ts } = useI18n();
  const panelId = useId();
  const [open, setOpen] = useState(false);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);
  const close = useCallback(() => setOpen(false), []);

  useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      const rect = buttonRef.current?.getBoundingClientRect();
      if (!rect) return;
      const width = Math.min(PANEL_WIDTH, window.innerWidth - 2 * MARGIN);
      setPos({
        top: rect.bottom + 4,
        left: Math.max(
          MARGIN,
          Math.min(rect.right - width, window.innerWidth - width - MARGIN)
        ),
      });
    };
    place();
    window.addEventListener('resize', place);
    return () => window.removeEventListener('resize', place);
  }, [open]);

  // The focus moves into the dialog, so that the keyboard reads it.
  useEffect(() => {
    if (open) panelRef.current?.focus();
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: Event) => {
      const target = event.target as Node;
      if (
        panelRef.current?.contains(target) ||
        buttonRef.current?.contains(target)
      ) {
        return;
      }
      setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      // Esc closes the panel only: the canvas keeps its selection.
      event.stopPropagation();
      setOpen(false);
      buttonRef.current?.focus();
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown, true);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown, true);
    };
  }, [open]);

  const trigger = {
    ref: buttonRef,
    type: 'button',
    'aria-haspopup': 'dialog',
    'aria-expanded': open,
    'aria-controls': open ? panelId : undefined,
    onClick: () => setOpen((value) => !value),
  } as const;
  const panel =
    open &&
    createPortal(
      <div
        ref={panelRef}
        id={panelId}
        role="dialog"
        tabIndex={-1}
        aria-label={ts('Run details')}
        data-testid="ww-run-details-panel"
        className={cn(
          'fixed w-[min(24rem,calc(100vw-1rem))] max-h-[70vh] overflow-y-auto rounded-lg border border-border bg-popover p-3 text-left text-xs text-popover-foreground shadow-lg outline-none',
          Z.menu
        )}
        style={pos ?? { top: 0, left: 0, visibility: 'hidden' }}
      >
        <RunDetailsContent details={details} onClose={close} />
      </div>,
      document.body
    );
  return { open, trigger, panel };
}

/** The tokens of the run in the bar; a click opens the run details. */
export function RunTokensButton({
  details,
  usage,
}: {
  details: ApiDAGRunDetails;
  usage: TokenUsage;
}) {
  const { trigger, panel } = useRunDetailsPanel(details);
  return (
    <>
      <button
        {...trigger}
        data-testid="ww-run-tokens"
        className={cn(
          'rounded-sm underline-offset-2 hover:underline',
          FOCUS_RING
        )}
      >
        <TokenCount tokens={usage.tokens} missing={usage.missing} unit="word" />
      </button>
      {panel}
    </>
  );
}

/**
 * The Run details button of the compact run identity. The slot has the size
 * of the button, so the chip keeps its width. A click opens the details of
 * the run. The tooltip shows on keyboard focus only.
 */
export function RunDetailsButton({
  details,
  compact = false,
  className,
}: {
  details: ApiDAGRunDetails;
  /** The button of the compact identity: the chip and it are both in the DOM. */
  compact?: boolean;
  /** Classes of the slot, such as its place in the flex row of the chip. */
  className?: string;
}) {
  const { ts } = useI18n();
  const { open, trigger, panel } = useRunDetailsPanel(details);
  const [tipOpen, setTipOpen] = useState(false);
  // A pointer down before the focus says that the focus is not the keyboard's.
  const pointerRef = useRef(false);
  const prefix = compact ? 'ww-bar-compact-details' : 'ww-run-details';
  const label = ts('Run details');
  return (
    <span
      data-testid={`${prefix}-slot`}
      className={cn(
        'inline-flex size-7 shrink-0 items-center justify-center',
        className
      )}
    >
      <Tooltip open={tipOpen && !open}>
        <TooltipTrigger asChild>
          <Button
            {...trigger}
            variant="ghost"
            size="icon-sm"
            data-testid={prefix}
            aria-label={label}
            className={cn('[&_svg]:size-4', FOCUS_RING)}
            onPointerDown={() => {
              pointerRef.current = true;
            }}
            onFocus={() => setTipOpen(!pointerRef.current)}
            onBlur={() => {
              pointerRef.current = false;
              setTipOpen(false);
            }}
          >
            <ChevronDown aria-hidden="true" />
          </Button>
        </TooltipTrigger>
        <TooltipContent side="bottom">{label}</TooltipContent>
      </Tooltip>
      {panel}
    </span>
  );
}
