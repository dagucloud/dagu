import { usePageToolbar } from '@/contexts/PageToolbarContext';
import { cn } from '@/lib/utils';
import * as React from 'react';
import { createPortal } from 'react-dom';

interface TitleProps {
  children?: React.ReactNode;
  className?: string;
  /** What stands beside the title, such as a state. */
  badge?: React.ReactNode;
  /** A short line under the title in the toolbar of the desktop window. */
  detail?: React.ReactNode;
}

/**
 * The heading of a page. In the Dagu Desktop window it stands in the toolbar
 * over the page.
 */
export default function Title({
  children,
  className,
  badge,
  detail,
}: TitleProps) {
  const toolbarTitle = usePageToolbar()?.title;
  if (toolbarTitle) {
    return createPortal(
      <>
        <div className="flex items-center gap-2">
          <h1 className="truncate text-[13px] font-semibold leading-4 tracking-normal">
            {children}
          </h1>
          {badge}
        </div>
        {detail && (
          <div className="text-[11px] leading-3.5 text-muted-foreground">
            {detail}
          </div>
        )}
      </>,
      toolbarTitle
    );
  }
  return (
    <>
      <h1
        className={cn(
          'text-2xl font-semibold tracking-[-0.01em] text-foreground',
          className
        )}
      >
        {children}
      </h1>
      {badge}
    </>
  );
}
