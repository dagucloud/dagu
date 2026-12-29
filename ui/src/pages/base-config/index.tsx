import { RotateCcw, Save } from 'lucide-react';
import React, { useCallback, useEffect, useRef } from 'react';
import { ErrorCode } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import DAGEditorWithDocs from '@/features/dags/components/dag-editor/DAGEditorWithDocs';
import { useClient, useQuery } from '@/hooks/api';
import { useHoldUnsavedEdits } from '@/lib/unsavedEdits';
import { useNamespaceSwitchGuard } from '@/components/namespace/useNamespaceSwitchGuard';
import { useNamespaceLabel } from '@/contexts/NamespaceContext';
import { AppBarContext } from '../../contexts/AppBarContext';
import { useConfig } from '../../contexts/ConfigContext';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { LoadErrorState, PageLoading } from '@/components/PageStates';

function BaseConfigPage(): React.ReactNode {
  const appBarContext = React.useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const client = useClient();
  const config = useConfig();
  const { showError } = useErrorModal();
  const { showToast } = useSimpleToast();

  const [globalValue, setGlobalValue] = React.useState<string | null>(null);
  const [globalDirty, setGlobalDirty] = React.useState(false);
  useHoldUnsavedEdits(globalDirty);
  const switchGuard = useNamespaceSwitchGuard(globalDirty);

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

  useEffect(() => {
    if (globalData?.spec !== undefined && globalValue === null) {
      setGlobalValue(globalData.spec);
    }
  }, [globalData, globalValue]);

  useEffect(() => {
    setGlobalValue(null);
    setGlobalDirty(false);
  }, [remoteNode]);

  const editable = !!config.permissions.writeDags;
  const loadError = !globalData && globalError;
  const namespaceLabel = useNamespaceLabel();

  const handleChange = useCallback((newValue?: string) => {
    setGlobalValue(newValue || '');
    setGlobalDirty(true);
  }, []);

  const handleRevert = useCallback(() => {
    setGlobalValue(null);
    setGlobalDirty(false);
    mutateGlobal();
  }, [mutateGlobal]);

  const handleSave = useCallback(async () => {
    if (globalValue === null) {
      return;
    }

    const { data: responseData, error } = await client.PUT(
      '/settings/base-config',
      {
        params: {
          query: { remoteNode },
        },
        body: {
          spec: globalValue,
        },
      }
    );

    if (error) {
      showError(
        error.message || `Failed to save ${namespaceLabel} namespace config`,
        error.code === ErrorCode.forbidden
          ? undefined
          : 'Please check the YAML syntax and try again.'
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

    setGlobalDirty(false);
    mutateGlobal();
    showToast(`${namespaceLabel} namespace base config saved successfully`);
  }, [
    globalValue,
    remoteNode,
    client,
    showError,
    showToast,
    mutateGlobal,
    namespaceLabel,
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
          <I18nText
            text="{namespace} namespace defaults inherited by its workflows"
            values={{ namespace: namespaceLabel }}
          />
        </p>
      </div>

      {loadError ? (
        <LoadErrorState
          title={<I18nText text={"Couldn't load the base config"} />}
          error={loadError}
          onRetry={() => void mutateGlobal()}
        />
      ) : !globalData ? (
        <PageLoading />
      ) : (
        <DAGEditorWithDocs
          value={
            editable
              ? (globalValue ?? globalData.spec ?? '')
              : (globalData.spec ?? '')
          }
          readOnly={!editable}
          onChange={editable ? handleChange : undefined}
          className="min-h-[400px]"
          modelUri="inmemory://dagu/base-config.global.yaml"
          headerActions={
            editable ? (
              <>
                <I18nProps>
                  <Button
                    variant="outline"
                    title="Revert to last saved version"
                    disabled={!globalDirty}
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
                    disabled={!globalDirty}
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
