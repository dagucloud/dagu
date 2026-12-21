// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Bell,
  FlaskConical,
  Loader2,
  Mail,
  RefreshCw,
  RotateCcw,
  Route as RouteIcon,
  Save,
  Settings,
} from 'lucide-react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { Link } from 'react-router-dom';

import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import {
  components,
  NotificationEventType,
  NotificationProviderType,
} from '../../../../api/v1/schema';
import { useCanChangeNotificationChannels } from '../../../../contexts/AuthContext';
import { useConfig } from '../../../../contexts/ConfigContext';
import { useRequestNamespace } from '../../../../contexts/NamespaceContext';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import {
  DAGLocalTargetsSection,
  DAGSubscriptionsSection,
  InheritedNotificationRoutesCard,
  NotificationOverviewCard,
} from './notifications/NotificationSections';
import {
  authHeaders,
  blankTarget,
  DEFAULT_NOTIFICATION_EVENTS,
  defaultDraft,
  deliveryLabel,
  DraftSubscription,
  DraftTarget,
  draftFromAPI,
  NotificationSettings,
  readError,
  subscriptionInput,
  targetInput,
  testEventForTarget,
} from './notifications/notificationDrafts';
import { useNotificationSettings } from './notifications/useNotificationSettings';
import { useNamespaceLabel } from '@/contexts/NamespaceContext';
import { NAMESPACE_PARAM } from '@/lib/namespace';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';

type NotificationsTabProps = {
  fileName: string;
  workspaceName?: string;
  /** Called with the unsaved-changes state when it changes, and once on mount. */
  onDirtyChange?: (dirty: boolean) => void;
};

type DAGNotificationHeaderProps = {
  isDAGConfigured: boolean;
  loadFailed: boolean;
  hasUnsavedChanges: boolean;
  isSaving: boolean;
  isResetting: boolean;
  testingTargetId: string | null;
  testableDestinationCount: number;
  onRefresh: () => void;
  onTestAll: () => void;
  onConfigureDAG: () => void;
  onResetDAG: () => void;
  onSave: () => void;
};

function DAGNotificationHeader({
  isDAGConfigured,
  loadFailed,
  hasUnsavedChanges,
  isSaving,
  isResetting,
  testingTargetId,
  testableDestinationCount,
  onRefresh,
  onTestAll,
  onConfigureDAG,
  onResetDAG,
  onSave,
}: DAGNotificationHeaderProps) {
  const canChangeChannels = useCanChangeNotificationChannels();
  return (
    <div className="space-y-4">
      <div className="flex flex-col gap-3 @3xl:flex-row @3xl:items-start @3xl:justify-between">
        <div className="min-w-0 max-w-2xl space-y-1">
          <h2 className="text-lg font-semibold text-foreground">
            <I18nText text={'Workflow notifications'} />
          </h2>
          <p className="text-sm text-muted-foreground">
            <I18nText
              text={
                'This workflow inherits rules by default. Configure a workflow override only when it needs different events or destinations.'
              }
            />
          </p>
        </div>
        <div className="flex min-w-0 flex-wrap items-center gap-2 @3xl:shrink-0 @3xl:justify-end">
          <Button variant="outline" size="sm" onClick={onRefresh}>
            <RefreshCw className="h-4 w-4" />
            <I18nText text={'Refresh'} />
          </Button>
          {!loadFailed && (
            <>
              <Button
                variant="outline"
                size="sm"
                onClick={onTestAll}
                disabled={
                  hasUnsavedChanges ||
                  testableDestinationCount === 0 ||
                  testingTargetId !== null
                }
              >
                {testingTargetId === '__all__' ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <FlaskConical className="h-4 w-4" />
                )}
                <I18nText text={'Send test'} />
              </Button>
              {isDAGConfigured ? (
                <>
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={onResetDAG}
                    disabled={isResetting || isSaving}
                  >
                    {isResetting ? (
                      <Loader2 className="h-4 w-4 animate-spin" />
                    ) : (
                      <RotateCcw className="h-4 w-4" />
                    )}
                    <I18nText text={'Reset to inherit'} />
                  </Button>
                  <Button
                    size="sm"
                    onClick={onSave}
                    disabled={!hasUnsavedChanges || isSaving}
                  >
                    {isSaving ? (
                      <Loader2 className="h-4 w-4 animate-spin" />
                    ) : (
                      <Save className="h-4 w-4" />
                    )}
                    <I18nText text={'Save changes'} />
                  </Button>
                </>
              ) : (
                <Button size="sm" onClick={onConfigureDAG}>
                  <Settings className="h-4 w-4" />
                  <I18nText text={'Configure workflow override'} />
                </Button>
              )}
            </>
          )}
        </div>
      </div>

      <div className="flex items-center gap-1 border-b border-border">
        <span className="inline-flex h-10 items-center gap-2 border-b-2 border-primary px-3 text-sm font-medium text-foreground">
          <Bell className="h-4 w-4 text-primary" />
          <I18nText text={'This workflow'} />
        </span>
        <Link
          to="/notification-rules"
          className="inline-flex h-10 items-center gap-2 border-b-2 border-transparent px-3 text-sm font-medium text-muted-foreground hover:text-foreground"
        >
          <RouteIcon className="h-4 w-4" />
          <I18nText text={'Rules'} />
        </Link>
        {canChangeChannels && (
          <Link
            to="/notification-channels"
            className="inline-flex h-10 items-center gap-2 border-b-2 border-transparent px-3 text-sm font-medium text-muted-foreground hover:text-foreground"
          >
            <Mail className="h-4 w-4" />
            <I18nText text={'Channels'} />
          </Link>
        )}
      </div>
    </div>
  );
}

function NotificationsTab({
  fileName,
  workspaceName,
  onDirtyChange,
}: NotificationsTabProps) {
  const { ts } = useI18n();
  const config = useConfig();
  const remoteNode = useRemoteNode();
  const canChangeChannels = useCanChangeNotificationChannels();
  const namespace = useRequestNamespace();
  const query = useMemo(() => {
    const params = new URLSearchParams({ remoteNode });
    if (namespace) params.set(NAMESPACE_PARAM, namespace);
    return `?${params.toString()}`;
  }, [namespace, remoteNode]);
  const {
    draft,
    setDraft,
    hasDAGSettings,
    setHasDAGSettings,
    channels,
    effectiveRoutes,
    effectiveRouteSourceLabel,
    isLoading,
    error,
    loadError,
    setError,
    testResults,
    setTestResults,
    fetchData,
  } = useNotificationSettings({
    apiURL: config.apiURL,
    fileName,
    query,
    workspaceName,
  });
  const [isSaving, setIsSaving] = useState(false);
  const [isResetting, setIsResetting] = useState(false);
  const [hasUnsavedChanges, setHasUnsavedChanges] = useState(false);
  const onDirtyChangeRef = useRef(onDirtyChange);
  onDirtyChangeRef.current = onDirtyChange;
  useEffect(() => {
    onDirtyChangeRef.current?.(hasUnsavedChanges);
  }, [hasUnsavedChanges]);
  // While namespaces are on, the namespace's rules stand in for Global ones.
  const namespaceLabel = useNamespaceLabel();
  const localizedRouteSourceLabel =
    effectiveRouteSourceLabel !== 'Global rules'
      ? ts('{workspace} workspace rules', {
          workspace: workspaceName ?? '',
        })
      : namespaceLabel
        ? ts('{namespace} namespace rules', { namespace: namespaceLabel })
        : ts('Global rules');
  const [testingTargetId, setTestingTargetId] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [resetVisible, setResetVisible] = useState(false);
  const [deleteTargetIndex, setDeleteTargetIndex] = useState<number | null>(
    null
  );
  const [deleteSubscriptionIndex, setDeleteSubscriptionIndex] = useState<
    number | null
  >(null);
  const inheritedDestinationCount = effectiveRoutes.filter(
    (route) => route.enabled && route.channelEnabled
  ).length;
  const testableDestinationCount = hasDAGSettings
    ? draft.targets.length + draft.subscriptions.length
    : inheritedDestinationCount;
  const hasDAGDestinations =
    draft.targets.length > 0 || draft.subscriptions.length > 0;

  const refreshSettings = async () => {
    await fetchData();
    setHasUnsavedChanges(false);
  };

  const updateTarget = (
    index: number,
    updater: (target: DraftTarget) => DraftTarget
  ) => {
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      targets: current.targets.map((target, targetIndex) =>
        targetIndex === index ? updater(target) : target
      ),
    }));
  };

  const updateSubscription = (
    index: number,
    updater: (subscription: DraftSubscription) => DraftSubscription
  ) => {
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      subscriptions: current.subscriptions.map((subscription, subIndex) =>
        subIndex === index ? updater(subscription) : subscription
      ),
    }));
  };

  const addSubscription = () => {
    const used = new Set(draft.subscriptions.map((sub) => sub.channelId));
    const channel = channels.find((item) => item.id && !used.has(item.id));
    if (!channel?.id) {
      setError('Save a channel before adding another subscription.');
      return;
    }
    const channelId = channel.id;
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      subscriptions: [
        ...current.subscriptions,
        {
          channelId,
          enabled: true,
          events: [],
        },
      ],
    }));
  };

  const addLocalTarget = () => {
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      targets: [
        ...current.targets,
        blankTarget(NotificationProviderType.email),
      ],
    }));
  };

  const saveSettings = async () => {
    setIsSaving(true);
    setError(null);
    setNotice(null);
    try {
      const body: components['schemas']['UpdateDAGNotificationsRequest'] = {
        enabled: draft.enabled,
        events: draft.events,
        targets: draft.targets.map(targetInput),
        subscriptions: draft.subscriptions.map(subscriptionInput),
      };
      const response = await fetch(
        `${config.apiURL}/dags/${encodeURIComponent(fileName)}/notifications${query}`,
        {
          method: 'PUT',
          headers: authHeaders(),
          body: JSON.stringify(body),
        }
      );
      if (!response.ok) {
        throw new Error(
          await readError(response, 'Failed to save notifications')
        );
      }
      const data = (await response.json()) as NotificationSettings;
      setDraft(draftFromAPI(data));
      setHasDAGSettings(true);
      setHasUnsavedChanges(false);
      setNotice('Saved');
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to save notifications'
      );
    } finally {
      setIsSaving(false);
    }
  };

  const testNotifications = async (
    targetId?: string,
    events?: NotificationEventType[]
  ) => {
    setTestingTargetId(targetId || '__all__');
    setError(null);
    setNotice(null);
    try {
      const response = await fetch(
        `${config.apiURL}/dags/${encodeURIComponent(fileName)}/notifications/test${query}`,
        {
          method: 'POST',
          headers: authHeaders(),
          body: JSON.stringify({
            targetId,
            eventType:
              targetId || hasDAGSettings
                ? testEventForTarget(draft, events)
                : effectiveRoutes.find(
                    (route) => route.enabled && route.channelEnabled
                  )?.events[0] || DEFAULT_NOTIFICATION_EVENTS[0],
          }),
        }
      );
      if (!response.ok) {
        throw new Error(
          await readError(response, 'Failed to send test notification')
        );
      }
      const data =
        (await response.json()) as components['schemas']['TestDAGNotificationResponse'];
      const results = data.results || [];
      setTestResults(results);
      const failedResults = results.filter((result) => !result.delivered);
      if (failedResults.length > 0) {
        const failedLabels = failedResults
          .map(
            (result) =>
              `${result.targetName || result.provider}: ${result.error || 'Delivery failed'}`
          )
          .join('; ');
        setError(`Test failed: ${failedLabels}`);
        return;
      }
      setNotice(
        results.length > 0 ? 'Test delivered' : 'No destinations to test'
      );
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to send test notification'
      );
    } finally {
      setTestingTargetId(null);
    }
  };

  const configureDAGOverride = () => {
    setHasDAGSettings(true);
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...defaultDraft(),
      targets: current.targets,
      subscriptions: current.subscriptions,
    }));
    setTestResults([]);
    setNotice(null);
  };

  const resetDAGSettings = async () => {
    setResetVisible(false);
    setIsResetting(true);
    setError(null);
    setNotice(null);
    try {
      const response = await fetch(
        `${config.apiURL}/dags/${encodeURIComponent(fileName)}/notifications${query}`,
        {
          method: 'DELETE',
          headers: authHeaders(),
        }
      );
      if (!response.ok && response.status !== 404) {
        throw new Error(
          await readError(response, 'Failed to reset notifications')
        );
      }
      setDraft(defaultDraft());
      setHasDAGSettings(false);
      setTestResults([]);
      setHasUnsavedChanges(false);
      setNotice('DAG now inherits notification rules');
      await fetchData();
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to reset notifications'
      );
    } finally {
      setIsResetting(false);
    }
  };

  const removeTarget = () => {
    if (deleteTargetIndex === null) return;
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      targets: current.targets.filter(
        (_, index) => index !== deleteTargetIndex
      ),
    }));
    setDeleteTargetIndex(null);
  };

  const removeSubscription = () => {
    if (deleteSubscriptionIndex === null) return;
    setHasUnsavedChanges(true);
    setDraft((current) => ({
      ...current,
      subscriptions: current.subscriptions.filter(
        (_, index) => index !== deleteSubscriptionIndex
      ),
    }));
    setDeleteSubscriptionIndex(null);
  };

  const loadFailed = !!loadError && !isLoading;
  const header = (
    <DAGNotificationHeader
      isDAGConfigured={hasDAGSettings}
      loadFailed={loadFailed}
      hasUnsavedChanges={hasUnsavedChanges}
      isSaving={isSaving}
      isResetting={isResetting}
      testingTargetId={testingTargetId}
      testableDestinationCount={testableDestinationCount}
      onRefresh={refreshSettings}
      onTestAll={() => testNotifications()}
      onConfigureDAG={configureDAGOverride}
      onResetDAG={() => setResetVisible(true)}
      onSave={saveSettings}
    />
  );

  if (loadFailed) {
    return (
      <div className="@container space-y-4">
        {header}
        <Card>
          <CardContent className="py-4 text-sm text-destructive">
            {loadError}
          </CardContent>
        </Card>
      </div>
    );
  }

  return (
    <div className="@container space-y-4">
      {header}

      {isLoading && (
        <Card>
          <CardContent className="flex items-center gap-2 py-3 text-sm text-muted-foreground">
            <Loader2 className="h-4 w-4 animate-spin" />
            <I18nText text={'Refreshing notifications...'} />
          </CardContent>
        </Card>
      )}

      <NotificationOverviewCard
        draft={draft}
        isDAGConfigured={hasDAGSettings}
        hasDAGDestinations={hasDAGDestinations}
        hasUnsavedChanges={hasUnsavedChanges}
        inheritedSourceLabel={localizedRouteSourceLabel}
        error={error}
        notice={notice}
        testResults={testResults}
        onEnabledChange={(enabled) => {
          setHasUnsavedChanges(true);
          setDraft((current) => ({ ...current, enabled }));
        }}
        onEventsChange={(events) => {
          setHasUnsavedChanges(true);
          setDraft((current) => ({ ...current, events }));
        }}
      />

      {hasDAGSettings ? (
        <DAGSubscriptionsSection
          draft={draft}
          channels={channels}
          testingTargetId={testingTargetId}
          manageChannelsHref={
            canChangeChannels ? '/notification-channels' : undefined
          }
          onAdd={addSubscription}
          onUpdate={updateSubscription}
          onDelete={setDeleteSubscriptionIndex}
          onTest={testNotifications}
        />
      ) : (
        <InheritedNotificationRoutesCard
          sourceLabel={localizedRouteSourceLabel}
          routes={effectiveRoutes}
          manageRulesHref="/notification-rules"
        />
      )}

      {hasDAGSettings && (
        <DAGLocalTargetsSection
          draft={draft}
          testingTargetId={testingTargetId}
          onAdd={addLocalTarget}
          onUpdate={updateTarget}
          onDelete={setDeleteTargetIndex}
          onTest={testNotifications}
        />
      )}

      <I18nProps>
        <ConfirmDialog
          title="Reset workflow override"
          buttonText="Reset"
          visible={resetVisible}
          dismissModal={() => setResetVisible(false)}
          onSubmit={resetDAGSettings}
        >
          <I18nText
            text={
              namespaceLabel
                ? 'Remove this workflow override and inherit the namespace notification rules?'
                : 'Remove this workflow override and inherit workspace or Global notification rules?'
            }
          />
        </ConfirmDialog>
      </I18nProps>

      <I18nProps>
        <ConfirmDialog
          title="Delete destination"
          buttonText="Delete"
          visible={deleteTargetIndex !== null}
          dismissModal={() => setDeleteTargetIndex(null)}
          onSubmit={removeTarget}
        >
          <I18nText text={'Delete'} />{' '}
          {deleteTargetIndex !== null && draft.targets[deleteTargetIndex] ? (
            deliveryLabel(draft.targets[deleteTargetIndex])
          ) : (
            <I18nText text={'target'} />
          )}
          ?
        </ConfirmDialog>
      </I18nProps>

      <I18nProps>
        <ConfirmDialog
          title="Delete subscription"
          buttonText="Delete"
          visible={deleteSubscriptionIndex !== null}
          dismissModal={() => setDeleteSubscriptionIndex(null)}
          onSubmit={removeSubscription}
        >
          <I18nText text={'Delete this subscription?'} />
        </ConfirmDialog>
      </I18nProps>
    </div>
  );
}

export default NotificationsTab;
