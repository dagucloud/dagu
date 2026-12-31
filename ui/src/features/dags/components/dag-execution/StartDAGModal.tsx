// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Alert, AlertDescription } from '@/components/ui/alert';
import { AutocompleteInput } from '@/components/ui/autocomplete-input';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import {
  AlertTriangle,
  ListPlus,
  Maximize2,
  Minimize2,
  Play,
  X,
} from 'lucide-react';
import React from 'react';

import { components, RuntimeProfileStatus } from '../../../../api/v1/schema';
import { DAGParamsFields, useDAGParamsForm } from './DAGParamsForm';
import { SlotDatesPreview } from './SlotDatesPreview';
import TargetNodesField from './TargetNodesField';
import type { StartRequest } from './startRequest';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';

type DAGLike =
  | components['schemas']['DAG']
  | components['schemas']['DAGDetails'];

const NO_PARAM_HINTS: Record<string, string> = {};

type Props = {
  visible: boolean;
  dag?: DAGLike;
  /** The DAG's file, which previews the dates of the chosen slot. */
  fileName?: string;
  loadError?: string | null;
  dismissModal: () => void;
  onSubmit: (request: StartRequest) => Promise<void> | void;
  action?: 'start' | 'enqueue';
  profiles?: components['schemas']['RuntimeProfileResponse'][];
  defaultProfile?: string;
};

const DAG_DEFAULT_PROFILE_VALUE = '__dag_default__';
const NO_PROFILE_VALUE = '__none__';
const NO_SLOT_VALUE = '__no_slot__';
const OTHER_SLOT_VALUE = '__other_slot__';
// The nodes the Node field suggests at a time.
const NODE_SUGGESTION_COUNT = 20;
// How long the Node field waits after a keystroke before it reads nodes.
const NODE_SEARCH_DELAY_MS = 250;

type RecentFire = components['schemas']['RecentFire'];

// formatRecentFire shows a fire in the zone of its schedule, as the API
// returns it, e.g. "2026-11-11 02:00 (Asia/Tokyo)".
function formatRecentFire(fire: RecentFire): string {
  return `${fire.time.slice(0, 10)} ${fire.time.slice(11, 16)} (${fire.timezone})`;
}

function profileOverrideForSelection(
  selection: string,
  hasDefaultProfile: boolean
): string | undefined {
  if (selection === DAG_DEFAULT_PROFILE_VALUE) {
    return undefined;
  }
  if (selection === NO_PROFILE_VALUE) {
    return hasDefaultProfile ? '' : undefined;
  }
  return selection;
}

/**
 * The node a node: required DAG runs bound to (RFC 013 §Narrowing a run).
 * With `suggest`, it suggests the enabled nodes of this server's inventory
 * whose names contain the typed text; the server checks the name the run
 * starts with.
 */
function BoundNodeField({
  value,
  onValueChange,
  onEnterPress,
  disabled,
  suggest,
}: {
  value: string;
  onValueChange: (value: string) => void;
  onEnterPress: () => void;
  disabled: boolean;
  suggest: boolean;
}) {
  const name = useDebouncedValue(value.trim(), NODE_SEARCH_DELAY_MS);
  const { data } = useQuery(
    '/nodes',
    suggest
      ? {
          params: {
            query: { name: name || undefined, perPage: NODE_SUGGESTION_COUNT },
          },
        }
      : null
  );
  // A disabled node and an offline worker node fail a bound run, so they
  // are not suggested. An online worker node is, and the run runs on that
  // worker. Only worker nodes set online.
  const suggestions = React.useMemo(
    () =>
      (data?.nodes ?? [])
        .filter((node) => !node.disabled && node.online !== false)
        .map((node) => node.name),
    [data]
  );
  return (
    <div className="space-y-1.5 sm:col-span-full sm:max-w-sm">
      <Label htmlFor="bound-node">
        <I18nText text={'Node'} />
      </Label>
      <I18nProps>
        <AutocompleteInput
          id="bound-node"
          aria-label="Node"
          placeholder="Search by name..."
          value={value}
          onValueChange={onValueChange}
          onEnterPress={onEnterPress}
          suggestions={suggestions}
          disabled={disabled}
          className="h-7 px-2"
        />
      </I18nProps>
      <p className="text-xs text-muted-foreground">
        <I18nText text={'This workflow runs bound to one node.'} />
      </p>
    </div>
  );
}

function StartDAGModal({
  visible,
  dag,
  fileName,
  loadError,
  dismissModal,
  onSubmit,
  action,
  profiles = [],
  defaultProfile = '',
}: Props) {
  const { ts } = useI18n();
  const canUseProtectedProfiles = useIsAdmin();
  const dagDetails = dag as components['schemas']['DAGDetails'] | undefined;
  const paramsForm = useDAGParamsForm(dag, visible);
  const [submitError, setSubmitError] = React.useState<string | null>(null);
  const [submitting, setSubmitting] = React.useState(false);
  const [dagRunId, setDAGRunId] = React.useState('');
  const [profileSelection, setProfileSelection] = React.useState(
    defaultProfile ? DAG_DEFAULT_PROFILE_VALUE : NO_PROFILE_VALUE
  );
  const [isFullscreen, setIsFullscreen] = React.useState(false);
  const forceEnqueue = action === 'enqueue';
  // A run waits in the queue unless the user unchecks Enqueue.
  const [enqueue, setEnqueue] = React.useState(true);
  const [noReuse, setNoReuse] = React.useState(false);
  const [slotSelection, setSlotSelection] = React.useState(NO_SLOT_VALUE);
  const [customSlot, setCustomSlot] = React.useState('');
  // The node a node: required DAG runs bound to.
  const [boundNode, setBoundNode] = React.useState('');
  // The nodes the run is limited to, or undefined for a run with no limit.
  const [targetNodes, setTargetNodes] = React.useState<string[]>();
  const canTargetNodes = dagDetails?.canTargetNodes ?? false;
  const nodeRequired = dagDetails?.nodeRequired ?? false;
  const remoteNode = useRemoteNode();
  const isLocal = remoteNode === 'local';
  // Any DAG with a dag.run step can take a limit, so the field is left out
  // where this server lists no node. The nodes of a remote server are unknown.
  const { data: nodeList, error: nodesError } = useQuery(
    '/nodes',
    visible && canTargetNodes && isLocal
      ? { params: { query: { perPage: 1 } } }
      : null
  );
  const showTargetNodes =
    canTargetNodes &&
    (!isLocal || !!nodesError || (nodeList?.nodeCount ?? 0) > 0);
  // The preview is read only for a DAG that declares dates.
  const showDatesPreview =
    !!fileName && (dagDetails?.dateNames?.length ?? 0) > 0;
  // The reason the chosen slot's dates cannot resolve, as the preview last
  // reported it. It holds the start only while the preview is shown.
  const [previewBlock, setPreviewBlock] = React.useState<string | null>(null);
  const datesBlocked = showDatesPreview ? previewBlock : null;
  // The values params take from the slot, shown as their placeholders: the
  // param's eval still decides its value when the run starts.
  const [previewParams, setPreviewParams] =
    React.useState<Record<string, string>>(NO_PARAM_HINTS);
  const paramHints = showDatesPreview ? previewParams : NO_PARAM_HINTS;
  const previewSlot =
    slotSelection === OTHER_SLOT_VALUE
      ? customSlot.trim() || undefined
      : slotSelection === NO_SLOT_VALUE
        ? undefined
        : slotSelection;
  const recentFires = React.useMemo(
    () => dagDetails?.recentFires ?? [],
    [dagDetails]
  );
  const isBuild = dagDetails?.type === 'build';
  const activeProfiles = React.useMemo(
    () =>
      profiles.filter(
        (profile) => profile.status === RuntimeProfileStatus.active
      ),
    [profiles]
  );
  const hasDefaultProfile = defaultProfile !== '';
  // The listed slots come from the DAG's default profile. Another profile
  // can have schedules of its own, which decide the run's window.
  const defaultProfileName = defaultProfile ?? '';
  const selectedProfileName =
    profileSelection === DAG_DEFAULT_PROFILE_VALUE
      ? defaultProfileName
      : profileSelection === NO_PROFILE_VALUE
        ? ''
        : profileSelection;
  const slotsFollowOtherProfile =
    recentFires.length > 0 && selectedProfileName !== defaultProfileName;
  const showProfileSelector = hasDefaultProfile || activeProfiles.length > 0;
  const parameterCount = paramsForm.count;

  React.useEffect(() => {
    if (visible) {
      setIsFullscreen(false);
    }
  }, [visible]);

  React.useEffect(() => {
    if (
      canUseProtectedProfiles ||
      profileSelection === '' ||
      profileSelection === DAG_DEFAULT_PROFILE_VALUE ||
      profileSelection === NO_PROFILE_VALUE
    ) {
      return;
    }
    const selectedProfile = activeProfiles.find(
      (profile) => profile.name === profileSelection
    );
    if (selectedProfile?.protected) {
      setProfileSelection(
        hasDefaultProfile ? DAG_DEFAULT_PROFILE_VALUE : NO_PROFILE_VALUE
      );
    }
  }, [
    activeProfiles,
    canUseProtectedProfiles,
    hasDefaultProfile,
    profileSelection,
  ]);

  const dagWithRunConfig = dag as DAGLike & {
    runConfig?: { disableRunIdEdit?: boolean };
  };

  const paramsReadOnly = paramsForm.locked;
  const runIdReadOnly = dagWithRunConfig?.runConfig?.disableRunIdEdit ?? false;
  const submitErrorRef = React.useRef<HTMLDivElement>(null);

  React.useEffect(() => {
    if (submitError) {
      submitErrorRef.current?.focus();
    }
  }, [submitError]);

  React.useEffect(() => {
    if (!visible) {
      return;
    }
    setSubmitError(null);
    setSubmitting(false);
    setDAGRunId('');
    setProfileSelection(
      defaultProfile ? DAG_DEFAULT_PROFILE_VALUE : NO_PROFILE_VALUE
    );
    setEnqueue(true);
    setNoReuse(false);
    setSlotSelection(NO_SLOT_VALUE);
    setCustomSlot('');
    setBoundNode('');
    setTargetNodes(undefined);
  }, [defaultProfile, visible]);

  const cancelButtonRef = React.useRef<HTMLButtonElement>(null);

  const handleSubmit = React.useCallback(async () => {
    if (!dag || !!loadError || submitting || !!datesBlocked) {
      return;
    }

    if (!paramsForm.validate()) {
      setSubmitError('Fix the highlighted parameter errors before submitting.');
      return;
    }
    const paramsPayload = paramsForm.serialize();

    let scheduleTime: string | undefined;
    if (slotSelection === OTHER_SLOT_VALUE) {
      scheduleTime = customSlot.trim();
      if (!scheduleTime) {
        setSubmitError('Enter the scheduled time, or choose None.');
        return;
      }
    } else if (slotSelection !== NO_SLOT_VALUE) {
      scheduleTime = slotSelection;
    }

    const node = boundNode.trim();
    if (targetNodes?.length === 0) {
      setSubmitError(ts('Select at least one node or turn off the limit.'));
      return;
    }
    if (nodeRequired && !node) {
      setSubmitError('Choose the node to run on.');
      return;
    }

    setSubmitting(true);
    setSubmitError(null);
    try {
      await onSubmit({
        params: paramsPayload,
        dagRunId: dagRunId || undefined,
        immediate: !enqueue,
        profile: profileOverrideForSelection(
          profileSelection,
          hasDefaultProfile
        ),
        noReuse: isBuild ? noReuse : undefined,
        scheduleTime,
        targetNodes: nodeRequired ? [node] : targetNodes,
      });
      dismissModal();
    } catch (error) {
      setSubmitError(
        error instanceof Error ? error.message : 'Failed to start DAG'
      );
    } finally {
      setSubmitting(false);
    }
  }, [
    boundNode,
    customSlot,
    dag,
    dagRunId,
    dismissModal,
    enqueue,
    hasDefaultProfile,
    loadError,
    isBuild,
    noReuse,
    nodeRequired,
    onSubmit,
    paramsForm,
    submitting,
    datesBlocked,
    profileSelection,
    slotSelection,
    targetNodes,
    ts,
  ]);

  React.useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      // A field that handles Enter itself, such as choosing a suggestion,
      // prevents its default. Safari sends the Enter that ends an IME
      // composition with keyCode 229 and isComposing false.
      if (
        !visible ||
        event.isComposing ||
        event.keyCode === 229 ||
        event.defaultPrevented
      ) {
        return;
      }

      if (event.key !== 'Enter') {
        return;
      }

      const activeElement = document.activeElement;
      if (activeElement === cancelButtonRef.current) {
        event.preventDefault();
        dismissModal();
        return;
      }
      if (activeElement instanceof HTMLButtonElement) {
        return;
      }
      if (activeElement instanceof HTMLTextAreaElement) {
        return;
      }
      if (
        activeElement instanceof HTMLInputElement ||
        activeElement instanceof HTMLSelectElement ||
        !activeElement
      ) {
        event.preventDefault();
        void handleSubmit();
      }
    };

    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [dismissModal, handleSubmit, visible]);

  // Without a note, an error or a parameter, the body would be an empty band.
  const hasBody =
    showTargetNodes ||
    isFullscreen ||
    paramsReadOnly ||
    runIdReadOnly ||
    !!loadError ||
    !!submitError ||
    parameterCount > 0;

  return (
    <Dialog open={visible} onOpenChange={(open) => !open && dismissModal()}>
      <DialogContent
        fullscreen={isFullscreen}
        className={
          isFullscreen
            ? 'flex flex-col'
            : 'flex max-h-[90dvh] flex-col gap-0 overflow-hidden p-0 sm:max-w-[760px] max-sm:left-0 max-sm:top-0 max-sm:h-[100dvh] max-sm:max-h-[100dvh] max-sm:max-w-none max-sm:translate-x-0 max-sm:translate-y-0 max-sm:rounded-none'
        }
      >
        <DialogHeader className="min-h-12 shrink-0 border-b border-border px-6 py-3 pr-24">
          <DialogTitle>
            {forceEnqueue ? (
              <I18nText text={'Enqueue workflow'} />
            ) : (
              <I18nText text={'Start workflow'} />
            )}
          </DialogTitle>
          <DialogDescription className="sr-only">
            <I18nText text={'Configure the DAG run before submitting it.'} />
          </DialogDescription>
        </DialogHeader>

        <I18nProps>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            className="absolute right-12 top-3 hidden sm:inline-flex"
            aria-label={isFullscreen ? 'Restore dialog' : 'Maximize dialog'}
            aria-pressed={isFullscreen}
            onClick={() => setIsFullscreen((current) => !current)}
          >
            {isFullscreen ? <Minimize2 /> : <Maximize2 />}
          </Button>
        </I18nProps>

        <I18nProps>
          <fieldset
            aria-label="Run settings"
            className="shrink-0 border-b border-border px-6 py-3"
          >
            <div
              className={
                showProfileSelector && recentFires.length > 0
                  ? 'grid gap-4 sm:grid-cols-3'
                  : 'grid gap-4 sm:grid-cols-2'
              }
            >
              {nodeRequired && (
                <BoundNodeField
                  value={boundNode}
                  onValueChange={setBoundNode}
                  onEnterPress={() => void handleSubmit()}
                  disabled={submitting}
                  suggest={visible && isLocal}
                />
              )}

              <div className="space-y-1.5">
                <Label htmlFor="dagRun-id">
                  <I18nText text={'Run ID (optional)'} />
                </Label>
                <I18nProps>
                  <Input
                    id="dagRun-id"
                    placeholder="Enter a custom run ID"
                    value={dagRunId}
                    readOnly={runIdReadOnly}
                    disabled={runIdReadOnly || submitting}
                    className={
                      runIdReadOnly
                        ? 'h-7 cursor-not-allowed bg-muted px-2'
                        : 'h-7 px-2'
                    }
                    onChange={(event) => {
                      if (!runIdReadOnly) {
                        setDAGRunId(event.target.value);
                      }
                    }}
                  />
                </I18nProps>
              </div>

              {recentFires.length > 0 && (
                <div className="space-y-1.5">
                  <Label htmlFor="scheduled-at">
                    <I18nText text={'Scheduled at (optional)'} />
                  </Label>
                  <Select
                    value={slotSelection}
                    disabled={submitting}
                    onValueChange={setSlotSelection}
                  >
                    <SelectTrigger
                      id="scheduled-at"
                      className="h-7 w-full px-2 py-1"
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value={NO_SLOT_VALUE}>
                        <I18nText text={'None (run now)'} />
                      </SelectItem>
                      {recentFires.map((fire) => (
                        <SelectItem key={fire.time} value={fire.time}>
                          {formatRecentFire(fire)}
                        </SelectItem>
                      ))}
                      <SelectItem value={OTHER_SLOT_VALUE}>
                        <I18nText text={'Other time'} />
                      </SelectItem>
                    </SelectContent>
                  </Select>
                  {slotSelection === OTHER_SLOT_VALUE && (
                    <I18nProps>
                      <Input
                        id="scheduled-at-custom"
                        aria-label="Scheduled time"
                        placeholder="latest, 2026-11-09, 2026-11-09T02:00, or RFC 3339"
                        value={customSlot}
                        disabled={submitting}
                        className="h-7 px-2"
                        onChange={(event) => setCustomSlot(event.target.value)}
                      />
                    </I18nProps>
                  )}
                  {slotSelection !== NO_SLOT_VALUE && (
                    <p className="text-xs text-muted-foreground">
                      <I18nText
                        text={
                          'The run gets the schedule time and window of this slot.'
                        }
                      />
                    </p>
                  )}
                  {slotsFollowOtherProfile && (
                    <p className="text-xs text-muted-foreground">
                      <I18nText
                        text={
                          "The listed times follow the DAG's default profile. The run's window follows the selected profile."
                        }
                      />
                    </p>
                  )}
                </div>
              )}

              {showProfileSelector && (
                <div className="space-y-1.5">
                  <Label htmlFor="runtime-profile">
                    <I18nText text={'Profile'} />
                  </Label>
                  <Select
                    value={profileSelection}
                    disabled={submitting}
                    onValueChange={setProfileSelection}
                  >
                    <SelectTrigger
                      id="runtime-profile"
                      className="h-7 w-full px-2 py-1"
                    >
                      <I18nProps>
                        <SelectValue placeholder="No profile" />
                      </I18nProps>
                    </SelectTrigger>
                    <SelectContent>
                      {hasDefaultProfile && (
                        <SelectItem value={DAG_DEFAULT_PROFILE_VALUE}>
                          <span className="flex w-full items-center justify-between gap-3">
                            <span>
                              <I18nText text={'DAG default'} />
                            </span>
                            <span className="truncate text-xs text-muted-foreground">
                              {defaultProfile}
                            </span>
                          </span>
                        </SelectItem>
                      )}
                      <SelectItem value={NO_PROFILE_VALUE}>
                        <I18nText text={'No profile'} />
                      </SelectItem>
                      {activeProfiles.map((profile) => {
                        const protectedUnavailable =
                          profile.protected && !canUseProtectedProfiles;
                        return (
                          <SelectItem
                            key={profile.id}
                            value={profile.name}
                            disabled={protectedUnavailable}
                          >
                            <span className="flex w-full items-center justify-between gap-3">
                              <span>{profile.name}</span>
                              <span className="flex items-center gap-1.5">
                                {profile.protected && (
                                  <Badge
                                    variant="outline"
                                    className="h-4 px-1.5 text-[10px]"
                                  >
                                    <I18nText text={'Protected'} />
                                  </Badge>
                                )}
                                {protectedUnavailable && (
                                  <Badge
                                    variant="secondary"
                                    className="h-4 px-1.5 text-[10px]"
                                  >
                                    <I18nText text={'Admin'} />
                                  </Badge>
                                )}
                              </span>
                            </span>
                          </SelectItem>
                        );
                      })}
                    </SelectContent>
                  </Select>
                </div>
              )}

              {fileName && showDatesPreview && (
                <div className="space-y-1.5 sm:col-span-full">
                  <SlotDatesPreview
                    fileName={fileName}
                    remoteNode={remoteNode}
                    scheduledAt={previewSlot}
                    profile={profileOverrideForSelection(
                      profileSelection,
                      hasDefaultProfile
                    )}
                    onBlocked={setPreviewBlock}
                    onParams={setPreviewParams}
                  />
                </div>
              )}
            </div>

            {!forceEnqueue && (
              <div className="mt-4 flex items-start gap-2">
                <Checkbox
                  id="enqueue"
                  checked={enqueue}
                  onCheckedChange={(checked) => setEnqueue(checked as boolean)}
                  disabled={submitting}
                  aria-describedby="enqueue-hint"
                  className="mt-0.5"
                />
                <div className="space-y-0.5">
                  <Label htmlFor="enqueue" className="cursor-pointer">
                    <I18nText text={'Enqueue'} />
                  </Label>
                  <p
                    id="enqueue-hint"
                    className="text-xs text-muted-foreground"
                  >
                    <I18nText
                      text={
                        'Adds this run to the queue so it starts when capacity is available. Uncheck to start it immediately.'
                      }
                    />
                  </p>
                </div>
              </div>
            )}

            {isBuild && (
              <div className="mt-4 flex items-start space-x-2 border-t border-border pt-4">
                <Checkbox
                  id="no-reuse"
                  checked={noReuse}
                  onCheckedChange={(checked) => setNoReuse(checked as boolean)}
                  disabled={submitting}
                />
                <div className="space-y-0.5">
                  <Label htmlFor="no-reuse" className="cursor-pointer">
                    <I18nText text={'Disable reuse for this run'} />
                  </Label>
                  <p className="text-xs text-muted-foreground">
                    <I18nText
                      text={
                        'Eligible steps execute and replace their materializations only after success.'
                      }
                    />
                  </p>
                </div>
              </div>
            )}
          </fieldset>
        </I18nProps>

        {hasBody && (
          <div
            data-testid="start-dag-body"
            className="min-h-0 flex-1 overflow-y-auto px-6 py-4"
          >
            <div className="space-y-4">
              {showTargetNodes && (
                <TargetNodesField
                  value={targetNodes}
                  onChange={setTargetNodes}
                  disabled={submitting}
                  suggest={isLocal}
                />
              )}
              {(paramsReadOnly || runIdReadOnly) && (
                <div className="rounded-md border border-warning/30 bg-warning-muted p-3">
                  <p className="text-sm text-warning">
                    <strong>
                      <I18nText text={'Note:'} />
                    </strong>{' '}
                    <I18nText text={'This DAG has restrictions:'} />
                    {paramsReadOnly && runIdReadOnly && (
                      <span>
                        {' '}
                        <I18nText
                          text={
                            'Parameter editing and custom run IDs are disabled.'
                          }
                        />
                      </span>
                    )}
                    {paramsReadOnly && !runIdReadOnly && (
                      <span>
                        {' '}
                        <I18nText text={'Parameter editing is disabled.'} />
                      </span>
                    )}
                    {!paramsReadOnly && runIdReadOnly && (
                      <span>
                        {' '}
                        <I18nText text={'Custom run IDs are disabled.'} />
                      </span>
                    )}
                  </p>
                </div>
              )}

              {(loadError || submitError) && (
                <Alert ref={submitErrorRef} variant="destructive" tabIndex={-1}>
                  <AlertTriangle className="h-4 w-4" />
                  <AlertDescription>
                    {loadError ?? submitError}
                  </AlertDescription>
                </Alert>
              )}

              {parameterCount > 0 && (
                <section
                  aria-labelledby="dag-parameters-heading"
                  className="space-y-4"
                >
                  <div className="flex items-center gap-2">
                    <h3 id="dag-parameters-heading" className="font-semibold">
                      <I18nText text={'Parameters'} />
                    </h3>
                    <Badge variant="secondary" className="font-normal">
                      {parameterCount}{' '}
                      {parameterCount === 1 ? (
                        <I18nText text={'field'} />
                      ) : (
                        <I18nText text={'fields'} />
                      )}
                    </Badge>
                  </div>

                  {dag && (
                    <DAGParamsFields
                      form={paramsForm}
                      slotHints={paramHints}
                      disabled={submitting}
                      onEdit={() => setSubmitError(null)}
                    />
                  )}
                </section>
              )}
            </div>
          </div>
        )}

        <DialogFooter className="shrink-0 border-t border-border px-6 py-4">
          <Button
            ref={cancelButtonRef}
            variant="ghost"
            onClick={dismissModal}
            disabled={submitting}
          >
            <X className="h-4 w-4" />
            <I18nText text={'Cancel'} />
          </Button>
          <Button
            variant="primary"
            onClick={() => void handleSubmit()}
            disabled={!!loadError || submitting || !!datesBlocked}
          >
            {enqueue ? (
              <>
                <ListPlus className="h-4 w-4" />
                {submitting ? (
                  <I18nText text={'Enqueuing...'} />
                ) : (
                  <I18nText text={'Enqueue'} />
                )}
              </>
            ) : (
              <>
                <Play className="h-4 w-4" />
                {submitting ? (
                  <I18nText text={'Starting...'} />
                ) : (
                  <I18nText text={'Start'} />
                )}
              </>
            )}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export default StartDAGModal;
