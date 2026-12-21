import { Globe2, RotateCcw, Save, SquareStack } from 'lucide-react';
import React, { useCallback, useEffect, useRef } from 'react';
import { Button } from '@/components/ui/button';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { Tab, Tabs } from '@/components/ui/tabs';
import { useCanWriteForWorkspace } from '@/contexts/AuthContext';
import DAGEditorWithDocs from '@/features/dags/components/dag-editor/DAGEditorWithDocs';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useHoldUnsavedEdits } from '@/lib/unsavedEdits';
import { useNamespaceSwitchGuard } from '@/components/namespace/useNamespaceSwitchGuard';
import { workspaceNameForSelection } from '@/lib/workspace';
import { useNamespaceLabel } from '@/contexts/NamespaceContext';
import { AppBarContext } from '../../contexts/AppBarContext';
import { useConfig } from '../../contexts/ConfigContext';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { LoadErrorState, PageLoading } from '@/components/PageStates';

type ConfigScope = 'global' | 'workspace';

function BaseConfigPage(): React.ReactNode {
  const appBarContext = React.useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const workspaceSelection = appBarContext.workspaceSelection;
  const selectedWorkspace = workspaceNameForSelection(workspaceSelection);
  const hasWorkspaceConfig = !!selectedWorkspace;
  const client = useClient();
  const config = useConfig();
  const canWriteWorkspace = useCanWriteForWorkspace(selectedWorkspace);
  const { showError } = useErrorModal();
  const { showToast } = useSimpleToast();

  const [activeScope, setActiveScope] = React.useState<ConfigScope>('global');
  const [globalValue, setGlobalValue] = React.useState<string | null>(null);
  const [workspaceValue, setWorkspaceValue] = React.useState<string | null>(
    null
  );
  const [globalDirty, setGlobalDirty] = React.useState(false);
  const [workspaceDirty, setWorkspaceDirty] = React.useState(false);
  useHoldUnsavedEdits(globalDirty || workspaceDirty);
  const switchGuard = useNamespaceSwitchGuard(globalDirty || workspaceDirty);
  const saveHandlerRef = useRef<(() => Promise<void>) | null>(null);

  useEffect(() => {
    appBarContext.setTitle('Base Config');
  }, [appBarContext]);

  const {
    data: globalData,
    error: globalError,
    mutate: mutateGlobal,
  } = useQuery(
    '/settings/base-config',
    {
      params: {
        query: { remoteNode },
      },
    },
    {
      revalidateOnFocus: true,
      revalidateOnMount: true,
    }
  );

  const {
    data: workspaceData,
    error: workspaceError,
    mutate: mutateWorkspace,
  } = useQuery(
    '/settings/workspaces/{workspaceName}/base-config',
    whenEnabled(hasWorkspaceConfig, {
      params: {
        path: { workspaceName: selectedWorkspace },
        query: { remoteNode },
      },
    }),
    {
      revalidateOnFocus: true,
      revalidateOnMount: true,
    }
  );

  useEffect(() => {
    if (globalData?.spec !== undefined && globalValue === null) {
      setGlobalValue(globalData.spec);
    }
  }, [globalData, globalValue]);

  useEffect(() => {
    if (workspaceData?.spec !== undefined && workspaceValue === null) {
      setWorkspaceValue(workspaceData.spec);
    }
  }, [workspaceData, workspaceValue]);

  useEffect(() => {
    if (!hasWorkspaceConfig && activeScope === 'workspace') {
      setActiveScope('global');
    }
  }, [activeScope, hasWorkspaceConfig]);

  useEffect(() => {
    setWorkspaceValue(null);
    setWorkspaceDirty(false);
  }, [selectedWorkspace, remoteNode]);

  useEffect(() => {
    setGlobalValue(null);
    setGlobalDirty(false);
  }, [remoteNode]);

  const globalEditable = !!config.permissions.writeDags;
  const workspaceEditable =
    !!config.permissions.writeDags && hasWorkspaceConfig && canWriteWorkspace;
  const editable =
    activeScope === 'workspace' ? workspaceEditable : globalEditable;
  const currentValue =
    activeScope === 'workspace' ? workspaceValue : globalValue;
  const currentSpec =
    activeScope === 'workspace' ? workspaceData?.spec : globalData?.spec;
  const currentData = activeScope === 'workspace' ? workspaceData : globalData;
  const currentLoadError =
    activeScope === 'workspace'
      ? !workspaceData && workspaceError
      : !globalData && globalError;
  const hasUnsavedChanges =
    activeScope === 'workspace' ? workspaceDirty : globalDirty;
  const modelUri =
    activeScope === 'workspace'
      ? `inmemory://dagu/base-config.workspace.${selectedWorkspace}.yaml`
      : 'inmemory://dagu/base-config.global.yaml';
  // While namespaces are on, the page edits the selected namespace's base config.
  const namespaceLabel = useNamespaceLabel();
  const activeLabel =
    activeScope === 'workspace'
      ? `${selectedWorkspace} Workspace`
      : namespaceLabel
        ? `${namespaceLabel} namespace`
        : 'Global';

  const handleChange = useCallback(
    (newValue?: string) => {
      if (activeScope === 'workspace') {
        setWorkspaceValue(newValue || '');
        setWorkspaceDirty(true);
        return;
      }
      setGlobalValue(newValue || '');
      setGlobalDirty(true);
    },
    [activeScope]
  );

  const handleRevert = useCallback(() => {
    if (activeScope === 'workspace') {
      setWorkspaceValue(null);
      setWorkspaceDirty(false);
      mutateWorkspace();
      return;
    }
    setGlobalValue(null);
    setGlobalDirty(false);
    mutateGlobal();
  }, [activeScope, mutateGlobal, mutateWorkspace]);

  const handleSave = useCallback(async () => {
    if (currentValue === null) {
      return;
    }

    const request =
      activeScope === 'workspace'
        ? client.PUT('/settings/workspaces/{workspaceName}/base-config', {
            params: {
              path: { workspaceName: selectedWorkspace },
              query: { remoteNode },
            },
            body: {
              spec: currentValue,
            },
          })
        : client.PUT('/settings/base-config', {
            params: {
              query: { remoteNode },
            },
            body: {
              spec: currentValue,
            },
          });

    const { data: responseData, error } = await request;

    if (error) {
      showError(
        error.message || `Failed to save ${activeLabel.toLowerCase()} config`,
        'Please check the YAML syntax and try again.'
      );
      return;
    }

    if (responseData?.errors && responseData.errors.length > 0) {
      showError(
        'The config was not saved',
        undefined,
        'Validation errors',
        responseData.errors
      );
      return;
    }

    if (activeScope === 'workspace') {
      setWorkspaceDirty(false);
      mutateWorkspace();
    } else {
      setGlobalDirty(false);
      mutateGlobal();
    }
    showToast(`${activeLabel} base config saved successfully`);
  }, [
    activeScope,
    activeLabel,
    currentValue,
    selectedWorkspace,
    remoteNode,
    client,
    showError,
    showToast,
    mutateGlobal,
    mutateWorkspace,
  ]);

  useEffect(() => {
    saveHandlerRef.current = handleSave;
  }, [handleSave]);

  useEffect(() => {
    if (!editable) {
      return;
    }

    const handleKeyDown = async (event: KeyboardEvent) => {
      if ((event.ctrlKey || event.metaKey) && event.key === 's') {
        event.preventDefault();
        if (saveHandlerRef.current) {
          await saveHandlerRef.current();
        }
      }
    };

    document.addEventListener('keydown', handleKeyDown);
    return () => document.removeEventListener('keydown', handleKeyDown);
  }, [editable]);

  return (
    <div className="flex flex-col flex-1 min-h-full space-y-4 p-4">
      <div>
        <h1 className="text-2xl font-semibold tracking-[-0.01em]">
          <I18nText text={'Base Configuration'} />
        </h1>
        <p className="text-sm text-muted-foreground">
          {activeScope === 'workspace' ? (
            <I18nText
              text="{workspace} overrides layered on top of global defaults"
              values={{ workspace: selectedWorkspace ?? '' }}
            />
          ) : namespaceLabel ? (
            <I18nText
              text="{namespace} namespace defaults inherited by its workflows"
              values={{ namespace: namespaceLabel }}
            />
          ) : (
            <I18nText text={'Global defaults inherited by all workflows'} />
          )}
        </p>
      </div>

      {hasWorkspaceConfig ? (
        <I18nProps>
          <Tabs
            role="tablist"
            aria-label="Base config scope"
            className="shrink-0"
          >
            <Tab
              role="tab"
              aria-selected={activeScope === 'global'}
              isActive={activeScope === 'global'}
              onClick={() => setActiveScope('global')}
              className="gap-2 cursor-pointer"
            >
              <Globe2 className="h-4 w-4" />
              <I18nText text={'Global'} />
            </Tab>
            <Tab
              role="tab"
              aria-selected={activeScope === 'workspace'}
              isActive={activeScope === 'workspace'}
              onClick={() => setActiveScope('workspace')}
              className="gap-2 cursor-pointer"
            >
              <SquareStack className="h-4 w-4" />
              <I18nText text={'Workspace'} />
            </Tab>
          </Tabs>
        </I18nProps>
      ) : null}

      {currentLoadError ? (
        <LoadErrorState
          title={<I18nText text={"Couldn't load the base config"} />}
          error={currentLoadError}
          onRetry={() =>
            void (activeScope === 'workspace'
              ? mutateWorkspace()
              : mutateGlobal())
          }
        />
      ) : !currentData ? (
        <PageLoading />
      ) : (
        <DAGEditorWithDocs
          value={
            editable ? (currentValue ?? currentSpec ?? '') : (currentSpec ?? '')
          }
          readOnly={!editable}
          onChange={editable ? handleChange : undefined}
          className="min-h-[400px]"
          modelUri={modelUri}
          headerActions={
            editable ? (
              <>
                <I18nProps>
                  <Button
                    variant="outline"
                    title="Revert to last saved version"
                    disabled={!hasUnsavedChanges}
                    onClick={handleRevert}
                  >
                    <RotateCcw className="h-4 w-4" />
                    <I18nText text={'Revert'} />
                  </Button>
                </I18nProps>
                <I18nProps>
                  <Button
                    variant="primary"
                    title="Save changes (Ctrl+S / Cmd+S)"
                    disabled={!hasUnsavedChanges}
                    onClick={handleSave}
                  >
                    <Save className="h-4 w-4" />
                    <I18nText text={'Save'} />
                  </Button>
                </I18nProps>
              </>
            ) : undefined
          }
        />
      )}
      {switchGuard}
    </div>
  );
}

export default BaseConfigPage;
