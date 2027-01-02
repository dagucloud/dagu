// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { LicenseBadge } from '@/components/LicenseBadge';
import { CommandPaletteProvider } from '@/components/command-palette/CommandPaletteProvider';
import { DesktopSessionNotice } from '@/components/DesktopSessionNotice';
import { DesktopUpdateCard } from '@/components/DesktopUpdateCard';
import { LicenseBanner } from '@/components/LicenseBanner';
import { MonitoringNotice } from '@/components/MonitoringNotice';
import { MissingNamespaceBanner } from '@/components/namespace/MissingNamespaceBanner';
import { NamespaceSelector } from '@/components/namespace/NamespaceSelector';
import { SchedulerPauseBanner } from '@/components/SchedulerPauseBanner';
import { TranslationLoadBanner } from '@/components/TranslationLoadBanner';
import { UpdateBanner } from '@/components/UpdateBanner';
import { useConfig } from '@/contexts/ConfigContext';
import {
  LayoutChromeProvider,
  useLayoutChromeState,
} from '@/contexts/LayoutChromeContext';
import { drawsTitleBar, titleBarProps } from '@/lib/desktopChrome';
import { cn } from '@/lib/utils';
import { getResponsiveTitleClass } from '@/lib/text-utils';
import { Menu, X } from 'lucide-react';
import * as React from 'react';
import { useLocation } from 'react-router-dom';
import { useWorkflowOverlay } from '@/features/peek/WorkflowOverlay';
import { ContentNavigation } from './ContentNavigation';
import { PageToolbarContext } from '@/contexts/PageToolbarContext';
import { isDesktopSession } from '@/lib/desktopSession';
import { mainListItems as MainListItems } from '../menu';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Choose a readable foreground color (black or white) that contrasts with the given background color.
 */
function getContrastColor(input?: string): string {
  if (!input) return '#000';

  let hex = input.trim();

  if (!/^#([A-Fa-f0-9]{3}){1,2}$/.test(hex)) {
    if (typeof window !== 'undefined') {
      const temp = document.createElement('div');
      temp.style.color = hex;
      document.body.appendChild(temp);
      const computed = getComputedStyle(temp).color;
      document.body.removeChild(temp);

      const rgbMatch = computed.match(/^rgba?\((\d+),\s*(\d+),\s*(\d+)/);
      if (rgbMatch && rgbMatch[1] && rgbMatch[2] && rgbMatch[3]) {
        const r = parseInt(rgbMatch[1], 10);
        const g = parseInt(rgbMatch[2], 10);
        const b = parseInt(rgbMatch[3], 10);
        const luminance = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
        return luminance > 0.4 ? '#000' : '#fff';
      }
    }
    return '#fff';
  }

  hex = hex.replace('#', '');
  let r = 0,
    g = 0,
    b = 0;
  if (hex.length === 3) {
    if (hex[0] && hex[1] && hex[2]) {
      r = parseInt(hex[0] + hex[0], 16);
      g = parseInt(hex[1] + hex[1], 16);
      b = parseInt(hex[2] + hex[2], 16);
    } else {
      return '#000';
    }
  } else if (hex.length === 6) {
    r = parseInt(hex.substring(0, 2), 16);
    g = parseInt(hex.substring(2, 4), 16);
    b = parseInt(hex.substring(4, 6), 16);
  } else {
    return '#000';
  }
  const luminance = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
  return luminance > 0.4 ? '#000' : '#fff';
}

function getSidebarOverlayColor(foreground: string, alpha: number): string {
  const channel = foreground === '#000' ? '0, 0, 0' : '255, 255, 255';
  return `rgba(${channel}, ${alpha})`;
}

// Constants
const NAV_SIDEBAR_EXPANDED_WIDTH = 240;
const NAV_SIDEBAR_COLLAPSED_WIDTH = 56;
// Below this window width the sidebar starts as its icon rail, so that the
// content keeps its room. The saved choice applies again at this width.
export const NAV_SIDEBAR_AUTO_COLLAPSE_BELOW = 900;

function subscribeToResize(onChange: () => void) {
  window.addEventListener('resize', onChange);
  return () => window.removeEventListener('resize', onChange);
}

function useWideWindow(): boolean {
  return React.useSyncExternalStore(
    subscribeToResize,
    () => window.innerWidth >= NAV_SIDEBAR_AUTO_COLLAPSE_BELOW,
    () => true
  );
}

type LayoutProps = {
  navbarColor?: string;
  children?: React.ReactElement | React.ReactElement[];
};

/**
 * Render the application's main layout with a responsive sidebar and scrollable content area.
 *
 * The desktop sidebar expansion state is persisted to `localStorage` under `sidebarExpanded`.
 * The sidebar uses `navbarColor` when provided and computes an appropriate contrast color for its text.
 *
 * @param navbarColor - Optional CSS color used as the sidebar background
 * @param children - Content rendered in the main scrollable area of the layout
 * @returns The JSX element for the full layout (sidebar and main content)
 */
function Content({ navbarColor, children }: LayoutProps) {
  const config = useConfig();
  // Below a workflow overlay, the frame is that of the page under it.
  const urlLocation = useLocation();
  const location = useWorkflowOverlay()?.background ?? urlLocation;
  const { t } = useI18n();
  const {
    fullBleed,
    hideBreadcrumb,
    value: layoutChrome,
  } = useLayoutChromeState();
  const inDesktop = isDesktopSession();
  const [toolbarTitle, setToolbarTitle] = React.useState<HTMLElement | null>(
    null
  );
  const [toolbarControls, setToolbarControls] =
    React.useState<HTMLElement | null>(null);
  const toolbar = React.useMemo(
    () => ({ title: toolbarTitle, controls: toolbarControls }),
    [toolbarTitle, toolbarControls]
  );

  // The workflow page draws its own first row and fills the area. The frame
  // takes that shape from the address, before the page has loaded, so that a
  // reload shows no breadcrumb strip and no padding that then go away.
  const workspaceRoute = /^\/dags\/[^/]+/.test(location.pathname);
  const bleed = fullBleed || workspaceRoute;
  const noBreadcrumb = hideBreadcrumb || workspaceRoute;

  const hasCustomColor: boolean = Boolean(
    navbarColor && navbarColor.trim() !== ''
  );
  const contrastColor = hasCustomColor
    ? getContrastColor(navbarColor)
    : undefined;
  const sidebarStyle = hasCustomColor
    ? ({
        backgroundColor: navbarColor,
        color: contrastColor,
        '--sidebar-foreground': contrastColor,
        '--sidebar-accent-foreground': contrastColor,
        '--sidebar-primary': contrastColor,
        '--sidebar-ring': contrastColor,
        '--sidebar-hover': getSidebarOverlayColor(contrastColor ?? '#fff', 0.1),
        '--sidebar-active': getSidebarOverlayColor(
          contrastColor ?? '#fff',
          0.16
        ),
        '--sidebar-border': getSidebarOverlayColor(
          contrastColor ?? '#fff',
          0.18
        ),
      } as React.CSSProperties)
    : undefined;
  // Sidebar state with localStorage persistence
  const [isSidebarExpanded, setIsSidebarExpanded] = React.useState(() => {
    const saved = localStorage.getItem('sidebarExpanded');
    return saved ? saved === 'true' : true;
  });
  // On a window below the auto-collapse width the choice of the user applies
  // to this visit only, and the saved choice stays as it was.
  const wideWindow = useWideWindow();
  const [isNarrowSidebarExpanded, setIsNarrowSidebarExpanded] =
    React.useState(false);
  const sidebarExpanded = wideWindow
    ? isSidebarExpanded
    : isNarrowSidebarExpanded;
  // Mobile sidebar state (hidden by default)
  const [isMobileSidebarOpen, setIsMobileSidebarOpen] = React.useState(false);
  const openMenuButtonRef = React.useRef<HTMLButtonElement>(null);
  const closeMenuButtonRef = React.useRef<HTMLButtonElement>(null);
  const mobileSidebarRef = React.useRef<HTMLDivElement>(null);

  React.useEffect(() => {
    if (!isMobileSidebarOpen) {
      return;
    }

    closeMenuButtonRef.current?.focus();
    const closeOnEscape = (event: KeyboardEvent) => {
      // A menu inside the sidebar already handled the key.
      if (event.defaultPrevented) {
        return;
      }
      if (event.key === 'Escape') {
        setIsMobileSidebarOpen(false);
        requestAnimationFrame(() => openMenuButtonRef.current?.focus());
        return;
      }
      if (event.key !== 'Tab') {
        return;
      }

      const focusableElements = Array.from(
        mobileSidebarRef.current?.querySelectorAll<HTMLElement>(
          'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])'
        ) ?? []
      ).filter((element) => !element.closest('[inert]'));
      const first = focusableElements[0];
      const last = focusableElements[focusableElements.length - 1];
      if (!first || !last) {
        event.preventDefault();
        return;
      }
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    };
    window.addEventListener('keydown', closeOnEscape);
    return () => window.removeEventListener('keydown', closeOnEscape);
  }, [isMobileSidebarOpen]);

  const closeMobileSidebar = () => {
    setIsMobileSidebarOpen(false);
    requestAnimationFrame(() => openMenuButtonRef.current?.focus());
  };

  // Save sidebar state to localStorage when it changes
  React.useEffect(() => {
    localStorage.setItem('sidebarExpanded', isSidebarExpanded.toString());
  }, [isSidebarExpanded]);

  // Toggle sidebar function
  const toggleSidebar = () => {
    if (wideWindow) {
      setIsSidebarExpanded(!isSidebarExpanded);
    } else {
      setIsNarrowSidebarExpanded(!isNarrowSidebarExpanded);
    }
  };

  const desktopSidebarWidth = sidebarExpanded
    ? NAV_SIDEBAR_EXPANDED_WIDTH
    : drawsTitleBar()
      ? 'var(--window-buttons-width)'
      : NAV_SIDEBAR_COLLAPSED_WIDTH;
  const desktopSidebarStyle = {
    ...sidebarStyle,
    width: desktopSidebarWidth,
    transition: 'width 280ms cubic-bezier(0.4, 0, 0.2, 1)',
  } as React.CSSProperties;

  return (
    <div className="flex h-screen w-full overflow-hidden bg-background">
      {/* Sidebar - Desktop - Developer-tool */}
      <aside
        data-testid="app-sidebar"
        className={cn(
          'hidden md:block h-full shrink-0 border-r border-border z-20 desktop:select-none',
          !hasCustomColor && 'bg-sidebar text-sidebar-foreground',
          hasCustomColor && 'custom-sidebar-color'
        )}
        style={desktopSidebarStyle}
      >
        <div className="flex flex-col h-full">
          <div
            className={cn(
              'flex-1 overflow-y-auto min-h-0 px-2 py-3 desktop:pt-0',
              // The icons stay in the middle of the rail, which is as wide
              // as the buttons of the window.
              !sidebarExpanded && 'under-title-bar:mx-auto under-title-bar:w-14'
            )}
          >
            <MainListItems
              isOpen={sidebarExpanded}
              onToggle={toggleSidebar}
              customColor={hasCustomColor}
            />
          </div>
        </div>
      </aside>

      {/* Main Content Area - Developer-tool */}
      <div
        className="flex flex-col flex-1 h-full overflow-hidden relative bg-background"
        aria-hidden={isMobileSidebarOpen || undefined}
        inert={isMobileSidebarOpen ? true : undefined}
      >
        {/* Mobile Header Bar - Minimal Design */}
        <header
          {...titleBarProps()}
          className={cn(
            'md:hidden flex items-center justify-between h-14 px-4 flex-shrink-0 border-b border-border under-title-bar:pl-(--window-buttons-width)',
            !hasCustomColor && 'bg-background text-foreground',
            hasCustomColor && 'custom-sidebar-color'
          )}
          style={sidebarStyle}
        >
          <button
            ref={openMenuButtonRef}
            className="p-2 rounded-md hover:bg-muted transition-colors"
            onClick={() => setIsMobileSidebarOpen(true)}
            aria-label={t('navigation.openMenu')}
          >
            <Menu className="h-5 w-5" />
          </button>
          {/* The menu, and the namespace selector in it, is closed here, so the
              bar names the namespace of the page under the title. */}
          <div className="flex min-w-0 flex-col items-center">
            <span
              className={cn(
                'font-semibold tracking-tight whitespace-normal leading-tight text-center px-2',
                getResponsiveTitleClass(config.title || 'Dagu', 'header-mobile')
              )}
            >
              {config.title || 'Dagu'}
            </span>
            <NamespaceSelector variant="header" />
          </div>
          <div className="max-w-[45%] shrink-0">
            <LicenseBadge />
          </div>
        </header>

        {/* Scrollable Content - More Compact Padding */}
        <main className="flex min-h-0 flex-1 flex-col overflow-hidden">
          {!noBreadcrumb && (
            <ContentNavigation
              pathname={location.pathname}
              {...(inDesktop && {
                titleRef: setToolbarTitle,
                controlsRef: setToolbarControls,
              })}
            />
          )}
          <DesktopSessionNotice />
          <TranslationLoadBanner />
          <UpdateBanner />
          <DesktopUpdateCard />
          {/* The page states these itself, with their actions. */}
          {location.pathname !== '/license' && (
            <>
              <LicenseBanner />
              <MonitoringNotice />
            </>
          )}
          <SchedulerPauseBanner />
          <MissingNamespaceBanner />
          <div
            className={cn(
              'min-h-0 flex-1 w-full',
              bleed ? 'overflow-hidden' : 'overflow-auto p-4 md:p-6'
            )}
          >
            <LayoutChromeProvider value={layoutChrome}>
              <PageToolbarContext.Provider value={toolbar}>
                {children}
              </PageToolbarContext.Provider>
            </LayoutChromeProvider>
          </div>
        </main>
      </div>

      {/* Mobile Sidebar - Overlay - Developer-tool */}
      {isMobileSidebarOpen && (
        <div
          className="fixed inset-0 bg-background/60 z-50 md:hidden flex backdrop-blur-sm"
          onClick={closeMobileSidebar}
        >
          <div
            ref={mobileSidebarRef}
            role="dialog"
            aria-modal="true"
            aria-labelledby="mobile-navigation-title"
            className={cn(
              'flex h-full w-64 flex-col overflow-hidden shadow-lg border-r border-border',
              !hasCustomColor && 'bg-sidebar text-sidebar-foreground',
              hasCustomColor && 'custom-sidebar-color'
            )}
            style={sidebarStyle}
            onClick={(e) => e.stopPropagation()}
          >
            <div
              {...titleBarProps()}
              className="flex shrink-0 justify-between items-center p-4 border-b border-sidebar-border under-title-bar:pl-(--window-buttons-width)"
            >
              <span
                id="mobile-navigation-title"
                className={cn(
                  'font-semibold whitespace-normal leading-tight',
                  getResponsiveTitleClass(
                    config.title || 'Dagu',
                    'sidebar-mobile'
                  )
                )}
              >
                {config.title || 'Dagu'}
              </span>
              <button
                ref={closeMenuButtonRef}
                type="button"
                aria-label={t('navigation.closeMenu')}
                onClick={closeMobileSidebar}
                className="p-1.5 hover:bg-sidebar-hover rounded-md transition-colors"
              >
                <X className="h-5 w-5" />
              </button>
            </div>
            {/* The menu scrolls its nav and keeps its footer in view. */}
            <div className="min-h-0 flex-1 px-2 pt-2">
              <MainListItems
                isOpen={true}
                onNavItemClick={closeMobileSidebar}
                customColor={hasCustomColor}
                hideHeader
              />
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

// Default export Layout component
export default function Layout({ navbarColor, children }: LayoutProps) {
  return (
    <CommandPaletteProvider>
      <Content navbarColor={navbarColor}>{children}</Content>
    </CommandPaletteProvider>
  );
}
