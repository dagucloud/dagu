import React, { useEffect, useState } from 'react';
import { CockpitToolbar } from '@/features/cockpit/components/CockpitToolbar';
import { DateKanbanList } from '@/features/cockpit/components/DateKanbanList';
import { ServiceDAGStrip } from '@/features/service-dags/components/ServiceDAGStrip';
import { AppBarContext } from '@/contexts/AppBarContext';

export default function CockpitPage(): React.ReactElement {
  const { setTitle } = React.useContext(AppBarContext);
  const [isTemplateSelectorOpen, setIsTemplateSelectorOpen] = useState(false);

  useEffect(() => {
    setTitle('Cockpit');
  }, [setTitle]);

  const suspendBackgroundLoading = isTemplateSelectorOpen;

  return (
    <div className="flex flex-col h-full min-h-0 desktop:px-1 desktop:pt-3">
      <CockpitToolbar onTemplateSelectorOpenChange={setIsTemplateSelectorOpen} />
      <ServiceDAGStrip bounded className="px-2 pb-3" />
      <DateKanbanList suspendLoadMore={suspendBackgroundLoading} />
    </div>
  );
}
