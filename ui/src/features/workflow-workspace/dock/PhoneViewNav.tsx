// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Activity, FileCode, Workflow, type LucideIcon } from 'lucide-react';
import { useLocation } from 'react-router-dom';
import { useCloseRightPanel } from '@/contexts/RightPanelContext';
import { useI18n } from '@/i18n/I18nProvider';
import { cn, FOCUS_RING } from '@/lib/utils';
import { useWorkspaceEditor } from '../canvas/WorkspaceEditorContext';
import { useWorkspaceUrl } from '../state/workspaceUrl';
import { DOCK_PANEL_ID } from './DockTabStrip';
import { useDock } from './DockContext';

type PhoneView = 'graph' | 'activity' | 'yaml';

function ViewButton({
  icon: Icon,
  label,
  active,
  disabled,
  onClick,
  ...aria
}: {
  icon: LucideIcon;
  label: string;
  active: boolean;
  disabled?: boolean;
  onClick(): void;
  'aria-pressed'?: boolean;
  'aria-expanded'?: boolean;
  'aria-controls'?: string;
}) {
  return (
    <button
      type="button"
      disabled={disabled}
      onClick={onClick}
      {...aria}
      className={cn(
        'relative flex min-w-0 flex-1 flex-col items-center justify-center gap-0.5 text-[11px] font-medium disabled:opacity-50',
        active ? 'text-foreground' : 'text-muted-foreground',
        FOCUS_RING
      )}
    >
      {active && (
        <span
          aria-hidden="true"
          className="absolute inset-x-6 top-0 h-0.5 rounded-full bg-primary"
        />
      )}
      <Icon className="size-5" aria-hidden="true" />
      <span className="truncate">{label}</span>
    </button>
  );
}

/**
 * The views of the workflow page on a phone, as the bar at the bottom of the
 * Run panel: the graph, the Activity panel at full height and the YAML. One
 * shows at a time. Activity is the toggle of the panel, as on a wider page:
 * a second tap goes back to the graph.
 */
export function PhoneViewNav() {
  const { ts } = useI18n();
  const dock = useDock();
  const [url, , readUrl, setParams] = useWorkspaceUrl();
  const { state } = useLocation();
  const { handle } = useWorkspaceEditor();
  const closePanel = useCloseRightPanel();
  const yamlOpen = url.ndv === 'docked';
  const view: PhoneView = dock.open ? 'activity' : yamlOpen ? 'yaml' : 'graph';

  // The YAML closes through ?ndv, the state of the panel. The view of a link
  // (?yaml, ?panel) opens once the editor has loaded, so a tap before that
  // drops it: it would cover the view that the tap chose.
  const closeLinked = () =>
    setParams({ ndv: null, yaml: null, panel: null }, { replace: true, state });
  const show = (next: PhoneView) => {
    if (next === 'activity') {
      if (!dock.open) closeLinked();
      dock.toggle();
      return;
    }
    if (dock.open) dock.toggle();
    if (next === 'yaml') {
      if (readUrl().ndv !== 'docked') handle?.toggleYaml(true);
      return;
    }
    // Graph always acts: a step panel or the Workflow panel can cover the
    // graph while it reads as the view.
    closeLinked();
    closePanel();
  };

  return (
    <nav
      aria-label={ts('Workflow views')}
      data-testid="ww-phone-nav"
      // 48px for the controls, and the bottom inset of the phone under them.
      className="flex h-[calc(3rem+env(safe-area-inset-bottom))] shrink-0 border-t border-border bg-card pb-[env(safe-area-inset-bottom)]"
    >
      <ViewButton
        icon={Workflow}
        label={ts('Graph')}
        active={view === 'graph'}
        aria-pressed={view === 'graph'}
        onClick={() => show('graph')}
      />
      <ViewButton
        icon={Activity}
        label={ts('Activity')}
        active={view === 'activity'}
        aria-expanded={dock.open}
        aria-controls={DOCK_PANEL_ID}
        onClick={() => show('activity')}
      />
      <ViewButton
        icon={FileCode}
        label={ts('YAML')}
        active={view === 'yaml'}
        aria-pressed={view === 'yaml'}
        disabled={!handle}
        onClick={() => show('yaml')}
      />
    </nav>
  );
}
