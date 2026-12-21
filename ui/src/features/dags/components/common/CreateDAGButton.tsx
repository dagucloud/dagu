/**
 * CreateDAGButton component provides a button to create a new DAG.
 *
 * @module features/dags/components/common
 */
import { Button } from '@/components/ui/button';
import { useCanWrite } from '@/contexts/AuthContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { namespaceLink } from '@/lib/namespace';
import { Plus } from 'lucide-react';
import React from 'react';
import { DAGNameInputModal } from '../../../../components/DAGNameInputModal';
import { AppBarContext } from '../../../../contexts/AppBarContext';
import { useClient } from '../../../../hooks/api';
import { defaultDAGSpec } from '../../../../lib/dagSpec';
import {
  sanitizeWorkspaceSelection,
  WorkspaceKind,
} from '../../../../lib/workspace';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';

/**
 * CreateDAGButton displays a button that opens a prompt to create a new DAG
 * and redirects to the DAG specification page after creation. A label
 * replaces the default "New" text.
 */
function CreateDAGButton({ label }: { label?: string } = {}) {
  const appBarContext = React.useContext(AppBarContext);
  const canWrite = useCanWrite();
  const client = useClient();
  const namespace = useRequestNamespace();
  const [error, setError] = React.useState<string | null>(null);
  const [isOpen, setIsOpen] = React.useState(false);
  const [isLoading, setIsLoading] = React.useState(false);
  const workspaceSelection = sanitizeWorkspaceSelection(
    appBarContext.workspaceSelection
  );

  if (!canWrite) {
    return null;
  }

  const handleClose = () => {
    setIsOpen(false);
    setError(null);
  };

  const handleSubmit = async (name: string) => {
    setIsLoading(true);
    setError(null);

    try {
      const { error } = await client.POST('/dags', {
        params: {
          query: {
            remoteNode: appBarContext.selectedRemoteNode || 'local',
          },
        },
        body: {
          name,
          spec:
            workspaceSelection.kind === WorkspaceKind.workspace &&
            workspaceSelection.workspace
              ? defaultDAGSpec(workspaceSelection.workspace)
              : undefined,
        },
      });

      if (error) {
        setError(error.message || 'An error occurred');
        setIsLoading(false);
        return;
      }

      // Success - close modal and redirect
      setIsOpen(false);

      // Redirect to the DAG specification page
      const basePath = window.location.pathname.split('/dags')[0] || '';
      window.location.href = `${basePath}${namespaceLink(
        `/dags/${name}/spec`,
        namespace
      )}`;
    } catch {
      setError('An unexpected error occurred');
      setIsLoading(false);
    }
  };

  return (
    <>
      {label ? (
        <Button variant="primary" onClick={() => setIsOpen(true)}>
          <I18nText text={label} />
        </Button>
      ) : (
        <I18nProps><Button aria-label="Create new DAG" variant="primary" onClick={() => setIsOpen(true)}>
          <Plus className="h-4 w-4" />
          <I18nText text={"New"} />
        </Button></I18nProps>
      )}

      <DAGNameInputModal
        isOpen={isOpen}
        onClose={handleClose}
        onSubmit={handleSubmit}
        mode="create"
        isLoading={isLoading}
        externalError={error}
      />
    </>
  );
}

export default CreateDAGButton;
