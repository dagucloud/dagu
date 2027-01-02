import React, { useContext } from 'react';
import { PageControls } from '@/components/PageControls';
import { AppBarContext } from '@/contexts/AppBarContext';
import { usePeekOrOpen } from '@/features/peek/usePeekOrOpen';
import { TemplateSelector } from './TemplateSelector';

interface Props {
  onTemplateSelectorOpenChange?: (isOpen: boolean) => void;
}

export function CockpitToolbar({
  onTemplateSelectorOpenChange,
}: Props): React.ReactElement {
  const appBarContext = useContext(AppBarContext);
  const remoteNode = appBarContext.selectedRemoteNode || 'local';
  const peekOrOpen = usePeekOrOpen(remoteNode);

  // A template opens on its workflow page over the cockpit.
  const openTemplate = (fileName: string) => {
    if (!fileName) {
      return;
    }
    peekOrOpen({ dag: fileName });
  };

  return (
    <PageControls className="flex items-center gap-3 flex-wrap mb-2 max-md:flex-col max-md:items-stretch">
      <TemplateSelector
        onSelect={openTemplate}
        onOpenChange={onTemplateSelectorOpenChange}
      />
    </PageControls>
  );
}
